package handler_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/handler"
)

func TestInvokeGenericRejectsInvalidMethod(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := handler.NewCalculateHandler(nil)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/demo/x", nil)
	c.Params = gin.Params{
		{Key: "code", Value: "demo"},
		{Key: "method", Value: "../escape"},
	}
	h.InvokeGeneric(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}
