package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/app"
	"algorithm-platform/internal/cluster"
	"algorithm-platform/internal/domain/manifest"
	"algorithm-platform/internal/handler"
)

type internalInvokeApp struct{ calls atomic.Int32 }

func (f *internalInvokeApp) Invoke(context.Context, string, string, []byte, string) (*app.InvokeResult, error) {
	panic("public Invoke must not be called by the internal receiver")
}
func (f *internalInvokeApp) InvokeLocal(_ context.Context, code, method string, body []byte, sessionID string) (*app.InvokeResult, error) {
	f.calls.Add(1)
	return &app.InvokeResult{Body: append([]byte(nil), body...), Status: http.StatusOK, SessionID: sessionID}, nil
}
func (*internalInvokeApp) Metadata(context.Context, string) ([]byte, int, error) { return nil, 0, nil }
func (*internalInvokeApp) Contract(context.Context, string) ([]manifest.MethodSpec, error) {
	return nil, nil
}

func TestSignedForwarderExecutesInternalLocalPathExactlyOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := []byte(strings.Repeat("k", 32))
	verifier, err := cluster.NewVerifier(secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fake := &internalInvokeApp{}
	engine := gin.New()
	engine.POST(cluster.InternalInvokePath, cluster.RequireInternal(), verifier.Middleware(), handler.NewCalculateHandler(fake).InternalInvoke)
	server := httptest.NewServer(engine)
	defer server.Close()

	forwarder, err := cluster.NewForwarder(secret, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	wantBody := []byte(`{"value":7}`)
	got, err := forwarder.Invoke(context.Background(), server.URL, cluster.InvokeRequest{
		Code: "demo", Method: "calculate", SessionID: "session-42", Body: wantBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != http.StatusOK || got.SessionID != "session-42" || string(got.Body) != string(wantBody) {
		t.Fatalf("unexpected forwarded response: %#v", got)
	}
	if calls := fake.calls.Load(); calls != 1 {
		t.Fatalf("local execution count = %d, want exactly 1", calls)
	}
}

func TestInternalInvokeRejectsTrailingJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &internalInvokeApp{}
	h := handler.NewCalculateHandler(fake)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, cluster.InternalInvokePath,
		strings.NewReader(`{"code":"demo","method":"calculate","sessionId":"s1","body":"e30="} {"extra":true}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h.InternalInvoke(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
	if calls := fake.calls.Load(); calls != 0 {
		t.Fatalf("local execution count = %d, want 0", calls)
	}
}

func TestInternalInvokeResponseShapeRemainsJSON(t *testing.T) {
	// Keep a small serialization assertion alongside the end-to-end transport test: []byte fields
	// are intentionally base64-encoded by encoding/json on both sides of the internal protocol.
	payload, err := json.Marshal(cluster.InvokeResponse{Body: []byte(`{"ok":true}`), Status: 200, SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded cluster.InvokeResponse
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if string(decoded.Body) != `{"ok":true}` {
		t.Fatalf("decoded body = %q", decoded.Body)
	}
}

func TestInternalInvokeRejectsOversizedTrailingWhitespace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &internalInvokeApp{}
	h := handler.NewCalculateHandler(fake)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	// A valid JSON object followed by enough whitespace to cross the hard limit used
	// to be accepted because a LimitReader presented artificial EOF to the decoder.
	payload := `{"code":"demo","method":"calculate","sessionId":"s1","body":"e30="}` + strings.Repeat(" ", cluster.DefaultMaxBody)
	c.Request = httptest.NewRequest(http.MethodPost, cluster.InternalInvokePath, strings.NewReader(payload))
	c.Request.Header.Set("Content-Type", "application/json")
	h.InternalInvoke(c)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", w.Code)
	}
	if calls := fake.calls.Load(); calls != 0 {
		t.Fatalf("local execution count = %d, want 0", calls)
	}
}

func TestInternalInvokeRequiresJSONContentType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &internalInvokeApp{}
	h := handler.NewCalculateHandler(fake)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, cluster.InternalInvokePath,
		strings.NewReader(`{"code":"demo","method":"calculate","sessionId":"s1","body":"e30="}`))
	h.InternalInvoke(c)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want 415", w.Code)
	}
	if calls := fake.calls.Load(); calls != 0 {
		t.Fatalf("local execution count = %d, want 0", calls)
	}
}
