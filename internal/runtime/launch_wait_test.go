package runtime

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAcquireLaunchHonorsContextCancellation(t *testing.T) {
	inst := &AlgoInstance{}
	inst.launching.Store(true)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	started := time.Now()
	acquired, err := acquireLaunch(ctx, inst, time.Second)
	if acquired {
		t.Fatal("canceled caller must not acquire launch slot")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if time.Since(started) > 100*time.Millisecond {
		t.Fatal("launch wait did not react promptly to cancellation")
	}
}

func TestAcquireLaunchTimesOut(t *testing.T) {
	inst := &AlgoInstance{}
	inst.launching.Store(true)

	acquired, err := acquireLaunch(context.Background(), inst, 20*time.Millisecond)
	if acquired {
		t.Fatal("must not acquire a slot held by another launch")
	}
	if !errors.Is(err, errLaunchWaitTimeout) {
		t.Fatalf("error = %v, want errLaunchWaitTimeout", err)
	}
}

func TestAcquireLaunchReturnsWhenConcurrentLaunchIsHealthy(t *testing.T) {
	inst := &AlgoInstance{}
	inst.launching.Store(true)
	go func() {
		time.Sleep(20 * time.Millisecond)
		inst.healthy.Store(true)
		inst.launching.Store(false)
	}()

	acquired, err := acquireLaunch(context.Background(), inst, time.Second)
	if err != nil {
		t.Fatalf("acquireLaunch() error = %v", err)
	}
	if acquired {
		t.Fatal("must not acquire slot after concurrent launch became healthy")
	}
}

func TestAcquireLaunchClaimsFreeSlot(t *testing.T) {
	inst := &AlgoInstance{}
	acquired, err := acquireLaunch(context.Background(), inst, time.Second)
	if err != nil {
		t.Fatalf("acquireLaunch() error = %v", err)
	}
	if !acquired || !inst.launching.Load() {
		t.Fatal("expected caller to claim the free launch slot")
	}
}
