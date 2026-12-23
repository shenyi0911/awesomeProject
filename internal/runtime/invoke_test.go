package runtime

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"algorithm-platform/internal/domain/manifest"
)

func TestInvokeFallsBackOnlyWhenDaprCannotResolveLocalApp(t *testing.T) {
	const code = "filternet-256hz"
	const input = `{"samples":[1,2]}`

	for _, tc := range []struct {
		name     string
		daprBody string
		want     int
	}{
		{"missing address", `{"errorCode":"ERR_DIRECT_INVOKE","message":"failed to invoke, id: filternet-256hz, err: couldn't find service: filternet-256hz"}`, http.StatusOK},
		{"address timeout", `{"errorCode":"ERR_DIRECT_INVOKE","message":"failed to invoke, id: filternet-256hz, err: timeout waiting for address for app id filternet-256hz"}`, http.StatusOK},
		{"application failure", `{"code":500,"message":"filter failed"}`, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			localApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != input || r.Method != http.MethodPost || r.URL.Path != "/filter" {
					t.Errorf("unexpected local request: %s %s %s, error %v", r.Method, r.URL.Path, body, err)
				}
				if r.Header.Get("X-Session-Id") != "session-1" {
					t.Error("session header was lost")
				}
				fmt.Fprint(w, `{"code":0}`)
			}))
			defer localApp.Close()
			sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, tc.daprBody)
			}))
			defer sidecar.Close()

			inst := &AlgoInstance{
				Code:     code,
				manifest: &manifest.Manifest{},
				appPort:  localApp.Listener.Addr().(*net.TCPAddr).Port,
				daprHTTP: sidecar.Listener.Addr().(*net.TCPAddr).Port,
			}
			inst.healthy.Store(true)
			m := &Manager{opts: Options{InvokeTimeout: 3 * time.Second}, registry: map[string]*AlgoInstance{code: inst}}
			_, status, err := m.Invoke(context.Background(), code, "filter", http.MethodPost, []byte(input), http.Header{"X-Session-Id": {"session-1"}})
			if err != nil || status != tc.want {
				t.Fatalf("status = %d, error = %v, want %d", status, err, tc.want)
			}
			var expectedCalls int32
			if status == http.StatusOK {
				expectedCalls = 1
			}
			if calls.Load() != expectedCalls {
				t.Fatalf("local dispatches = %d, want %d", calls.Load(), expectedCalls)
			}
		})
	}
}
