package cluster

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const InternalInvokePath = "/internal/v1/invoke"
const (
	// DefaultMaxResponse accommodates the base64 JSON expansion of the default 32 MiB
	// algorithm response limit, plus the internal response envelope.
	DefaultMaxResponse = 48 << 20
)

// InvokeRequest is the strictly-scoped payload accepted by the internal invoke endpoint.
// It deliberately contains no caller-supplied owner/generation fields; the receiver reloads
// authoritative session ownership from persistence.
type InvokeRequest struct {
	Code      string `json:"code"`
	Method    string `json:"method"`
	SessionID string `json:"sessionId"`
	Body      []byte `json:"body"`
}

type InvokeResponse struct {
	Body      []byte `json:"body"`
	Status    int    `json:"status"`
	SessionID string `json:"sessionId,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Forwarder sends one invocation directly to a registered owner endpoint. Redirects are
// disabled so signed internal credentials can never be forwarded to another host.
type Forwarder struct {
	client  *http.Client
	secret  []byte
	now     func() time.Time
	maxResp int64
}

func NewForwarder(secret []byte, timeout time.Duration) (*Forwarder, error) {
	if len(secret) < 32 {
		return nil, errors.New("internal signing secret must contain at least 32 bytes")
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	transport := &http.Transport{
		// Internal peer traffic must connect directly; do not route it through ambient proxy
		// environment variables that could redirect signed requests outside the cluster.
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32,
		MaxConnsPerHost:       32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	return &Forwarder{
		client: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		secret: append([]byte(nil), secret...), now: time.Now, maxResp: DefaultMaxResponse,
	}, nil
}

// CloseIdleConnections releases pooled peer connections during graceful shutdown.
func (f *Forwarder) CloseIdleConnections() {
	if f != nil && f.client != nil {
		f.client.CloseIdleConnections()
	}
}

func (f *Forwarder) Invoke(ctx context.Context, endpoint string, input InvokeRequest) (*InvokeResponse, error) {
	if f == nil || f.client == nil {
		return nil, errors.New("internal forwarder is not configured")
	}
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("owner endpoint must be a root absolute http(s) URL without credentials, path, query or fragment")
	}
	u.Path = InternalInvokePath
	if strings.TrimSpace(input.Code) == "" || strings.TrimSpace(input.Method) == "" || strings.TrimSpace(input.SessionID) == "" {
		return nil, errors.New("internal invocation code, method and session ID are required")
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("encode internal invocation: %w", err)
	}
	if len(payload) > DefaultMaxBody {
		return nil, errors.New("internal invocation request exceeds size limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		return nil, fmt.Errorf("create internal nonce: %w", err)
	}
	if err := ApplySignature(req, f.secret, hex.EncodeToString(nonceBytes), f.now()); err != nil {
		return nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("forward invocation to owner: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, f.maxResp+1))
	if err != nil {
		return nil, fmt.Errorf("read owner response: %w", err)
	}
	if int64(len(data)) > f.maxResp {
		return nil, errors.New("owner response exceeds size limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("owner returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	mediaType, _, mediaErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaErr != nil || mediaType != "application/json" {
		return nil, errors.New("owner returned a non-JSON invocation response")
	}
	var result InvokeResponse
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("decode owner response: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New("owner returned an ambiguous invocation response")
	}
	if result.Status < 100 || result.Status > 599 {
		return nil, errors.New("owner returned invalid invocation status")
	}
	if result.SessionID != input.SessionID {
		return nil, errors.New("owner returned a mismatched session ID")
	}
	if result.Error != "" {
		return nil, errors.New("owner returned an error in a successful invocation envelope")
	}
	return &result, nil
}
