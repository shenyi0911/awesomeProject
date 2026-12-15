package cluster

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestForwarderSignsAndPreservesInvocation(t *testing.T) {
	secret := []byte(strings.Repeat("s", 32))
	verifier, err := NewVerifier(secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != InternalInvokePath {
			t.Errorf("path = %q", r.URL.Path)
		}
		if err := verifier.verify(r); err != nil {
			t.Errorf("signature verification: %v", err)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var got InvokeRequest
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		if got.Code != "demo" || got.Method != "calculate" || got.SessionID != "sess_1" || string(got.Body) != `{"x":1}` {
			t.Errorf("unexpected payload: %#v", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(InvokeResponse{Body: []byte(`{"ok":true}`), Status: 200, SessionID: got.SessionID})
	}))
	defer server.Close()
	f, err := NewForwarder(secret, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.Invoke(context.Background(), server.URL, InvokeRequest{Code: "demo", Method: "calculate", SessionID: "sess_1", Body: []byte(`{"x":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != 200 || got.SessionID != "sess_1" || string(got.Body) != `{"ok":true}` {
		t.Fatalf("unexpected response: %#v", got)
	}
}

func TestForwarderRejectsUnsafeEndpoint(t *testing.T) {
	f, err := NewForwarder([]byte(strings.Repeat("s", 32)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"", "file:///tmp/x", "http://user:pass@localhost", "http://localhost/path?q=1", "http://localhost/platform"} {
		if _, err := f.Invoke(context.Background(), endpoint, InvokeRequest{}); err == nil {
			t.Errorf("expected endpoint %q to be rejected", endpoint)
		}
	}
}

func TestForwarderRejectsMismatchedSessionResponse(t *testing.T) {
	secret := []byte(strings.Repeat("z", 32))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(InvokeResponse{Body: []byte(`{}`), Status: http.StatusOK, SessionID: "some-other-session"})
	}))
	defer server.Close()
	f, err := NewForwarder(secret, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Invoke(context.Background(), server.URL, InvokeRequest{Code: "demo", Method: "calculate", SessionID: "expected-session"})
	if err == nil || !strings.Contains(err.Error(), "mismatched session ID") {
		t.Fatalf("error = %v, want mismatched session ID", err)
	}
}

func TestForwarderRejectsMissingInvocationIdentity(t *testing.T) {
	f, err := NewForwarder([]byte(strings.Repeat("s", 32)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []InvokeRequest{
		{Code: "demo", Method: "calculate"},
		{Method: "calculate", SessionID: "s1"},
		{Code: "demo", SessionID: "s1"},
	} {
		if _, err := f.Invoke(context.Background(), "http://127.0.0.1:1", input); err == nil {
			t.Fatalf("expected invalid invocation identity to be rejected: %#v", input)
		}
	}
}

func TestForwarderRejectsOversizedRequest(t *testing.T) {
	f, err := NewForwarder([]byte(strings.Repeat("s", 32)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	input := InvokeRequest{Code: "demo", Method: "calculate", SessionID: "s1", Body: []byte(strings.Repeat("x", DefaultMaxBody))}
	if _, err := f.Invoke(context.Background(), "http://127.0.0.1:1", input); err == nil || !strings.Contains(err.Error(), "exceeds size limit") {
		t.Fatalf("error = %v, want request size limit", err)
	}
}
