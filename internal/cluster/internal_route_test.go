package cluster

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRequireInternalRejectsExternalRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST(InternalInvokePath, RequireInternal(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, InternalInvokePath, strings.NewReader(`{}`))
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusForbidden)
	}
}

func TestRequireInternalAllowsMarkedRequestToReachVerifier(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := []byte(strings.Repeat("s", 32))
	verifier, err := NewVerifier(secret, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.POST(InternalInvokePath, RequireInternal(), verifier.Middleware(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, InternalInvokePath, strings.NewReader(`{}`))
	req.Header.Set("X-Platform-Internal", "1")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d for unsigned internal request", w.Code, http.StatusUnauthorized)
	}
}
