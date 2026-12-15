package service

import (
	"context"
	"time"

	"algorithm-platform/internal/domain/do/entity"
)

// SessionService handles session orchestration (mint, validation and renewal, expiry cleanup).
type SessionService interface {
	// Resolve resolves the session for a request:
	//   - no sessionId provided -> creates a new session (isNew=true)
	//   - provided and valid    -> renews and reuses it (isNew=false)
	//   - provided but invalid  -> returns the matching error (ErrNotFound / ErrExpired / ErrCodeMismatch / ErrInactive / ErrTooMany / ErrWrongOwner / ErrInstanceLeaseLost)
	Resolve(ctx context.Context, code, providedID string) (*entity.Session, bool, error)
	// InspectOwner performs a read-only lookup and active-state validation for routing. It must not
	// renew the session or require this process to own the session.
	InspectOwner(ctx context.Context, code, sessionID string) (*entity.Session, error)
	// CheckLease verifies that the local process still owns its current instance generation.
	CheckLease(ctx context.Context) error
	// DeleteByCode removes every session of an algorithm (used when the algorithm is deleted).
	DeleteByCode(ctx context.Context, code string) error
	// StartGC starts background cleanup of expired sessions (non-blocking).
	StartGC(ctx context.Context, interval time.Duration)
}
