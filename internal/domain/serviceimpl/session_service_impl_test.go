package serviceimpl

import (
	"context"
	"testing"
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/enum"
)

type healthyLease struct{}

func (healthyLease) Healthy(context.Context) bool { return true }

// fakeSessionRepo implements port.SessionRepository for session service tests.
type fakeSessionRepo struct {
	sess          *entity.Session
	touchCalls    int
	validateCalls int
	validateErr   error
}

func (f *fakeSessionRepo) Create(_ context.Context, s *entity.Session) error { f.sess = s; return nil }
func (f *fakeSessionRepo) CreateLimited(_ context.Context, s *entity.Session, _ int) error {
	f.sess = s
	return nil
}
func (f *fakeSessionRepo) Get(_ context.Context, _ string) (*entity.Session, error) {
	if f.sess == nil {
		return nil, entity.ErrNotFound
	}
	return f.sess, nil
}
func (f *fakeSessionRepo) ValidateActive(_ context.Context, _ string, _ time.Time) error {
	f.validateCalls++
	return f.validateErr
}
func (f *fakeSessionRepo) Touch(_ context.Context, _ string, now, expiresAt time.Time) error {
	f.touchCalls++
	f.sess.LastActiveAt = now
	f.sess.ExpiresAt = expiresAt
	return nil
}
func (f *fakeSessionRepo) Delete(context.Context, string) error       { return nil }
func (f *fakeSessionRepo) DeleteByCode(context.Context, string) error { return nil }
func (f *fakeSessionRepo) DeleteExpired(context.Context, time.Time) (int64, error) {
	return 0, nil
}

func newTestSession(now time.Time) *entity.Session {
	return &entity.Session{
		SessionID:     "sess-1",
		AlgorithmCode: "demo",
		Status:        enum.StatusActive,
		ExpiresAt:     now.Add(2 * time.Hour),
		LastActiveAt:  now.Add(-time.Minute),
	}
}

// TestResolveThrottlesTouch verifies that session renewals do not hit the database on every call.
func TestResolveThrottlesTouch(t *testing.T) {
	ctx := context.Background()
	repo := &fakeSessionRepo{}
	repo.sess = newTestSession(time.Now())
	svc := NewSessionService(repo, time.Hour, 0, 15*time.Second)

	sess, created, err := svc.Resolve(ctx, "demo", "sess-1")
	if err != nil || created || sess == nil {
		t.Fatalf("first resolve failed: %v, created=%v", err, created)
	}
	if repo.touchCalls != 1 {
		t.Fatalf("touchCalls = %d after first resolve, want 1", repo.touchCalls)
	}

	// LastActiveAt was just refreshed; the second resolve must skip the database touch.
	if _, _, err := svc.Resolve(ctx, "demo", "sess-1"); err != nil {
		t.Fatalf("second resolve failed: %v", err)
	}
	if repo.touchCalls != 1 {
		t.Fatalf("touchCalls = %d after second resolve, want 1 (throttled)", repo.touchCalls)
	}
}

// TestResolveTouchEveryRequestWithoutInterval keeps the pre-throttle behavior when the interval
// is disabled.
func TestResolveTouchEveryRequestWithoutInterval(t *testing.T) {
	ctx := context.Background()
	repo := &fakeSessionRepo{}
	repo.sess = newTestSession(time.Now())
	svc := NewSessionService(repo, time.Hour, 0, 0)

	if _, _, err := svc.Resolve(ctx, "demo", "sess-1"); err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if _, _, err := svc.Resolve(ctx, "demo", "sess-1"); err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if repo.touchCalls != 2 {
		t.Fatalf("touchCalls = %d, want 2 when throttling is disabled", repo.touchCalls)
	}
}

func TestResolveRevalidatesPersistedSessionState(t *testing.T) {
	repo := &fakeSessionRepo{sess: newTestSession(time.Now()), validateErr: entity.ErrInactive}
	svc := NewSessionService(repo, time.Hour, 0, time.Minute)
	if _, _, err := svc.Resolve(context.Background(), "demo", "sess-1"); err != entity.ErrInactive {
		t.Fatalf("Resolve error = %v, want ErrInactive", err)
	}
	if repo.validateCalls != 1 {
		t.Fatalf("ValidateActive calls = %d, want 1", repo.validateCalls)
	}
	if repo.touchCalls != 0 {
		t.Fatalf("Touch calls = %d, want 0 for inactive session", repo.touchCalls)
	}
}

func TestOwnedSessionPinsNewSessionToInstanceGeneration(t *testing.T) {
	repo := &fakeSessionRepo{}
	svc := NewOwnedSessionService(repo, time.Hour, 0, time.Minute, "node-a", 7, healthyLease{})
	sess, created, err := svc.Resolve(context.Background(), "demo", "")
	if err != nil || !created {
		t.Fatalf("Resolve() = (%v, %v), want created session", sess, err)
	}
	if sess.OwnerInstanceID != "node-a" || sess.OwnerGeneration != 7 {
		t.Fatalf("owner = %q/%d, want node-a/7", sess.OwnerInstanceID, sess.OwnerGeneration)
	}
}

func TestOwnedSessionRejectsDifferentInstanceGeneration(t *testing.T) {
	repo := &fakeSessionRepo{sess: newTestSession(time.Now())}
	repo.sess.OwnerInstanceID, repo.sess.OwnerGeneration = "node-a", 7
	svc := NewOwnedSessionService(repo, time.Hour, 0, time.Minute, "node-b", 8, healthyLease{})
	if _, _, err := svc.Resolve(context.Background(), "demo", "sess-1"); err != entity.ErrWrongOwner {
		t.Fatalf("Resolve() error = %v, want ErrWrongOwner", err)
	}
}

type unhealthyLease struct{}

func (unhealthyLease) Healthy(context.Context) bool { return false }

func TestOwnedSessionRejectsWorkAfterLeaseLoss(t *testing.T) {
	repo := &fakeSessionRepo{sess: newTestSession(time.Now())}
	repo.sess.OwnerInstanceID, repo.sess.OwnerGeneration = "node-a", 7
	svc := NewOwnedSessionService(repo, time.Hour, 0, time.Minute, "node-a", 7, unhealthyLease{})
	if _, _, err := svc.Resolve(context.Background(), "demo", "sess-1"); err != entity.ErrInstanceLeaseLost {
		t.Fatalf("Resolve() error = %v, want ErrInstanceLeaseLost", err)
	}
}

func TestOwnedSessionRejectsLegacyUnownedSession(t *testing.T) {
	repo := &fakeSessionRepo{sess: newTestSession(time.Now())}
	svc := NewOwnedSessionService(repo, time.Hour, 0, time.Minute, "node-a", 7, healthyLease{})
	if _, _, err := svc.Resolve(context.Background(), "demo", "sess-1"); err != entity.ErrUnownedSession {
		t.Fatalf("Resolve() error = %v, want ErrUnownedSession", err)
	}
}

func TestCheckLeaseRejectsLostOwnership(t *testing.T) {
	svc := NewOwnedSessionService(&fakeSessionRepo{}, time.Hour, 0, time.Minute, "node-a", 7, unhealthyLease{})
	if err := svc.CheckLease(context.Background()); err != entity.ErrInstanceLeaseLost {
		t.Fatalf("CheckLease() = %v, want ErrInstanceLeaseLost", err)
	}
}

func TestInspectOwnerIsReadOnlyAndDoesNotRequireLocalOwnership(t *testing.T) {
	repo := &fakeSessionRepo{sess: newTestSession(time.Now())}
	repo.sess.OwnerInstanceID, repo.sess.OwnerGeneration = "node-a", 7
	svc := NewOwnedSessionService(repo, time.Hour, 0, time.Minute, "node-b", 8, unhealthyLease{})
	sess, err := svc.InspectOwner(context.Background(), "demo", "sess-1")
	if err != nil {
		t.Fatalf("InspectOwner() error = %v", err)
	}
	if sess.OwnerInstanceID != "node-a" || sess.OwnerGeneration != 7 {
		t.Fatalf("owner = %q/%d, want node-a/7", sess.OwnerInstanceID, sess.OwnerGeneration)
	}
	if repo.touchCalls != 0 {
		t.Fatalf("InspectOwner touched session %d times", repo.touchCalls)
	}
	if repo.validateCalls != 1 {
		t.Fatalf("ValidateActive calls = %d, want 1", repo.validateCalls)
	}
}

func TestInspectOwnerRejectsCodeMismatchAndLegacySession(t *testing.T) {
	repo := &fakeSessionRepo{sess: newTestSession(time.Now())}
	svc := NewSessionService(repo, time.Hour, 0, time.Minute)
	if _, err := svc.InspectOwner(context.Background(), "other", "sess-1"); err != entity.ErrCodeMismatch {
		t.Fatalf("code mismatch error = %v", err)
	}
	if _, err := svc.InspectOwner(context.Background(), "demo", "sess-1"); err != entity.ErrUnownedSession {
		t.Fatalf("unowned error = %v", err)
	}
}
