package sessionlock

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestKeyedMutex_SerializesSameKey(t *testing.T) {
	k := newKeyedMutex()

	var mu sync.Mutex
	current, max := 0, 0
	var wg sync.WaitGroup

	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := k.acquire(context.Background(), "same")
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			defer release()

			mu.Lock()
			current++
			if current > max {
				max = current
			}
			mu.Unlock()

			time.Sleep(time.Millisecond)

			mu.Lock()
			current--
			mu.Unlock()
		}()
	}
	wg.Wait()

	if max != 1 {
		t.Errorf("max concurrency for one key = %d, want 1", max)
	}
}

func TestKeyedMutex_DifferentKeysRunConcurrently(t *testing.T) {
	k := newKeyedMutex()

	releaseA, err := k.acquire(context.Background(), "a")
	if err != nil {
		t.Fatalf("acquire a: %v", err)
	}
	defer releaseA()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	releaseB, err := k.acquire(ctx, "b")
	if err != nil {
		t.Fatalf("different key should not block: %v", err)
	}
	releaseB()
}

func TestKeyedMutex_CancelWhileWaitingReleasesEntry(t *testing.T) {
	k := newKeyedMutex()

	release, err := k.acquire(context.Background(), "s")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := k.acquire(ctx, "s"); err == nil {
		t.Fatal("acquire on a held key with a short deadline = nil error, want error")
	}

	release()

	k.mu.Lock()
	entries := len(k.m)
	k.mu.Unlock()
	if entries != 0 {
		t.Errorf("keyed mutex left %d idle entries, want 0", entries)
	}
}

func TestKeyedMutex_ReleaseIsIdempotent(t *testing.T) {
	k := newKeyedMutex()
	release, err := k.acquire(context.Background(), "same")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	release()
	release() // A duplicate cleanup path must not block or corrupt the entry count.

	next, err := k.acquire(context.Background(), "same")
	if err != nil {
		t.Fatalf("acquire after duplicate release: %v", err)
	}
	next()
}

func TestKeyedMutex_CanceledContextDoesNotEnterFreeCriticalSection(t *testing.T) {
	k := newKeyedMutex()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	release, err := k.acquire(ctx, "same")
	if err == nil {
		release()
		t.Fatal("acquire with canceled context unexpectedly succeeded")
	}
	if release != nil {
		t.Fatal("release must be nil when acquire fails")
	}
	k.mu.Lock()
	entries := len(k.m)
	k.mu.Unlock()
	if entries != 0 {
		t.Fatalf("mutex retained %d entries after canceled acquire, want 0", entries)
	}
}
