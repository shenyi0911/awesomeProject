package sessionlock

import (
	"context"
	"sync"

	"algorithm-platform/internal/domain/port"
)

// keyedMutex serializes work per string key (for example, a session ID) within one process.
// Entries are reference-counted and dropped once nobody holds or waits on them, so the map
// does not grow without bound.
type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*keyedEntry
}

type keyedEntry struct {
	sem  chan struct{}
	refs int
}

func newKeyedMutex() *keyedMutex {
	return &keyedMutex{m: make(map[string]*keyedEntry)}
}

// acquire blocks until the key is free or ctx is done. The returned release function must be
// called after the critical section (repeated calls are safe).
func (k *keyedMutex) acquire(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	e, ok := k.m[key]
	if !ok {
		e = &keyedEntry{sem: make(chan struct{}, 1)}
		k.m[key] = e
	}
	e.refs++
	k.mu.Unlock()

	select {
	case e.sem <- struct{}{}:
		// If cancellation and semaphore acquisition become ready together, prefer
		// cancellation. This keeps callers from entering a critical section after their
		// request has already been canceled.
		if err := ctx.Err(); err != nil {
			<-e.sem
			k.release(key)
			return nil, err
		}

		var once sync.Once
		return func() {
			once.Do(func() {
				<-e.sem
				k.release(key)
			})
		}, nil
	case <-ctx.Done():
		k.release(key)
		return nil, ctx.Err()
	}
}

func (k *keyedMutex) release(key string) {
	k.mu.Lock()
	if e, ok := k.m[key]; ok {
		e.refs--
		if e.refs == 0 {
			delete(k.m, key)
		}
	}
	k.mu.Unlock()
}

// LocalGuard serializes calls by session ID within one process. It does not
// coordinate multiple platform replicas.
type LocalGuard struct {
	locks *keyedMutex
}

var _ port.SessionExecutionGuard = (*LocalGuard)(nil)

// NewLocalGuard creates a process-local session execution guard.
func NewLocalGuard() *LocalGuard {
	return &LocalGuard{locks: newKeyedMutex()}
}

// Acquire obtains the per-session critical section. The returned release function
// is safe to call more than once.
func (g *LocalGuard) Acquire(ctx context.Context, sessionID string) (func(), error) {
	return g.locks.acquire(ctx, sessionID)
}
