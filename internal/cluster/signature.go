// Package cluster contains authenticated transport primitives for node-to-node calls.
package cluster

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	HeaderTimestamp = "X-Platform-Timestamp"
	HeaderNonce     = "X-Platform-Nonce"
	HeaderSignature = "X-Platform-Signature"
	// DefaultMaxBody accommodates an 8 MiB public JSON body after []byte base64 encoding.
	DefaultMaxBody = 12 << 20
)

var (
	ErrMissingSignature = errors.New("missing internal request signature")
	ErrInvalidSignature = errors.New("invalid internal request signature")
	ErrStaleSignature   = errors.New("internal request signature timestamp outside allowed window")
	ErrReplay           = errors.New("internal request nonce has already been used")
	ErrReplayCacheFull  = errors.New("internal request replay cache is full")
)

// SignRequest signs the HTTP method, escaped path, timestamp, nonce and exact body bytes.
// The caller must set the returned headers on the request before sending it.
func SignRequest(secret []byte, method, escapedPath string, timestamp time.Time, nonce string, body []byte) (string, error) {
	if len(secret) < 32 {
		return "", errors.New("internal signing secret must contain at least 32 bytes")
	}
	if nonce == "" || strings.ContainsAny(nonce, "\r\n") {
		return "", errors.New("internal request nonce is invalid")
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(mac, canonical(method, escapedPath, timestamp.Unix(), nonce, body))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func canonical(method, path string, timestamp int64, nonce string, body []byte) string {
	sum := sha256.Sum256(body)
	return strings.ToUpper(method) + "\n" + path + "\n" + strconv.FormatInt(timestamp, 10) + "\n" + nonce + "\n" + hex.EncodeToString(sum[:])
}

type nonceEntry struct{ expires time.Time }

// Verifier rejects stale and replayed signed requests. It is safe for concurrent use.
type Verifier struct {
	secret    []byte
	window    time.Duration
	maxBody   int64
	now       func() time.Time
	mu        sync.Mutex
	nonces    map[string]nonceEntry
	nextPrune time.Time
	maxNonces int
}

func NewVerifier(secret []byte, window time.Duration) (*Verifier, error) {
	if len(secret) < 32 {
		return nil, errors.New("internal signing secret must contain at least 32 bytes")
	}
	if window <= 0 {
		window = 30 * time.Second
	}
	copySecret := append([]byte(nil), secret...)
	return &Verifier{secret: copySecret, window: window, maxBody: DefaultMaxBody, now: time.Now,
		nonces: make(map[string]nonceEntry), maxNonces: 250_000}, nil
}

// Middleware verifies requests marked as internal. Ordinary requests pass through untouched;
// use RequireInternal on every internal-only route before this middleware.
// RequireInternal rejects requests that are not explicitly marked as internal. Pair it with
// Middleware on a dedicated internal route group; Middleware alone is intentionally optional.
func RequireInternal() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader("X-Platform-Internal") != "1" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "internal request required"})
			return
		}
		c.Next()
	}
}

func (v *Verifier) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader("X-Platform-Internal") != "1" {
			c.Next()
			return
		}
		if err := v.verify(c.Request); err != nil {
			status := http.StatusUnauthorized
			if errors.Is(err, ErrReplayCacheFull) {
				status = http.StatusServiceUnavailable
			}
			c.AbortWithStatusJSON(status, gin.H{"error": err.Error()})
			return
		}
		c.Next()
	}
}

func (v *Verifier) verify(r *http.Request) error {
	tsText, nonce, supplied := r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderNonce), r.Header.Get(HeaderSignature)
	if tsText == "" || nonce == "" || supplied == "" {
		return ErrMissingSignature
	}
	if len(tsText) > 20 || len(supplied) != sha256.Size*2 || r.URL == nil || r.URL.RawQuery != "" {
		return ErrInvalidSignature
	}
	if len(nonce) > 128 || strings.ContainsAny(nonce, "\r\n") {
		return ErrInvalidSignature
	}
	ts, err := strconv.ParseInt(tsText, 10, 64)
	if err != nil {
		return ErrInvalidSignature
	}
	now := v.now()
	stamp := time.Unix(ts, 0)
	if delta := now.Sub(stamp); delta > v.window || delta < -v.window {
		return ErrStaleSignature
	}
	var requestBody io.Reader = bytes.NewReader(nil)
	if r.Body != nil {
		requestBody = r.Body
	}
	body, err := io.ReadAll(io.LimitReader(requestBody, v.maxBody+1))
	if err != nil {
		return fmt.Errorf("read signed request body: %w", err)
	}
	if int64(len(body)) > v.maxBody {
		return errors.New("signed request body exceeds limit")
	}
	if r.Body != nil {
		r.Body.Close()
	}
	// Restore the exact bytes for the downstream handler.
	r.Body = io.NopCloser(bytes.NewReader(body))
	want, err := SignRequest(v.secret, r.Method, r.URL.EscapedPath(), stamp, nonce, body)
	if err != nil {
		return err
	}
	got, err := hex.DecodeString(supplied)
	if err != nil {
		return ErrInvalidSignature
	}
	wantBytes, _ := hex.DecodeString(want)
	if !hmac.Equal(got, wantBytes) {
		return ErrInvalidSignature
	}
	key := nonce
	v.mu.Lock()
	defer v.mu.Unlock()
	if entry, exists := v.nonces[key]; exists {
		if entry.expires.After(now) {
			return ErrReplay
		}
		delete(v.nonces, key)
	}
	// Prune periodically rather than scanning the full replay map on every request.
	// A full cache fails closed until the next scheduled prune instead of triggering
	// an O(n) scan on every rejected request.
	if !now.Before(v.nextPrune) {
		for k, entry := range v.nonces {
			if !entry.expires.After(now) {
				delete(v.nonces, k)
			}
		}
		pruneInterval := v.window / 2
		if pruneInterval <= 0 {
			pruneInterval = v.window
		}
		v.nextPrune = now.Add(pruneInterval)
	}
	if len(v.nonces) >= v.maxNonces {
		return ErrReplayCacheFull
	}
	expires := stamp.Add(v.window)
	if !expires.After(now) {
		// A request at the oldest accepted timestamp is still replayable at this instant.
		// Retain it for at least one full window after receipt to cover clock granularity.
		expires = now.Add(v.window)
	}
	v.nonces[key] = nonceEntry{expires: expires}
	return nil
}

// ApplySignature marks and signs an outbound internal request.
func ApplySignature(req *http.Request, secret []byte, nonce string, now time.Time) error {
	if req == nil || req.URL == nil {
		return errors.New("request and URL are required")
	}
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return err
		}
		body = b
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	sig, err := SignRequest(secret, req.Method, req.URL.EscapedPath(), now, nonce, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Platform-Internal", "1")
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, sig)
	return nil
}
