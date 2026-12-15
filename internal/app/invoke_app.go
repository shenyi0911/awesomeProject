// Package app is the application layer. It hosts business orchestration that spans domains and
// infrastructure (invoke -> session -> forward). Handlers only handle protocol conversion and no
// longer depend on runtime implementations.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"algorithm-platform/internal/cluster"
	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/errs"
	"algorithm-platform/internal/domain/manifest"
	"algorithm-platform/internal/domain/port"
	"algorithm-platform/internal/domain/service"
	platformmetrics "algorithm-platform/internal/metrics"
	"algorithm-platform/internal/sessionlock"
	"algorithm-platform/pkg/reqctx"
)

// InvokeResult is the result of one algorithm invocation (body, status code, session ID).
type InvokeResult struct {
	Body      []byte
	Status    int
	SessionID string
}

// InvokeApp orchestrates algorithm invocation: release gate -> session resolution -> forwarding -> response decoration.
type InvokeApp interface {
	Invoke(ctx context.Context, code, method string, body []byte, sessionID string) (*InvokeResult, error)
	// InvokeLocal executes on this process only; it is used exclusively by the authenticated internal receiver.
	InvokeLocal(ctx context.Context, code, method string, body []byte, sessionID string) (*InvokeResult, error)
	Metadata(ctx context.Context, code string) ([]byte, int, error)
	Contract(ctx context.Context, code string) ([]manifest.MethodSpec, error)
}

type invokeApp struct {
	rt              port.Runtime
	algoSvc         service.AlgorithmService
	sessSvc         service.SessionService
	meta            *metaCache
	metrics         *platformmetrics.Metrics
	guard           port.SessionExecutionGuard
	lockWait        time.Duration
	localInstanceID string
	directory       port.InstanceDirectory
	forwarder       InvokeForwarder
}

type InvokeForwarder interface {
	Invoke(context.Context, string, cluster.InvokeRequest) (*cluster.InvokeResponse, error)
}

// NewInvokeApp creates the invocation orchestration service. sessionLockWait bounds how long a
// request waits for the same stateful session; <=0 falls back to 30s.
func NewInvokeApp(rt port.Runtime, algoSvc service.AlgorithmService, sessSvc service.SessionService, metaCacheTTL, sessionLockWait time.Duration, m *platformmetrics.Metrics) *invokeApp {
	return NewInvokeAppWithGuard(rt, algoSvc, sessSvc, metaCacheTTL, sessionLockWait, m, sessionlock.NewLocalGuard())
}

// NewInvokeAppWithGuard allows the session execution policy to be supplied independently
// from invocation orchestration. The default deployment uses a process-local guard;
// a distributed adapter must provide its own lease/fencing semantics.
func NewInvokeAppWithGuard(rt port.Runtime, algoSvc service.AlgorithmService, sessSvc service.SessionService, metaCacheTTL, sessionLockWait time.Duration, m *platformmetrics.Metrics, guard port.SessionExecutionGuard) *invokeApp {
	if sessionLockWait <= 0 {
		sessionLockWait = 30 * time.Second
	}
	if guard == nil {
		guard = sessionlock.NewLocalGuard()
	}
	return &invokeApp{
		rt:       rt,
		algoSvc:  algoSvc,
		sessSvc:  sessSvc,
		meta:     newMetaCache(metaCacheTTL),
		metrics:  m,
		guard:    guard,
		lockWait: sessionLockWait,
	}
}

// ConfigureRouting enables owner-aware routing for existing stateful sessions. A nil forwarder
// keeps single-instance behavior; remote sessions fail closed rather than executing locally.
func (a *invokeApp) ConfigureRouting(localInstanceID string, directory port.InstanceDirectory, forwarder InvokeForwarder) {
	a.localInstanceID, a.directory, a.forwarder = localInstanceID, directory, forwarder
}

func (a *invokeApp) Invoke(ctx context.Context, code, method string, body []byte, sessionID string) (*InvokeResult, error) {
	return a.invoke(ctx, code, method, body, sessionID, true)
}

// InvokeLocal never forwards. It is the only execution path exposed to the signed internal endpoint.
func (a *invokeApp) InvokeLocal(ctx context.Context, code, method string, body []byte, sessionID string) (*InvokeResult, error) {
	return a.invoke(ctx, code, method, body, sessionID, false)
}

func (a *invokeApp) invoke(ctx context.Context, code, method string, body []byte, sessionID string, allowForward bool) (*InvokeResult, error) {
	start := time.Now()
	finalStatus := 0
	var daprDuration time.Duration
	defer func() {
		total := time.Since(start)
		a.observe(code, method, platformmetrics.PhaseTotal, total)
		platform := total
		if daprDuration > 0 {
			platform = total - daprDuration
		}
		a.observe(code, method, platformmetrics.PhasePlatform, platform)
		if a.metrics != nil {
			a.metrics.IncInvoke(code, method, finalStatus)
		}
	}()

	gateStart := time.Now()
	if _, ok := a.rt.Instance(code); !ok {
		a.observe(code, method, platformmetrics.PhaseGate, time.Since(gateStart))
		return nil, errs.NotFoundf("unknown algorithm code: %s", code)
	}
	if err := a.checkReleased(ctx, code); err != nil {
		a.observe(code, method, platformmetrics.PhaseGate, time.Since(gateStart))
		return nil, err
	}
	a.observe(code, method, platformmetrics.PhaseGate, time.Since(gateStart))

	metaStart := time.Now()
	meta, err := a.algorithmMeta(ctx, code)
	a.observe(code, method, platformmetrics.PhaseMeta, time.Since(metaStart))
	if err != nil {
		return nil, err
	}

	var sess *entity.Session
	if meta.stateful {
		// A supplied session already has an authoritative owner. Inspect it without touching or
		// renewing it, then route directly to that exact live generation before local Resolve.
		if allowForward && sessionID != "" && a.directory != nil {
			ownerStart := time.Now()
			owner, inspectErr := a.sessSvc.InspectOwner(ctx, code, sessionID)
			a.observe(code, method, platformmetrics.PhaseSession, time.Since(ownerStart))
			if inspectErr != nil {
				return nil, mapSessionError(inspectErr)
			}
			if owner == nil || owner.OwnerInstanceID == "" || owner.OwnerGeneration <= 0 {
				return nil, errs.New(errs.KindUnavailable, "session owner metadata is incomplete")
			}
			if owner.OwnerInstanceID != a.localInstanceID {
				if a.forwarder == nil {
					return nil, errs.New(errs.KindUnavailable, "session owner is remote but internal forwarding is not configured")
				}
				active, lookupErr := a.directory.GetActive(ctx, owner.OwnerInstanceID, owner.OwnerGeneration)
				if lookupErr != nil || active == nil || active.AdvertiseURL == "" {
					return nil, errs.New(errs.KindUnavailable, "session owner instance is not currently routable")
				}
				forwardStart := time.Now()
				remote, forwardErr := a.forwarder.Invoke(ctx, active.AdvertiseURL, cluster.InvokeRequest{Code: code, Method: method, SessionID: sessionID, Body: body})
				a.observe(code, method, platformmetrics.PhaseForward, time.Since(forwardStart))
				if forwardErr != nil {
					return nil, errs.Wrap(errs.KindUnavailable, forwardErr, "forward invocation to session owner failed; execution outcome may be unknown")
				}
				if remote == nil || remote.SessionID != sessionID || remote.Status < 100 || remote.Status > 599 {
					return nil, errs.New(errs.KindBadGateway, "session owner returned an invalid invocation response")
				}
				finalStatus = remote.Status
				return &InvokeResult{Body: remote.Body, Status: remote.Status, SessionID: remote.SessionID}, nil
			}
		}
		sessionStart := time.Now()
		sess, _, err = a.sessSvc.Resolve(ctx, code, sessionID)
		a.observe(code, method, platformmetrics.PhaseSession, time.Since(sessionStart))
		if err != nil {
			return nil, mapSessionError(err)
		}
	}

	// Stateful algorithms keep their state inside the algorithm process, so overlapping requests
	// that share a session can race. Serialize them: one session runs one call at a time.
	if sess != nil {
		lockCtx, cancelLock := context.WithTimeout(ctx, a.lockWait)
		release, lerr := a.guard.Acquire(lockCtx, sess.SessionID)
		cancelLock()
		if lerr != nil {
			if ctx.Err() != nil {
				return nil, errs.Wrap(errs.KindUnavailable, ctx.Err(), "request canceled while waiting for the session")
			}
			return nil, errs.New(errs.KindTooMany, "session is busy processing another request; retry later")
		}
		defer release()
		if err := a.sessSvc.CheckLease(ctx); err != nil {
			return nil, mapSessionError(err)
		}
	}

	hdr := http.Header{}
	if id := reqctx.IDFrom(ctx); id != "" {
		hdr.Set("X-Request-Id", id)
	}
	if sess != nil {
		hdr.Set("X-Session-Id", sess.SessionID)
	}

	daprStart := time.Now()
	respBody, status, err := a.rt.Invoke(ctx, code, method, http.MethodPost, body, hdr)
	daprDuration = time.Since(daprStart)
	a.observe(code, method, platformmetrics.PhaseDaprCall, daprDuration)
	if err != nil {
		finalStatus = status
		kind := errs.KindBadGateway
		if status == http.StatusServiceUnavailable {
			kind = errs.KindUnavailable
		}
		return nil, errs.Wrap(kind, err, "invoke algorithm failed")
	}

	postStart := time.Now()
	if sess != nil {
		respBody = withSession(respBody, sess.SessionID)
	}
	// Override algorithm metadata with platform values only for the main calculate method;
	// pass other methods through unchanged.
	if method == "calculate" {
		info, _ := a.rt.Instance(code)
		respBody = enrichAlgorithmMeta(respBody, code, meta.name, info)
	}

	res := &InvokeResult{Body: respBody, Status: status}
	if sess != nil {
		res.SessionID = sess.SessionID
	}
	a.observe(code, method, platformmetrics.PhasePostprocess, time.Since(postStart))
	finalStatus = status
	return res, nil
}

// observe records an invocation phase; a nil collector is allowed so tests can skip metrics.
func (a *invokeApp) observe(code, method, phase string, d time.Duration) {
	if a.metrics != nil {
		a.metrics.ObserveInvokePhase(code, method, phase, d)
	}
}

// Metadata proxies the algorithm's self-description endpoint and shares the release gate with
// calculate, preventing bypass of the state check.
func (a *invokeApp) Metadata(ctx context.Context, code string) ([]byte, int, error) {
	start := time.Now()
	defer func() { a.observe(code, "metadata", platformmetrics.PhaseTotal, time.Since(start)) }()
	if _, ok := a.rt.Instance(code); !ok {
		return nil, http.StatusNotFound, errs.NotFoundf("unknown algorithm code: %s", code)
	}
	if err := a.checkReleased(ctx, code); err != nil {
		return nil, http.StatusForbidden, err
	}
	daprStart := time.Now()
	body, status, err := a.rt.Invoke(ctx, code, "metadata", http.MethodGet, nil, nil)
	a.observe(code, "metadata", platformmetrics.PhaseDaprCall, time.Since(daprStart))
	if err != nil {
		return nil, http.StatusBadGateway, errs.Wrap(errs.KindBadGateway, err, "fetch algorithm metadata failed")
	}
	return body, status, nil
}

// Contract returns the platform-side structured method contract (independent of the algorithm process).
func (a *invokeApp) Contract(ctx context.Context, code string) ([]manifest.MethodSpec, error) {
	return a.algoSvc.GetContract(ctx, code)
}

// InvalidateMeta drops the cached metadata of an algorithm after it is updated or deleted.
func (a *invokeApp) InvalidateMeta(code string) {
	a.meta.invalidate(code)
}

func (a *invokeApp) algorithmMeta(ctx context.Context, code string) (algoMeta, error) {
	if meta, ok := a.meta.get(code); ok {
		return meta, nil
	}
	algo, err := a.algoSvc.GetByCode(ctx, code)
	if err != nil {
		return algoMeta{}, err
	}
	meta := algoMeta{name: algo.Name, stateful: algo.Stateful}
	a.meta.set(code, meta)
	return meta, nil
}

// checkReleased maps release-gate rejections from the runtime to domain errors.
func (a *invokeApp) checkReleased(ctx context.Context, code string) error {
	ok, status, msg := a.rt.ReleaseCheck(ctx, code)
	if ok {
		return nil
	}
	switch status {
	case http.StatusNotFound:
		return errs.New(errs.KindNotFound, msg)
	case http.StatusForbidden:
		return errs.New(errs.KindForbidden, msg)
	default:
		return errs.New(errs.KindUnavailable, msg)
	}
}

func mapSessionError(err error) error {
	switch {
	case errors.Is(err, entity.ErrNotFound):
		return errs.New(errs.KindUnauthorized, "session not found or invalid; start a new first request to obtain a new sessionId")
	case errors.Is(err, entity.ErrExpired):
		return errs.New(errs.KindUnauthorized, "session expired; start a new first request to obtain a new sessionId")
	case errors.Is(err, entity.ErrCodeMismatch):
		return errs.New(errs.KindUnauthorized, "sessionId does not match the algorithm code (a session can only be reused by the same algorithm)")
	case errors.Is(err, entity.ErrInactive):
		return errs.New(errs.KindUnauthorized, "session is closed")
	case errors.Is(err, entity.ErrUnownedSession):
		return errs.New(errs.KindUnauthorized, "session predates instance ownership; start a new session to obtain a new sessionId")
	case errors.Is(err, entity.ErrInstanceLeaseLost):
		return errs.New(errs.KindUnavailable, "platform instance lease is no longer current; this instance cannot execute stateful sessions")
	case errors.Is(err, entity.ErrWrongOwner):
		return errs.New(errs.KindUnavailable, "session belongs to another platform instance; route this request to its owner instance")
	case errors.Is(err, entity.ErrTooMany):
		return errs.New(errs.KindTooMany, "the algorithm reached its session limit; reuse an existing sessionId instead of creating a new one")
	default:
		return errs.Wrap(errs.KindInternal, err, "resolve session failed")
	}
}

// withSession injects sessionId into the top level of the algorithm response envelope. Nested
// values stay json.RawMessage, so a large algorithm payload is spliced instead of being fully
// decoded and re-encoded; numeric literals are preserved byte-for-byte.
func withSession(body []byte, sessionID string) []byte {
	env, ok := decodeRawObject(body)
	if !ok {
		return body
	}
	sessRaw, err := json.Marshal(sessionID)
	if err != nil {
		return body
	}
	env["sessionId"] = sessRaw
	return encodeRawObject(env, body)
}

// enrichAlgorithmMeta overrides the algorithm metadata block in the response with platform values.
func enrichAlgorithmMeta(body []byte, code, name string, info port.InstanceInfo) []byte {
	env, ok := decodeRawObject(body)
	if !ok {
		return body
	}
	dataRaw, ok := env["data"]
	if !ok {
		return body
	}
	data, ok := decodeRawObject(dataRaw)
	if !ok {
		return body
	}
	if name == "" {
		name = code
	}
	metaRaw, err := json.Marshal(struct {
		Code      string `json:"code"`
		Name      string `json:"name"`
		Version   string `json:"version"`
		VersionID string `json:"versionId"`
	}{code, name, info.Version, info.VersionID})
	if err != nil {
		return body
	}
	data["algorithm"] = metaRaw
	env["data"] = encodeRawObject(data, dataRaw)
	return encodeRawObject(env, body)
}

// decodeRawObject decodes only the top-level object structure, keeping every value as raw JSON.
// A nil map (JSON null) is rejected so callers never write into a nil map.
func decodeRawObject(body []byte) (map[string]json.RawMessage, bool) {
	var env map[string]json.RawMessage
	if err := json.Unmarshal(body, &env); err != nil || env == nil {
		return nil, false
	}
	return env, true
}

// encodeRawObject re-encodes the top-level envelope, emitting raw values verbatim.
func encodeRawObject(env map[string]json.RawMessage, fallback []byte) []byte {
	out, err := json.Marshal(env)
	if err != nil {
		return fallback
	}
	return out
}
