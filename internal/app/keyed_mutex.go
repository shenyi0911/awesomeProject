package app

import (
	"context"
	"sync"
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
// called exactly once after the critical section.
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
		return func() {
			<-e.sem
			k.release(key)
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
