package app

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"algorithm-platform/internal/cluster"
	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/do/request"
	"algorithm-platform/internal/domain/manifest"
	"algorithm-platform/internal/domain/port"
)

type routingRuntime struct{ calls atomic.Int32 }

func (*routingRuntime) Start(context.Context)                {}
func (*routingRuntime) Stop()                                {}
func (*routingRuntime) Launch(context.Context, string) error { return nil }
func (*routingRuntime) MaybeKill(context.Context, string)    {}
func (*routingRuntime) Kill(string)                          {}
func (r *routingRuntime) Invoke(context.Context, string, string, string, []byte, http.Header) ([]byte, int, error) {
	r.calls.Add(1)
	return []byte(`{"ok":true}`), http.StatusOK, nil
}
func (*routingRuntime) Instance(string) (port.InstanceInfo, bool) {
	return port.InstanceInfo{Code: "demo", Healthy: true}, true
}
func (*routingRuntime) ReleaseCheck(context.Context, string) (bool, int, string) {
	return true, http.StatusOK, ""
}
func (*routingRuntime) InvalidateRelease(string) {}

type routingAlgorithmService struct{ stateful bool }

func (*routingAlgorithmService) Register(context.Context, request.RegisterAlgorithmRequest) (*entity.Algorithm, error) {
	return nil, errors.New("not implemented")
}
func (*routingAlgorithmService) Update(context.Context, string, request.UpdateAlgorithmRequest) (*entity.Algorithm, error) {
	return nil, errors.New("not implemented")
}
func (*routingAlgorithmService) Delete(context.Context, string) error { return nil }
func (*routingAlgorithmService) GetByID(context.Context, string) (*entity.Algorithm, error) {
	return nil, errors.New("not implemented")
}
func (s *routingAlgorithmService) GetByCode(context.Context, string) (*entity.Algorithm, error) {
	return &entity.Algorithm{Code: "demo", Name: "Demo", Stateful: s.stateful}, nil
}
func (*routingAlgorithmService) List(context.Context, request.ListAlgorithmRequest) ([]entity.Algorithm, int, error) {
	return nil, 0, nil
}
func (*routingAlgorithmService) GetContract(context.Context, string) ([]manifest.MethodSpec, error) {
	return nil, nil
}

type routingSessionService struct {
	owner       *entity.Session
	resolveCall atomic.Int32
}

func (s *routingSessionService) Resolve(context.Context, string, string) (*entity.Session, bool, error) {
	s.resolveCall.Add(1)
	return &entity.Session{SessionID: "sess-1", AlgorithmCode: "demo"}, false, nil
}
func (s *routingSessionService) InspectOwner(context.Context, string, string) (*entity.Session, error) {
	return s.owner, nil
}
func (*routingSessionService) CheckLease(context.Context) error           { return nil }
func (*routingSessionService) DeleteByCode(context.Context, string) error { return nil }
func (*routingSessionService) StartGC(context.Context, time.Duration)     {}

type routingDirectory struct {
	lease *entity.PlatformInstanceLease
	err   error
}

func (d *routingDirectory) GetActive(context.Context, string, int64) (*entity.PlatformInstanceLease, error) {
	return d.lease, d.err
}
func (*routingDirectory) ListActive(context.Context) ([]entity.PlatformInstanceLease, error) {
	return nil, nil
}

type routingForwarder struct {
	calls atomic.Int32
	url   string
	in    cluster.InvokeRequest
	resp  *cluster.InvokeResponse
	err   error
}

func (f *routingForwarder) Invoke(_ context.Context, endpoint string, input cluster.InvokeRequest) (*cluster.InvokeResponse, error) {
	f.calls.Add(1)
	f.url, f.in = endpoint, input
	return f.resp, f.err
}

func TestInvokeRoutesRemoteSessionToExactOwner(t *testing.T) {
	rt := &routingRuntime{}
	sess := &routingSessionService{owner: &entity.Session{SessionID: "sess-1", AlgorithmCode: "demo", OwnerInstanceID: "node-b", OwnerGeneration: 7}}
	forward := &routingForwarder{resp: &cluster.InvokeResponse{Body: []byte(`{"remote":true}`), Status: http.StatusOK, SessionID: "sess-1"}}
	directory := &routingDirectory{lease: &entity.PlatformInstanceLease{InstanceID: "node-b", Generation: 7, AdvertiseURL: "http://node-b:8080"}}
	app := NewInvokeApp(rt, &routingAlgorithmService{stateful: true}, sess, time.Minute, time.Second, nil)
	app.ConfigureRouting("node-a", directory, forward)

	got, err := app.Invoke(context.Background(), "demo", "calculate", []byte(`{"x":1}`), "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if forward.calls.Load() != 1 || rt.calls.Load() != 0 || sess.resolveCall.Load() != 0 {
		t.Fatalf("forward=%d localRuntime=%d localResolve=%d; want 1,0,0", forward.calls.Load(), rt.calls.Load(), sess.resolveCall.Load())
	}
	if forward.url != "http://node-b:8080" || forward.in.SessionID != "sess-1" || string(forward.in.Body) != `{"x":1}` {
		t.Fatalf("unexpected forwarded request: url=%q input=%+v", forward.url, forward.in)
	}
	if got.SessionID != "sess-1" || string(got.Body) != `{"remote":true}` {
		t.Fatalf("unexpected result: %+v", got)
	}
}

func TestInvokeFailsClosedWhenOwnerGenerationIsNotActive(t *testing.T) {
	rt := &routingRuntime{}
	sess := &routingSessionService{owner: &entity.Session{SessionID: "sess-1", AlgorithmCode: "demo", OwnerInstanceID: "node-b", OwnerGeneration: 7}}
	forward := &routingForwarder{resp: &cluster.InvokeResponse{Body: []byte(`{}`), Status: http.StatusOK, SessionID: "sess-1"}}
	app := NewInvokeApp(rt, &routingAlgorithmService{stateful: true}, sess, time.Minute, time.Second, nil)
	app.ConfigureRouting("node-a", &routingDirectory{}, forward)

	if _, err := app.Invoke(context.Background(), "demo", "calculate", nil, "sess-1"); err == nil {
		t.Fatal("expected unavailable owner to fail closed")
	}
	if forward.calls.Load() != 0 || rt.calls.Load() != 0 || sess.resolveCall.Load() != 0 {
		t.Fatalf("stale owner must not execute: forward=%d localRuntime=%d localResolve=%d", forward.calls.Load(), rt.calls.Load(), sess.resolveCall.Load())
	}
}

func TestInvokeExecutesLocallyForLocalOwner(t *testing.T) {
	rt := &routingRuntime{}
	sess := &routingSessionService{owner: &entity.Session{SessionID: "sess-1", AlgorithmCode: "demo", OwnerInstanceID: "node-a", OwnerGeneration: 3}}
	forward := &routingForwarder{resp: &cluster.InvokeResponse{Status: http.StatusOK, SessionID: "sess-1"}}
	app := NewInvokeApp(rt, &routingAlgorithmService{stateful: true}, sess, time.Minute, time.Second, nil)
	app.ConfigureRouting("node-a", &routingDirectory{}, forward)

	if _, err := app.Invoke(context.Background(), "demo", "calculate", nil, "sess-1"); err != nil {
		t.Fatal(err)
	}
	if forward.calls.Load() != 0 || rt.calls.Load() != 1 || sess.resolveCall.Load() != 1 {
		t.Fatalf("local owner path: forward=%d runtime=%d resolve=%d; want 0,1,1", forward.calls.Load(), rt.calls.Load(), sess.resolveCall.Load())
	}
}

func TestInvokeDoesNotFallBackLocallyAfterAmbiguousForwardFailure(t *testing.T) {
	rt := &routingRuntime{}
	sess := &routingSessionService{owner: &entity.Session{SessionID: "sess-1", AlgorithmCode: "demo", OwnerInstanceID: "node-b", OwnerGeneration: 7}}
	forward := &routingForwarder{err: errors.New("connection timed out")}
	directory := &routingDirectory{lease: &entity.PlatformInstanceLease{InstanceID: "node-b", Generation: 7, AdvertiseURL: "http://node-b:8080"}}
	app := NewInvokeApp(rt, &routingAlgorithmService{stateful: true}, sess, time.Minute, time.Second, nil)
	app.ConfigureRouting("node-a", directory, forward)

	if _, err := app.Invoke(context.Background(), "demo", "calculate", []byte(`{"increment":1}`), "sess-1"); err == nil {
		t.Fatal("expected forwarding failure")
	}
	if forward.calls.Load() != 1 || rt.calls.Load() != 0 || sess.resolveCall.Load() != 0 {
		t.Fatalf("ambiguous failure must not retry or execute locally: forward=%d localRuntime=%d localResolve=%d", forward.calls.Load(), rt.calls.Load(), sess.resolveCall.Load())
	}
}
