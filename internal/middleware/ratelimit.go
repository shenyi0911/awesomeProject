package middleware

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"algorithm-platform/pkg/response"
)

const (
	rateLimitCleanupInterval = time.Minute
	rateLimitEntryIdle       = 5 * time.Minute
)

// tokenBucket is a per-key token bucket limiter with lazy cleanup. It is deliberately in-memory
// and per-instance: it protects against runaway clients, not coordinated abuse.
type tokenBucket struct {
	mu          sync.Mutex
	rate        float64
	burst       int
	entries     map[string]bucketEntry
	lastCleanup time.Time
}

type bucketEntry struct {
	tokens float64
	last   time.Time
}

func newTokenBucket(rate float64, burst int) *tokenBucket {
	return &tokenBucket{rate: rate, burst: burst, entries: map[string]bucketEntry{}}
}

// allow consumes one token when available, refilling by elapsed time up to the burst.
func (b *tokenBucket) allow(key string) bool {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()

	if now.Sub(b.lastCleanup) > rateLimitCleanupInterval {
		for k, e := range b.entries {
			if now.Sub(e.last) > rateLimitEntryIdle {
				delete(b.entries, k)
			}
		}
		b.lastCleanup = now
	}

	e, ok := b.entries[key]
	if !ok {
		e = bucketEntry{tokens: float64(b.burst)}
	} else {
		e.tokens += now.Sub(e.last).Seconds() * b.rate
		if e.tokens > float64(b.burst) {
			e.tokens = float64(b.burst)
		}
	}
	e.last = now
	if e.tokens >= 1 {
		e.tokens--
		b.entries[key] = e
		return true
	}
	b.entries[key] = e
	return false
}

// RateLimit limits requests per client IP with an in-memory token bucket. rate<=0 or burst<=0
// disables limiting entirely. Health/readiness/metrics, preflight requests and the sync API are
// never limited: sync is machine-to-machine traffic that would otherwise exhaust the shared
// per-IP bucket with its burst of file requests and break the whole pull.
func RateLimit(rate float64, burst int) gin.HandlerFunc {
	if rate <= 0 || burst <= 0 {
		return func(c *gin.Context) { c.Next() }
	}
	bucket := newTokenBucket(rate, burst)
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodOptions ||
			c.Request.URL.Path == "/health" ||
			c.Request.URL.Path == "/ready" ||
			c.Request.URL.Path == "/metrics" ||
			strings.HasPrefix(c.Request.URL.Path, "/api/v1/sync/") {
			c.Next()
			return
		}
		if !bucket.allow(c.ClientIP()) {
			response.Error(c, response.CodeTooManyRequests, "rate limit exceeded; retry later")
			c.Abort()
			return
		}
		c.Next()
	}
}
