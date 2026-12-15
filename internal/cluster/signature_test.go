package cluster

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestSignAndVerifyPreservesBodyAndRejectsReplay(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := bytes.Repeat([]byte("s"), 32)
	v, err := NewVerifier(secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var received string
	r := gin.New()
	r.Use(v.Middleware())
	r.POST("/internal/invoke", func(c *gin.Context) {
		b, _ := io.ReadAll(c.Request.Body)
		received = string(b)
		c.Status(http.StatusNoContent)
	})
	makeRequest := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/internal/invoke", bytes.NewBufferString(`{"x":1}`))
		if err := ApplySignature(req, secret, "nonce-1", time.Now()); err != nil {
			t.Fatal(err)
		}
		return req
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, makeRequest())
	if w.Code != http.StatusNoContent || received != `{"x":1}` {
		t.Fatalf("first request: status=%d body=%q", w.Code, received)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, makeRequest())
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("replay status=%d, want 401", w.Code)
	}
}

func TestSignatureBindsPathAndBody(t *testing.T) {
	secret := bytes.Repeat([]byte("k"), 32)
	sig, err := SignRequest(secret, "POST", "/a", time.Unix(100, 0), "n", []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := SignRequest(secret, "POST", "/b", time.Unix(100, 0), "n", []byte("one"))
	if sig == other {
		t.Fatal("signature must bind request path")
	}
	other, _ = SignRequest(secret, "POST", "/a", time.Unix(100, 0), "n", []byte("two"))
	if sig == other {
		t.Fatal("signature must bind request body")
	}
}

func TestNewVerifierRequiresStrongSecret(t *testing.T) {
	if _, err := NewVerifier([]byte("short"), time.Second); err == nil {
		t.Fatal("expected short secret to be rejected")
	}
}

func TestVerifierBoundsReplayCacheAndPrunesExpiredEntries(t *testing.T) {
	secret := bytes.Repeat([]byte("r"), 32)
	v, err := NewVerifier(secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	v.now = func() time.Time { return now }
	v.maxNonces = 1
	makeSigned := func(nonce string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/internal/v1/invoke", bytes.NewBufferString(`{}`))
		if err := ApplySignature(req, secret, nonce, now); err != nil {
			t.Fatal(err)
		}
		return req
	}
	if err := v.verify(makeSigned("nonce-a")); err != nil {
		t.Fatal(err)
	}
	if err := v.verify(makeSigned("nonce-b")); err != ErrReplayCacheFull {
		t.Fatalf("second nonce error = %v, want replay cache full", err)
	}
	now = now.Add(2 * time.Minute)
	if err := v.verify(makeSigned("nonce-c")); err != nil {
		t.Fatalf("verify after expiry/prune: %v", err)
	}
}

func TestVerifierRetainsNonceAtOldestAcceptedTimestamp(t *testing.T) {
	secret := bytes.Repeat([]byte("b"), 32)
	v, err := NewVerifier(secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	v.now = func() time.Time { return now }
	oldest := now.Add(-time.Minute)
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/invoke", bytes.NewBufferString(`{}`))
	if err := ApplySignature(req, secret, "edge-nonce", oldest); err != nil {
		t.Fatal(err)
	}
	if err := v.verify(req); err != nil {
		t.Fatalf("oldest in-window timestamp should be accepted: %v", err)
	}
	replay := httptest.NewRequest(http.MethodPost, "/internal/v1/invoke", bytes.NewBufferString(`{}`))
	if err := ApplySignature(replay, secret, "edge-nonce", oldest); err != nil {
		t.Fatal(err)
	}
	if err := v.verify(replay); err != ErrReplay {
		t.Fatalf("boundary replay error = %v, want ErrReplay", err)
	}
}

func TestVerifierReturnsServiceUnavailableWhenReplayCacheIsSaturated(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := bytes.Repeat([]byte("c"), 32)
	v, err := NewVerifier(secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	v.maxNonces = 0
	r := gin.New()
	r.POST("/internal/v1/invoke", RequireInternal(), v.Middleware(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/invoke", bytes.NewBufferString(`{}`))
	if err := ApplySignature(req, secret, "nonce-saturated", time.Now()); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}
