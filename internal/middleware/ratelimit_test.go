package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/middleware"
)

func newRateLimitCtx(remoteAddr, path string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = remoteAddr
	c.Request = req
	return c, w
}

func TestRateLimitAllowsBurstThenRejects(t *testing.T) {
	h := middleware.RateLimit(1000, 2)
	for i := 0; i < 2; i++ {
		c, w := newRateLimitCtx("1.2.3.4:1234", "/api/v1/demo/calculate")
		h(c)
		if w.Code != http.StatusOK {
			t.Fatalf("request %d rejected within burst: %d", i, w.Code)
		}
	}
	c, w := newRateLimitCtx("1.2.3.4:1234", "/api/v1/demo/calculate")
	h(c)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", w.Code)
	}
}

func TestRateLimitIsPerClientIP(t *testing.T) {
	h := middleware.RateLimit(1000, 1)
	c1, w1 := newRateLimitCtx("10.0.0.1:1", "/api/v1/a")
	h(c1)
	if w1.Code != http.StatusOK {
		t.Fatalf("first IP rejected: %d", w1.Code)
	}
	c2, w2 := newRateLimitCtx("10.0.0.2:1", "/api/v1/a")
	h(c2)
	if w2.Code != http.StatusOK {
		t.Fatalf("second IP must have its own budget: %d", w2.Code)
	}
	c3, w3 := newRateLimitCtx("10.0.0.1:1", "/api/v1/a")
	h(c3)
	if w3.Code != http.StatusTooManyRequests {
		t.Fatalf("first IP must be exhausted: %d", w3.Code)
	}
}

func TestRateLimitSkipsProbes(t *testing.T) {
	h := middleware.RateLimit(1000, 1)
	for _, path := range []string{"/health", "/ready", "/metrics", "/api/v1/sync/snapshot", "/api/v1/sync/pull"} {
		c, w := newRateLimitCtx("10.0.0.1:1", path)
		h(c)
		if w.Code != http.StatusOK {
			t.Fatalf("%s limited: %d", path, w.Code)
		}
	}
}

func TestRateLimitDisabledPassthrough(t *testing.T) {
	h := middleware.RateLimit(0, 0)
	for i := 0; i < 100; i++ {
		c, w := newRateLimitCtx("10.0.0.1:1", "/api/v1/a")
		h(c)
		if w.Code != http.StatusOK {
			t.Fatalf("disabled limiter rejected request %d", i)
		}
	}
}

func TestRateLimitRefillsOverTime(t *testing.T) {
	h := middleware.RateLimit(100, 1) // one token every 10ms
	c1, w1 := newRateLimitCtx("10.0.0.1:1", "/api/v1/a")
	h(c1)
	if w1.Code != http.StatusOK {
		t.Fatalf("first request rejected: %d", w1.Code)
	}
	c2, w2 := newRateLimitCtx("10.0.0.1:1", "/api/v1/a")
	h(c2)
	if w2.Code != http.StatusTooManyRequests {
		t.Fatalf("immediate second request = %d, want 429", w2.Code)
	}
	time.Sleep(150 * time.Millisecond)
	c3, w3 := newRateLimitCtx("10.0.0.1:1", "/api/v1/a")
	h(c3)
	if w3.Code != http.StatusOK {
		t.Fatalf("refilled request = %d, want 200", w3.Code)
	}
}
