package serviceimpl

import (
	"context"
	"testing"
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/enum"
)

// fakeSessionRepo implements port.SessionRepository for session service tests.
type fakeSessionRepo struct {
	sess       *entity.Session
	touchCalls int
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
