package instancelease

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/port"
	"algorithm-platform/pkg/logger"
)

// Manager owns one database lease for this process. A lost lease is terminal for this
// process lifetime: it never silently reacquires ownership with an old fencing generation.
type Manager struct {
	repo          port.InstanceLeaseRepository
	lease         entity.PlatformInstanceLease
	ttl, interval time.Duration
	advertiseURL  string
	healthy       atomic.Bool
	started       atomic.Bool
	cancel        context.CancelFunc
	done          chan struct{}
}

func New(repo port.InstanceLeaseRepository, instanceID string, ttl, interval time.Duration) (*Manager, error) {
	return NewWithAdvertiseURL(repo, instanceID, "", ttl, interval)
}

// NewWithAdvertiseURL registers the externally reachable base URL used by peer instances.
func NewWithAdvertiseURL(repo port.InstanceLeaseRepository, instanceID, advertiseURL string, ttl, interval time.Duration) (*Manager, error) {
	advertiseURL = strings.TrimRight(strings.TrimSpace(advertiseURL), "/")
	if advertiseURL != "" {
		u, err := url.Parse(advertiseURL)
		if err != nil || len(advertiseURL) > 512 || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return nil, errors.New("instance advertise URL must be a root absolute http(s) URL without credentials, path, query or fragment")
		}
	}
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "unknown"
		}
		suffix, err := randomHex(8)
		if err != nil {
			return nil, err
		}
		instanceID = host + "-" + suffix
	}
	if len(instanceID) > 128 {
		return nil, errors.New("instance.id must be at most 128 characters")
	}
	token, err := randomHex(24)
	if err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if interval <= 0 {
		interval = 10 * time.Second
	}
	if interval >= ttl {
		return nil, errors.New("instance.heartbeatInterval must be shorter than instance.leaseTTL")
	}
	return &Manager{repo: repo, lease: entity.PlatformInstanceLease{InstanceID: instanceID, OwnerToken: token, AdvertiseURL: advertiseURL}, ttl: ttl, interval: interval, advertiseURL: advertiseURL}, nil
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Start claims the lease and runs heartbeats until ctx is canceled or renewal fails.
// Pass the process-lifetime context, not a startup/request-scoped timeout context.
func (m *Manager) Start(ctx context.Context) error {
	if !m.started.CompareAndSwap(false, true) {
		return errors.New("instance lease manager already started")
	}
	if err := m.repo.Claim(ctx, &m.lease, m.ttl); err != nil {
		m.started.Store(false)
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	m.done = make(chan struct{})
	m.healthy.Store(true)
	go func() { defer close(m.done); m.heartbeat(runCtx) }()
	return nil
}

func (m *Manager) heartbeat(ctx context.Context) {
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// A canceled lifecycle context means this process must stop advertising
			// ownership even if the database lease has not expired yet.
			m.healthy.Store(false)
			return
		case <-ticker.C:
			if err := m.repo.Renew(ctx, m.lease.InstanceID, m.lease.OwnerToken, m.lease.Generation, m.ttl); err != nil {
				m.healthy.Store(false)
				logger.Error("platform instance lease renewal failed; instance is no longer ready", "instance_id", m.lease.InstanceID, "generation", m.lease.Generation, "error", err)
				return
			}
		}
	}
}

func (m *Manager) Healthy(ctx context.Context) bool {
	if !m.healthy.Load() {
		return false
	}
	ok, err := m.repo.IsCurrent(ctx, m.lease.InstanceID, m.lease.OwnerToken, m.lease.Generation)
	if err != nil || !ok {
		m.healthy.Store(false)
		return false
	}
	return true
}

func (m *Manager) Stop(ctx context.Context) error {
	m.healthy.Store(false)
	if !m.started.Swap(false) {
		return nil
	}
	if m.cancel != nil {
		m.cancel()
	}
	if m.done != nil {
		select {
		case <-m.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	err := m.repo.Release(ctx, m.lease.InstanceID, m.lease.OwnerToken, m.lease.Generation)
	return err
}

func (m *Manager) AdvertiseURL() string { return m.advertiseURL }

func (m *Manager) ID() string        { return m.lease.InstanceID }
func (m *Manager) Generation() int64 { return m.lease.Generation }
