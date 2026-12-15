package instancelease

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"algorithm-platform/internal/domain/do/entity"
)

type fakeLeaseRepo struct {
	mu                             sync.Mutex
	lease                          entity.PlatformInstanceLease
	claimErr, renewErr, releaseErr error
	claims, renewals, releases     int
}

func (f *fakeLeaseRepo) Claim(_ context.Context, l *entity.PlatformInstanceLease, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims++
	if f.claimErr != nil {
		return f.claimErr
	}
	l.Generation = 7
	now := time.Now().UTC()
	l.HeartbeatAt, l.LeaseExpiresAt = now, now.Add(ttl)
	f.lease = *l
	return nil
}
func (f *fakeLeaseRepo) Renew(_ context.Context, id, token string, gen int64, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renewals++
	if f.renewErr != nil {
		return f.renewErr
	}
	if id != f.lease.InstanceID || token != f.lease.OwnerToken || gen != f.lease.Generation {
		return errors.New("fence mismatch")
	}
	f.lease.HeartbeatAt = time.Now().UTC()
	f.lease.LeaseExpiresAt = time.Now().UTC().Add(ttl)
	return nil
}
func (f *fakeLeaseRepo) Release(_ context.Context, id, token string, gen int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releases++
	if id != f.lease.InstanceID || token != f.lease.OwnerToken || gen != f.lease.Generation {
		return errors.New("fence mismatch")
	}
	return f.releaseErr
}
func (f *fakeLeaseRepo) IsCurrent(_ context.Context, id, token string, gen int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return id == f.lease.InstanceID && token == f.lease.OwnerToken && gen == f.lease.Generation && f.lease.LeaseExpiresAt.After(time.Now().UTC()), nil
}

func TestManagerClaimsAndReleasesLease(t *testing.T) {
	repo := &fakeLeaseRepo{}
	m, err := New(repo, "node-a", time.Minute, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if m.Generation() != 7 || !m.Healthy(ctx) {
		t.Fatalf("manager should own generation 7")
	}
	if err := m.Start(ctx); err == nil {
		t.Fatal("second Start should fail")
	}
	if err := m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if m.Healthy(ctx) {
		t.Fatal("stopped manager must not be healthy")
	}
	if repo.claims != 1 || repo.releases != 1 {
		t.Fatalf("claims/releases = %d/%d", repo.claims, repo.releases)
	}
}

func TestManagerMarksUnhealthyAfterLeaseRenewalFailure(t *testing.T) {
	repo := &fakeLeaseRepo{renewErr: errors.New("database unavailable")}
	m, err := New(repo, "node-b", time.Minute, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for m.Healthy(context.Background()) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if m.healthy.Load() {
		t.Fatal("lease renewal failure must mark the instance unhealthy")
	}
	cancel()
}

func TestManagerBecomesUnhealthyWhenLifecycleContextEnds(t *testing.T) {
	repo := &fakeLeaseRepo{}
	m, err := New(repo, "node-lifecycle", time.Minute, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	lifeCtx, cancelLife := context.WithCancel(context.Background())
	if err := m.Start(lifeCtx); err != nil {
		t.Fatal(err)
	}
	if !m.Healthy(context.Background()) {
		t.Fatal("manager should be healthy after claiming the lease")
	}
	cancelLife()
	deadline := time.Now().Add(time.Second)
	for m.healthy.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if m.healthy.Load() || m.Healthy(context.Background()) {
		t.Fatal("manager must become unhealthy when its lifecycle context ends")
	}
	stopCtx, cancelStop := context.WithTimeout(context.Background(), time.Second)
	defer cancelStop()
	if err := m.Stop(stopCtx); err != nil {
		t.Fatal(err)
	}
}

func TestNewRejectsHeartbeatIntervalNotShorterThanLease(t *testing.T) {
	if _, err := New(&fakeLeaseRepo{}, "node-c", time.Second, time.Second); err == nil {
		t.Fatal("expected invalid timing configuration")
	}
}

func TestManagerRegistersAdvertiseURL(t *testing.T) {
	repo := &fakeLeaseRepo{}
	m, err := NewWithAdvertiseURL(repo, "node-public", "https://node.example.test/", time.Minute, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop(context.Background())
	if got := repo.lease.AdvertiseURL; got != "https://node.example.test" {
		t.Fatalf("registered URL = %q", got)
	}
	if got := m.AdvertiseURL(); got != "https://node.example.test" {
		t.Fatalf("manager URL = %q", got)
	}
}

func TestNewWithAdvertiseURLRejectsUnsafeURL(t *testing.T) {
	for _, endpoint := range []string{
		"localhost:8080",
		"ftp://node.example.test",
		"http://user:pass@node.example.test",
		"http://node.example.test?token=x",
		"http://node.example.test/#fragment",
		"http://node.example.test/platform",
	} {
		if _, err := NewWithAdvertiseURL(&fakeLeaseRepo{}, "node-x", endpoint, time.Minute, 10*time.Second); err == nil {
			t.Errorf("expected unsafe advertise URL %q to be rejected", endpoint)
		}
	}
}
