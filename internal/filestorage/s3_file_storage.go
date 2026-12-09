package filestorage

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"algorithm-platform/internal/domain/port"
)

// s3FileStorage implements file storage on an S3-compatible object store (currently RustFS;
// any S3-compatible backend works). It talks to the store with net/http and a local AWS
// Signature Version 4 implementation, so it has no third-party SDK dependency.
type s3FileStorage struct {
	base      *url.URL
	accessKey string
	secretKey string
	bucket    string
	client    *http.Client
}

var _ port.FileStorage = (*s3FileStorage)(nil)

const (
	// s3Region is required by the SigV4 credential scope. S3-compatible stores (RustFS, MinIO,
	// Ceph RGW, ...) either default to us-east-1 or ignore the region.
	s3Region = "us-east-1"

	sigV4Algorithm = "AWS4-HMAC-SHA256"
	amzTimeFormat  = "20060102T150405Z"
	amzDateFormat  = "20060102"

	// emptyPayloadHash is sha256(""), required for requests that carry no body.
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	// unsignedPayload tells the server the body is not covered by the signature. S3 accepts this
	// for header-signed requests and presigned URLs, which avoids buffering uploads to hash them.
	unsignedPayload = "UNSIGNED-PAYLOAD"

	// maxPresignExpiry is the SigV4 upper bound for X-Amz-Expires (7 days).
	maxPresignExpiry = 7 * 24 * time.Hour
	// bucketInitTimeout bounds bucket existence checks and creation during startup.
	bucketInitTimeout = 10 * time.Second
)

// NewS3FileStorage creates the HTTP client and ensures the bucket exists.
// endpoint may be "host:port" (scheme derived from useSSL) or a full URL, in which case useSSL is ignored.
func NewS3FileStorage(endpoint, accessKey, secretKey, bucket string, useSSL bool) (*s3FileStorage, error) {
	base, err := normalizeEndpoint(endpoint, useSSL)
	if err != nil {
		return nil, err
	}

	s := &s3FileStorage{
		base:      base,
		accessKey: accessKey,
		secretKey: secretKey,
		bucket:    bucket,
		client:    newHTTPClient(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), bucketInitTimeout)
	defer cancel()
	exists, err := s.bucketExists(ctx)
	if err != nil {
		return nil, err
	}
	if !exists {
		if err := s.makeBucket(ctx); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *s3FileStorage) Upload(ctx context.Context, key string, reader io.Reader, size int64, contentType string) error {
	resp, err := s.do(ctx, http.MethodPut, key, nil, contentType, reader, size, unsignedPayload)
	if err != nil {
		return fmt.Errorf("s3 put object failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return responseError("s3 put object", resp)
	}
	resp.Body.Close()
	return nil
}

func (s *s3FileStorage) Download(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := s.doRetry(ctx, http.MethodGet, key, 2)
	if err != nil {
		return nil, fmt.Errorf("s3 get object failed: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, fmt.Errorf("s3 object not found: %s", key)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, responseError("s3 get object", resp)
	}
	return resp.Body, nil
}

func (s *s3FileStorage) Delete(ctx context.Context, key string) error {
	resp, err := s.doRetry(ctx, http.MethodDelete, key, 1)
	if err != nil {
		return fmt.Errorf("s3 remove object failed: %w", err)
	}
	// S3 returns 204 for a successful delete, including when the object did not exist.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return responseError("s3 remove object", resp)
	}
	resp.Body.Close()
	return nil
}

func (s *s3FileStorage) PresignURL(ctx context.Context, key string, expiry time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if expiry <= 0 {
		return "", fmt.Errorf("s3 presign expiry must be positive, got %s", expiry)
	}
	if expiry > maxPresignExpiry {
		expiry = maxPresignExpiry
	}
	expiresSeconds := int64(expiry / time.Second)
	if expiresSeconds < 1 {
		expiresSeconds = 1
	}

	now := time.Now().UTC()
	amzDate := now.Format(amzTimeFormat)
	dateStamp := now.Format(amzDateFormat)
	scope := s.credentialScope(dateStamp)
	path := s.objectPath(key)

	query := url.Values{}
	query.Set("X-Amz-Algorithm", sigV4Algorithm)
	query.Set("X-Amz-Credential", s.accessKey+"/"+scope)
	query.Set("X-Amz-Date", amzDate)
	query.Set("X-Amz-Expires", strconv.FormatInt(expiresSeconds, 10))
	query.Set("X-Amz-SignedHeaders", "host")

	canonicalHeaders, signedHeaders := canonicalHeaderBlock(map[string]string{"host": s.base.Host})
	canonicalRequest := strings.Join([]string{
		http.MethodGet,
		path,
		canonicalQuery(query),
		canonicalHeaders,
		signedHeaders,
		unsignedPayload,
	}, "\n")
	signature := s.sign(amzDate, dateStamp, canonicalRequest)

	query.Set("X-Amz-Signature", signature)
	return s.base.Scheme + "://" + s.base.Host + path + "?" + canonicalQuery(query), nil
}

// Health verifies that the object store is reachable and the configured bucket exists.
func (s *s3FileStorage) Health(ctx context.Context) error {
	exists, err := s.bucketExists(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("s3 bucket %s not found", s.bucket)
	}
	return nil
}

// bucketExists reports whether the bucket is present; a 404 means "not found" rather than an error.
func (s *s3FileStorage) bucketExists(ctx context.Context) (bool, error) {
	resp, err := s.doRetry(ctx, http.MethodHead, "", 2)
	if err != nil {
		return false, fmt.Errorf("check bucket %s failed: %w", s.bucket, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		resp.Body.Close()
		return true, nil
	case http.StatusNotFound:
		resp.Body.Close()
		return false, nil
	default:
		return false, responseError("check bucket "+s.bucket, resp)
	}
}

func (s *s3FileStorage) makeBucket(ctx context.Context) error {
	resp, err := s.do(ctx, http.MethodPut, "", nil, "", nil, 0, emptyPayloadHash)
	if err != nil {
		return fmt.Errorf("make bucket %s failed: %w", s.bucket, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return responseError("make bucket "+s.bucket, resp)
	}
	resp.Body.Close()
	return nil
}

// doRetry wraps do with bounded retries for idempotent, body-less requests. Only network errors
// and 5xx responses are retried, with a small backoff. Streaming uploads stay single-shot because
// their bodies cannot be replayed safely.
func (s *s3FileStorage) doRetry(ctx context.Context, method, key string, retries int) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
			}
		}
		resp, err := s.do(ctx, method, key, nil, "", nil, 0, emptyPayloadHash)
		if err == nil && resp.StatusCode < 500 {
			return resp, nil
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("retryable http status %d", resp.StatusCode)
		}
	}
	return nil, lastErr
}

// do sends a SigV4-signed request to the object store. An empty key addresses the bucket itself.
// payloadHash is either emptyPayloadHash or unsignedPayload; size < 0 leaves Content-Length unset.
func (s *s3FileStorage) do(ctx context.Context, method, key string, query url.Values, contentType string, body io.Reader, size int64, payloadHash string) (*http.Response, error) {
	now := time.Now().UTC()
	amzDate := now.Format(amzTimeFormat)
	dateStamp := now.Format(amzDateFormat)
	path := s.objectPath(key)
	canonicalQS := canonicalQuery(query)

	req, err := http.NewRequestWithContext(ctx, method, s.base.Scheme+"://"+s.base.Host+path, body)
	if err != nil {
		return nil, fmt.Errorf("build s3 request failed: %w", err)
	}
	// The query is already SigV4-encoded and sorted, so keep it verbatim.
	req.URL.RawQuery = canonicalQS
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", amzDate)

	canonicalHeaders, signedHeaders := canonicalHeaderBlock(map[string]string{
		"host":                 s.base.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	})
	canonicalRequest := strings.Join([]string{
		method,
		path,
		canonicalQS,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")
	signature := s.sign(amzDate, dateStamp, canonicalRequest)

	req.Header.Set("Authorization", fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		sigV4Algorithm, s.accessKey, s.credentialScope(dateStamp), signedHeaders, signature))
	return s.client.Do(req)
}

// objectPath builds the path-style URI path, which all S3-compatible stores support.
// Each path segment is URI-encoded per the SigV4 spec; slashes inside the key are kept.
func (s *s3FileStorage) objectPath(key string) string {
	path := "/" + uriEncode(s.bucket, true)
	if key != "" {
		path += "/" + uriEncode(key, false)
	}
	return path
}

func (s *s3FileStorage) credentialScope(dateStamp string) string {
	return dateStamp + "/" + s3Region + "/s3/aws4_request"
}

// sign returns the hex signature for the canonical request.
func (s *s3FileStorage) sign(amzDate, dateStamp, canonicalRequest string) string {
	stringToSign := strings.Join([]string{
		sigV4Algorithm,
		amzDate,
		s.credentialScope(dateStamp),
		sha256Hex(canonicalRequest),
	}, "\n")
	return hex.EncodeToString(hmacSHA256(s.signingKey(dateStamp), stringToSign))
}

// signingKey derives the SigV4 signing key: HMAC chain over date, region, service and terminator.
func (s *s3FileStorage) signingKey(dateStamp string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+s.secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, s3Region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

// normalizeEndpoint turns a configured endpoint into a scheme + host base URL.
func normalizeEndpoint(endpoint string, useSSL bool) (*url.URL, error) {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return nil, fmt.Errorf("s3 endpoint is empty")
	}
	if !strings.Contains(ep, "://") {
		scheme := "http"
		if useSSL {
			scheme = "https"
		}
		ep = scheme + "://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil {
		return nil, fmt.Errorf("parse s3 endpoint %q failed: %w", endpoint, err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("s3 endpoint %q has no host", endpoint)
	}
	if u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("s3 endpoint %q must not contain a path", endpoint)
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		},
	}
}

// canonicalQuery sorts and URI-encodes query parameters as required by SigV4.
func canonicalQuery(query url.Values) string {
	if len(query) == 0 {
		return ""
	}
	keys := make([]string, 0, len(query))
	for k := range query {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		values := append([]string(nil), query[k]...)
		sort.Strings(values)
		for _, v := range values {
			pairs = append(pairs, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(pairs, "&")
}

// canonicalHeaderBlock renders the canonical headers string and the matching SignedHeaders list.
func canonicalHeaderBlock(headers map[string]string) (string, string) {
	lower := make(map[string]string, len(headers))
	for name, value := range headers {
		lower[strings.ToLower(name)] = value
	}

	names := make([]string, 0, len(lower))
	for name := range lower {
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteString(":")
		b.WriteString(strings.TrimSpace(lower[name]))
		b.WriteString("\n")
	}
	return b.String(), strings.Join(names, ";")
}

// uriEncode implements AWS URI encoding: everything except unreserved characters is percent-encoded
// with uppercase hex. Slashes are preserved when encodeSlash is false (object keys, path segments).
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// responseError consumes the response and turns the S3 error payload into an error.
func responseError(op string, resp *http.Response) error {
	defer resp.Body.Close()
	detail, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	msg := strings.TrimSpace(string(detail))
	if msg == "" {
		return fmt.Errorf("%s failed: http %d", op, resp.StatusCode)
	}
	return fmt.Errorf("%s failed: http %d: %s", op, resp.StatusCode, msg)
}
