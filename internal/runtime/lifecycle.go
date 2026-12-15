package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"algorithm-platform/pkg/logger"
)

// Runtime timing constants kept in one place instead of scattered magic numbers.
const (
	launchInProgressWait = 90 * time.Second       // Maximum wait for a concurrent launch to finish.
	launchInProgressPoll = 200 * time.Millisecond // Poll interval while waiting for a concurrent launch.
	healthCheckTimeout   = 60 * time.Second       // Maximum wait for the process health endpoint.
	healthCheckInterval  = 1 * time.Second        // Health probe interval.
	restartBackoffUnit   = 3 * time.Second        // Linear restart backoff unit.
	releaseCheckTimeout  = 5 * time.Second        // Timeout for the detached release-status query.
	healthProbeTimeout   = 5 * time.Second        // Per-probe timeout so a silent endpoint cannot block launch forever.
)

// instanceLogKeep bounds how many per-instance log files are retained on disk.
const instanceLogKeep = 10

// launch starts one algorithm instance and waits until it is ready, downloading the released
// version files from object storage first.
func (m *Manager) launch(ctx context.Context, inst *AlgoInstance) error {
	if err := m.ensureStaged(ctx, inst); err != nil {
		return fmt.Errorf("prepare algorithm %s failed (not launched): %w", inst.Code, err)
	}

	inst.mu.Lock()
	appPort := inst.appPort
	mfst := inst.manifest
	inst.mu.Unlock()
	if mfst == nil {
		return fmt.Errorf("algorithm %s has no launch contract bound", inst.Code)
	}
	if !waitPortFree(appPort, 10*time.Second) {
		return fmt.Errorf("listen port %d of algorithm %s is already in use; check for port conflicts", appPort, inst.Code)
	}

	// New launch round: clear the stopping flag from the previous round.
	inst.mu.Lock()
	inst.stopping = false
	inst.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("launch of algorithm %s canceled: %w", inst.Code, err)
	}
	if rc := m.rootCtx.Load(); rc != nil {
		if rc.(context.Context).Err() != nil {
			return fmt.Errorf("launch of algorithm %s canceled: service is shutting down", inst.Code)
		}
	}
	if m.stopped.Load() {
		return fmt.Errorf("launch of algorithm %s canceled: runtime is stopping", inst.Code)
	}
	// Re-check right before starting: publish/archive may have changed the released version during staging.
	if err := m.verifyReleaseUnchanged(ctx, inst); err != nil {
		return err
	}
	exitCh, err := m.startInstance(inst)
	if err != nil {
		return fmt.Errorf("start algorithm %s failed: %w", inst.Code, err)
	}
	if !m.waitHealthy(ctx, inst, exitCh) {
		m.killProcess(inst)
		return fmt.Errorf("algorithm %s health check timed out or the process exited early (check entry, port and process logs)", inst.Code)
	}
	// The release may have changed after the pre-start check but before the process
	// became ready. Re-check after health succeeds so an archive/publish racing with
	// process creation cannot leave an obsolete version running.
	if err := m.verifyReleaseUnchanged(ctx, inst); err != nil {
		m.killProcess(inst)
		return err
	}
	if !markHealthyIfRunning(inst) {
		m.killProcess(inst)
		return fmt.Errorf("algorithm %s exited or was reclaimed before becoming ready", inst.Code)
	}
	inst.mu.Lock()
	inst.restarts = 0
	ver := inst.version
	staging := inst.stagingDir
	inst.mu.Unlock()
	m.cleanupOldStaging(inst.Code, staging)
	logger.Info("algorithm ready", "code", inst.Code, "version", ver, "app-port", appPort)
	return nil
}

// waitPortFree waits for a port to become free, giving a just-reclaimed process time to release
// it before the next launch binds the same port.
func waitPortFree(port int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if isPortFree(port) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// launchWithRetry retries a startup launch with exponential backoff, so a transient download or
// dependency failure does not leave the algorithm permanently down until the next publish.
func (m *Manager) launchWithRetry(ctx context.Context, inst *AlgoInstance) {
	for attempt := 1; attempt <= startupLaunchAttempts; attempt++ {
		if inst.healthy.Load() {
			return
		}
		if inst.launching.CompareAndSwap(false, true) {
			err := func() error {
				defer inst.launching.Store(false)
				return m.launch(ctx, inst)
			}()
			if err == nil {
				return
			}
			logger.Warn("startup launch failed", "code", inst.Code, "attempt", attempt, "error", err)
		}
		delay := startupRetryBaseDelay * time.Duration(1<<(attempt-1))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
	logger.Error("launch retries exhausted", "code", inst.Code, "attempts", startupLaunchAttempts)
}

// Launch is triggered by the publish action: registers and synchronously launches code, blocking
// until it is ready or the launch times out. When a healthy instance is already running, Launch
// verifies that it still serves the currently released version; publishing a new version reclaims
// the stale process first and then starts the newly released one.
func (m *Manager) Launch(ctx context.Context, code string) error {
	inst, err := m.registerCode(ctx, code)
	if err != nil {
		return fmt.Errorf("register algorithm %s failed: %w", code, err)
	}
	if inst.healthy.Load() && m.runningCurrentVersion(ctx, inst) {
		return nil
	}
	if inst.healthy.Load() {
		// The released version changed while the previous process was still running: reclaim it
		// so the launch below stages and starts the newly released version.
		logger.Info("released version changed; reclaiming stale process before relaunch", "code", code)
		m.kill(inst)
	}
	acquired, err := acquireLaunch(ctx, inst, launchInProgressWait)
	if err != nil {
		if errors.Is(err, errLaunchWaitTimeout) {
			return fmt.Errorf("launch of algorithm %s timed out (another launch is still in progress)", code)
		}
		return fmt.Errorf("launch of algorithm %s canceled while waiting: %w", code, err)
	}
	if !acquired {
		return nil // A concurrent launch completed successfully.
	}
	defer inst.launching.Store(false)
	return m.launch(ctx, inst)
}

// runningCurrentVersion reports whether a healthy instance still serves the currently released
// version. It returns true when the version cannot be resolved, so a lookup failure never tears
// down a healthy process.
func (m *Manager) runningCurrentVersion(ctx context.Context, inst *AlgoInstance) bool {
	inst.mu.Lock()
	versionID := inst.versionID
	inst.mu.Unlock()
	if versionID == "" {
		return true
	}
	if m.opts.Resolver == nil {
		return true
	}
	latestID, _, status, err := m.opts.Resolver.LatestReleasedVersion(ctx, inst.Code)
	if err != nil || status != statusReleased {
		logger.Warn("cannot verify running version against the released version; keeping the process", "code", inst.Code, "error", err)
		return true
	}
	return latestID == versionID
}

// MaybeKill is triggered by the archive action: reclaims the process only when the algorithm has no
// released version left.
func (m *Manager) MaybeKill(ctx context.Context, code string) {
	inst, ok := m.getInstance(code)
	if !ok || !inst.hasProcess() {
		return
	}
	// Archiving may happen while the request is finishing, so use a detached timeout context for the status query.
	checkCtx, cancel := context.WithTimeout(context.Background(), releaseCheckTimeout)
	defer cancel()
	released, err := m.isReleased(checkCtx, code)
	if err != nil {
		logger.Warn("release status query failed; keeping the algorithm process", "code", code, "error", err)
		return
	}
	if released {
		logger.Info("algorithm still has a released version; keeping the process", "code", code)
		return
	}
	logger.Info("algorithm has no released version; reclaiming the process", "code", code)
	m.kill(inst)
}

func (inst *AlgoInstance) hasProcess() bool {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.cmd != nil
}

// kill stops the instance process and clears its local staging (reclaim never triggers auto restart).
func (m *Manager) kill(inst *AlgoInstance) {
	inst.mu.Lock()
	inst.stopping = true
	cmd := inst.cmd
	inst.cmd = nil
	inst.healthy.Store(false)
	staging := inst.stagingDir
	inst.manifest = nil
	inst.dir = ""
	inst.version = ""
	inst.versionID = ""
	inst.stagingDir = ""
	inst.mu.Unlock()

	killProcessTree(cmd)
	if staging != "" {
		if err := os.RemoveAll(staging); err != nil {
			logger.Warn("clean staging directory failed", "dir", staging, "error", err)
		} else {
			logger.Info("staging directory cleaned", "dir", staging)
		}
	}
}

// killProcess reclaims only the process and keeps staging, so the next launch can reuse it after
// a launch or health-check failure.
func (m *Manager) killProcess(inst *AlgoInstance) {
	inst.mu.Lock()
	inst.stopping = true
	cmd := inst.cmd
	inst.cmd = nil
	inst.healthy.Store(false)
	inst.mu.Unlock()
	killProcessTree(cmd)
}

// isReleased reports whether the algorithm's latest version is released.
// On error callers must keep the current state and must not kill the process.
func (m *Manager) isReleased(ctx context.Context, code string) (bool, error) {
	if m.opts.Resolver == nil {
		return false, fmt.Errorf("VersionResolver is not configured")
	}
	_, _, status, err := m.opts.Resolver.LatestReleasedVersion(ctx, code)
	if err != nil {
		return false, err
	}
	return status == statusReleased, nil
}

// verifyReleaseUnchanged ensures the staged version is still the active released version. This closes
// the race where an algorithm is archived or a new version is published while staging is in progress.
func (m *Manager) verifyReleaseUnchanged(ctx context.Context, inst *AlgoInstance) error {
	if m.opts.Resolver == nil {
		return fmt.Errorf("VersionResolver is not configured")
	}
	versionID, _, status, err := m.opts.Resolver.LatestReleasedVersion(ctx, inst.Code)
	if err != nil {
		return fmt.Errorf("check release status before launch failed: %w", err)
	}
	inst.mu.Lock()
	stagedVersionID := inst.versionID
	inst.mu.Unlock()
	if status != statusReleased || versionID == "" {
		return fmt.Errorf("algorithm %s has no released version; launch canceled", inst.Code)
	}
	if stagedVersionID != "" && versionID != stagedVersionID {
		return fmt.Errorf("released version of algorithm %s changed during launch; aborting to avoid starting a stale version", inst.Code)
	}
	return nil
}

// startInstance builds and starts the dapr run process and returns a channel signaling process exit.
func (m *Manager) startInstance(inst *AlgoInstance) (<-chan struct{}, error) {
	inst.mu.Lock()
	mfst := inst.manifest
	dir := inst.dir
	appPort := inst.appPort
	httpPort := inst.daprHTTP
	grpcPort := inst.daprGRPC
	inst.mu.Unlock()

	if mfst == nil {
		return nil, fmt.Errorf("manifest is not bound")
	}
	parts := strings.Fields(mfst.Entry)
	if len(parts) == 0 {
		return nil, fmt.Errorf("manifest entry is empty")
	}
	// Dapr injects APP_PORT=<app-port> into the algorithm process. An intermediate proxy on a
	// different port would make the app bind Dapr's app-port instead of its own APP_PORT and exit
	// with "address already in use", so Dapr must reach the algorithm directly.
	args := []string{
		"run",
		"--app-id", inst.Code,
		"--app-port", strconv.Itoa(appPort),
		"--dapr-http-port", strconv.Itoa(httpPort),
		"--dapr-grpc-port", strconv.Itoa(grpcPort),
		"--placement-host-address", "",
		"--scheduler-host-address", "",
		"--",
	}
	args = append(args, parts...)

	cmd := exec.Command(m.opts.DaprBin, args...)
	cmd.Dir = dir
	cmd.Env = algorithmEnv(appPort)
	// Isolate algorithm and daprd output into a per-instance log file instead of mixing it into
	// the platform stdout, so issues can be traced per algorithm after the fact.
	logFile, lerr := m.openInstanceLog(inst.Code)
	if lerr != nil {
		return nil, fmt.Errorf("open algorithm log file failed: %w", lerr)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	inst.mu.Lock()
	inst.cmd = cmd
	inst.mu.Unlock()

	exitCh := make(chan struct{})
	go m.watchProcess(inst, cmd, exitCh)
	return exitCh, nil
}

// watchProcess waits for the process to exit; unless the instance was reclaimed intentionally,
// it auto-restarts within the configured limit.
func (m *Manager) watchProcess(inst *AlgoInstance, cmd *exec.Cmd, exitCh chan struct{}) {
	err := cmd.Wait()
	if closer, ok := cmd.Stdout.(io.Closer); ok {
		_ = closer.Close()
	}
	close(exitCh)

	inst.mu.Lock()
	if inst.cmd == cmd {
		inst.cmd = nil
	}
	inst.healthy.Store(false)
	stopping := inst.stopping
	inst.mu.Unlock()

	if stopping {
		logger.Info("algorithm process reclaimed", "code", inst.Code)
		return
	}
	logger.Warn("algorithm process exited", "code", inst.Code, "error", err)
	m.scheduleRestart(inst)
}

// openInstanceLog opens an append-only log file for one algorithm instance. Logs live outside the
// version staging directories so they survive publish swaps and staging cleanup.
func (m *Manager) openInstanceLog(code string) (*os.File, error) {
	dir := filepath.Join(m.opts.Workspace, code, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, "instance-"+time.Now().Format("20060102-150405.000")+".log")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	pruneInstanceLogs(dir)
	return f, nil
}

// pruneInstanceLogs removes the oldest per-instance log files beyond the retention limit.
func pruneInstanceLogs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	logs := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			logs = append(logs, e.Name())
		}
	}
	if len(logs) <= instanceLogKeep {
		return
	}
	sort.Strings(logs) // Timestamped names sort chronologically.
	for _, name := range logs[:len(logs)-instanceLogKeep] {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			logger.Warn("remove old instance log failed", "file", filepath.Join(dir, name), "error", err)
		}
	}
}

// scheduleRestart retries with linear backoff up to the configured limit.
func (m *Manager) scheduleRestart(inst *AlgoInstance) {
	if m.opts.MaxRestarts <= 0 {
		return
	}
	inst.mu.Lock()
	inst.restarts++
	attempt := inst.restarts
	inst.mu.Unlock()

	if attempt > m.opts.MaxRestarts {
		logger.Error("algorithm process keeps exiting; restart limit reached", "code", inst.Code, "attempts", attempt)
		return
	}

	var ctx context.Context
	if rc := m.rootCtx.Load(); rc != nil {
		ctx = rc.(context.Context)
	} else {
		ctx = context.Background()
	}
	released, err := m.isReleased(ctx, inst.Code)
	if err != nil || !released {
		return
	}
	delay := time.Duration(attempt) * restartBackoffUnit
	logger.Warn("algorithm process exited unexpectedly; scheduling restart", "code", inst.Code, "attempt", attempt, "delay", delay)
	go func() {
		select {
		case <-time.After(delay):
			// The instance may have been reclaimed meanwhile (archive or publish rollback); do not restart then.
			inst.mu.Lock()
			stopped := inst.stopping
			inst.mu.Unlock()
			if stopped {
				return
			}
			m.launchWithRetry(ctx, inst)
		case <-ctx.Done():
		}
	}()
}

// markHealthyIfRunning publishes readiness only while the process is still the
// instance's current process. The mutex serializes this transition with watchProcess
// and kill, preventing a late health check from resurrecting an exited/reclaimed instance.
func markHealthyIfRunning(inst *AlgoInstance) bool {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.cmd == nil || inst.stopping {
		return false
	}
	inst.healthy.Store(true)
	return true
}

// waitHealthy blocks until the algorithm becomes healthy for up to healthCheckTimeout, returning false
// early if the process exits or ctx is canceled.
func (m *Manager) waitHealthy(ctx context.Context, inst *AlgoInstance, exitCh <-chan struct{}) bool {
	inst.mu.Lock()
	appPort := inst.appPort
	mfst := inst.manifest
	inst.mu.Unlock()
	if mfst == nil {
		return false
	}
	url := fmt.Sprintf("http://localhost:%d%s", appPort, mfst.Health)
	deadline := time.After(healthCheckTimeout)
	ticker := time.NewTicker(healthCheckInterval)
	defer ticker.Stop()
	for {
		probeCtx, cancel := context.WithTimeout(ctx, healthProbeTimeout)
		req, rerr := http.NewRequestWithContext(probeCtx, http.MethodGet, url, nil)
		healthy := false
		if rerr == nil {
			if resp, err := http.DefaultClient.Do(req); err == nil {
				healthy = resp.StatusCode == 200
				_ = resp.Body.Close()
			}
		}
		cancel()
		if healthy {
			return true
		}
		select {
		case <-exitCh:
			return false
		case <-ctx.Done():
			return false
		case <-deadline:
			return false
		case <-ticker.C:
		}
	}
}

var errLaunchWaitTimeout = errors.New("timed out waiting for concurrent launch")

// acquireLaunch waits for the current launch to finish, or atomically claims the launch slot.
// It returns acquired=false when another launch has already made the instance healthy.
func acquireLaunch(ctx context.Context, inst *AlgoInstance, timeout time.Duration) (bool, error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(launchInProgressPoll)
	defer ticker.Stop()
	for {
		if err := waitCtx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return false, errLaunchWaitTimeout
			}
			return false, err
		}
		if inst.healthy.Load() {
			return false, nil
		}
		if inst.launching.CompareAndSwap(false, true) {
			// A concurrent launch can publish healthy and release its slot between the
			// healthy check above and this CAS. Recheck after claiming to avoid a duplicate.
			if inst.healthy.Load() {
				inst.launching.Store(false)
				return false, nil
			}
			return true, nil
		}
		select {
		case <-waitCtx.Done():
		case <-ticker.C:
		}
	}
}
