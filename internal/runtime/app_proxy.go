package runtime

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"algorithm-platform/pkg/logger"
)

// startAppProxy starts a local reverse proxy in front of the algorithm app. Dapr talks to this proxy,
// which lets the platform measure time spent inside the algorithm (per method) without scraping daprd.
func (m *Manager) startAppProxy(inst *AlgoInstance) (*http.Server, int, error) {
	inst.mu.Lock()
	appPort, httpPort, grpcPort := inst.appPort, inst.daprHTTP, inst.daprGRPC
	inst.mu.Unlock()

	// Reserve the proxy port explicitly instead of binding :0. A random ephemeral port can land on
	// the algorithm's reserved-but-not-yet-bound APP_PORT, which makes the app exit with
	// "address already in use" and the health check never passes.
	proxyPort := m.reservePort(appPort, httpPort, grpcPort)
	if proxyPort <= 0 {
		return nil, 0, fmt.Errorf("listen algorithm app proxy failed: no free port available")
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort))
	if err != nil {
		m.releasePorts(proxyPort)
		return nil, 0, fmt.Errorf("listen algorithm app proxy failed: %w", err)
	}
	target := &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", appPort)}
	proxy := httputil.NewSingleHostReverseProxy(target)
	// Flush after every write so streaming responses (SSE, progress output) from algorithms pass
	// through without being buffered until the end of the call.
	proxy.FlushInterval = -1
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method := proxyMethod(r.URL.Path)
			observe := m.opts.ObserveAlgorithm != nil && method != ""
			start := time.Now()
			proxy.ServeHTTP(w, r)
			if observe {
				m.opts.ObserveAlgorithm(inst.Code, method, time.Since(start))
			}
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("algorithm app proxy stopped", "code", inst.Code, "error", err)
		}
	}()
	inst.mu.Lock()
	inst.proxyPort = proxyPort
	inst.mu.Unlock()
	return srv, proxyPort, nil
}

// proxyMethod maps an app request path to a bounded method label; health probes are skipped.
func proxyMethod(path string) string {
	p := strings.Trim(path, "/")
	if p == "" {
		return ""
	}
	if i := strings.IndexByte(p, '/'); i >= 0 {
		p = p[:i]
	}
	switch p {
	case "healthz", "health", "ready", "metrics", "dapr":
		return ""
	}
	if !daprMethodPattern.MatchString(p) || strings.Contains(p, "..") {
		return "other"
	}
	return p
}
