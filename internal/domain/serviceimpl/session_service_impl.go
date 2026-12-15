package serviceimpl

import (
	"context"
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/enum"
	"algorithm-platform/internal/domain/port"
	"algorithm-platform/internal/domain/service"
	"algorithm-platform/internal/idgen"
	"algorithm-platform/pkg/logger"
)

// sessionService handles session orchestration: mint, validation and renewal, and expiry cleanup (GC).
// The platform is the source of truth for sessions and persists them in PostgreSQL; algorithm
// processes only receive the X-Session-Id header.
type sessionService struct {
	repo port.SessionRepository
	ttl  time.Duration
	// maxPerCode is the maximum number of active sessions per algorithm; <=0 means unlimited (default).
	maxPerCode int
	// touchInterval throttles session renewals: the database is touched at most once per interval
	// per session. <=0 touches on every request (the pre-throttle behavior).
	touchInterval   time.Duration
	ownerInstanceID string
	ownerGeneration int64
	leaseHealth     port.InstanceLeaseHealth
}

var _ service.SessionService = (*sessionService)(nil)

// NewSessionService creates the session service. ttl<=0 falls back to entity.DefaultTTL;
// maxPerCode<0 is treated as 0 (unlimited); touchInterval<=0 renews on every request.
func NewSessionService(repo port.SessionRepository, ttl time.Duration, maxPerCode int, touchInterval time.Duration) *sessionService {
	if ttl <= 0 {
		ttl = entity.DefaultTTL
	}
	if maxPerCode < 0 {
		maxPerCode = 0
	}
	return &sessionService{repo: repo, ttl: ttl, maxPerCode: maxPerCode, touchInterval: touchInterval}
}

// NewOwnedSessionService binds stateful sessions to the current process lease generation.
func NewOwnedSessionService(repo port.SessionRepository, ttl time.Duration, maxPerCode int, touchInterval time.Duration, instanceID string, generation int64, leaseHealth port.InstanceLeaseHealth) *sessionService {
	s := NewSessionService(repo, ttl, maxPerCode, touchInterval)
	s.ownerInstanceID, s.ownerGeneration, s.leaseHealth = instanceID, generation, leaseHealth
	return s
}

// mint creates and persists a new session, returning it with its session ID.
func (s *sessionService) mint(ctx context.Context, code string) (*entity.Session, error) {
	now := time.Now()
	sess := &entity.Session{
		SessionID:     idgen.New("sess_"),
		AlgorithmCode: code,
		Status:        enum.StatusActive,
		// Creation counts as the first request; together with request_count+1 in Touch,
		// RequestCount is the total number of calls served by the session.
		RequestCount:    1,
		CreatedAt:       now,
		ExpiresAt:       now.Add(s.ttl),
		LastActiveAt:    now,
		OwnerInstanceID: s.ownerInstanceID,
		OwnerGeneration: s.ownerGeneration,
	}
	if s.maxPerCode > 0 {
		// Atomic quota: return ErrTooMany at the limit to avoid exceeding it under concurrency.
		if err := s.repo.CreateLimited(ctx, sess, s.maxPerCode); err != nil {
			return nil, err
		}
		return sess, nil
	}
	if err := s.repo.Create(ctx, sess); err != nil {
		return nil, err
	}
	return sess, nil
}

// Resolve resolves the session for a request.
func (s *sessionService) Resolve(ctx context.Context, code, providedID string) (*entity.Session, bool, error) {
	if err := s.CheckLease(ctx); err != nil {
		return nil, false, err
	}
	if providedID == "" {
		sess, err := s.mint(ctx, code)
		if err != nil {
			return nil, false, err
		}
		return sess, true, nil
	}
	sess, err := s.repo.Get(ctx, providedID)
	if err != nil {
		return nil, false, err // Includes entity.ErrNotFound.
	}
	if sess.AlgorithmCode != code {
		return nil, false, entity.ErrCodeMismatch
	}
	now := time.Now()
	// Revalidate against persistence: this entity may have been read before another instance
	// closed/deleted/expired the session.
	if err := s.repo.ValidateActive(ctx, sess.SessionID, now); err != nil {
		if err == entity.ErrExpired {
			_ = s.repo.Delete(ctx, sess.SessionID) // Best-effort cleanup; expiry is already authoritative.
		}
		return nil, false, err
	}
	if s.ownerInstanceID != "" {
		if sess.OwnerInstanceID == "" || sess.OwnerGeneration == 0 {
			return nil, false, entity.ErrUnownedSession
		}
		if sess.OwnerInstanceID != s.ownerInstanceID || sess.OwnerGeneration != s.ownerGeneration {
			return nil, false, entity.ErrWrongOwner
		}
	}
	// Valid: renew (refresh last_active_at and expires_at) and increment the request count.
	// Touching on every request turns each invocation into a database write; throttle renewals
	// to at most one per touchInterval. RequestCount therefore counts recorded renewals, not
	// every individual call, when throttling is enabled.
	if s.touchInterval <= 0 || now.Sub(sess.LastActiveAt) >= s.touchInterval {
		expires := now.Add(s.ttl)
		if err := s.repo.Touch(ctx, sess.SessionID, now, expires); err != nil {
			return nil, false, err
		}
		sess.LastActiveAt = now
		sess.ExpiresAt = expires
	}
	return sess, false, nil
}

// InspectOwner loads authoritative session ownership for routing without touching the session.
// It deliberately does not call CheckLease: a non-owner node must be able to discover the owner.
func (s *sessionService) InspectOwner(ctx context.Context, code, sessionID string) (*entity.Session, error) {
	if sessionID == "" {
		return nil, entity.ErrNotFound
	}
	sess, err := s.repo.Get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if sess.AlgorithmCode != code {
		return nil, entity.ErrCodeMismatch
	}
	if sess.OwnerInstanceID == "" || sess.OwnerGeneration <= 0 {
		return nil, entity.ErrUnownedSession
	}
	if err := s.repo.ValidateActive(ctx, sess.SessionID, time.Now()); err != nil {
		return nil, err
	}
	return sess, nil
}

// CheckLease verifies that this process still owns its current instance generation.
func (s *sessionService) CheckLease(ctx context.Context) error {
	if s.ownerInstanceID != "" && (s.leaseHealth == nil || !s.leaseHealth.Healthy(ctx)) {
		return entity.ErrInstanceLeaseLost
	}
	return nil
}

// DeleteByCode removes all sessions of an algorithm (called when the algorithm is deleted).
func (s *sessionService) DeleteByCode(ctx context.Context, code string) error {
	return s.repo.DeleteByCode(ctx, code)
}

// StartGC starts background cleanup of expired sessions (non-blocking). interval<=0 falls back to 5 minutes.
func (s *sessionService) StartGC(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n, err := s.repo.DeleteExpired(ctx, time.Now())
				if err != nil {
					logger.Warn("clean expired sessions failed", "error", err)
				} else if n > 0 {
					logger.Info("expired sessions cleaned", "count", n)
				}
			}
		}
	}()
}
