// Package admission implements bounded concurrency: a semaphore plus a bounded wait queue with timeout.
package admission

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/esas/supports-go/internal/apperr"
)

type Gate struct {
	slots        chan struct{}
	queueDepth   int
	queueTimeout time.Duration

	mu      sync.Mutex
	waiting int
}

func NewGate(maxConcurrent, queueDepth int, queueTimeout time.Duration) *Gate {
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	return &Gate{slots: make(chan struct{}, maxConcurrent), queueDepth: queueDepth, queueTimeout: queueTimeout}
}

// Full reports that no slot is free and the queue has no room: the next caller is refused.
func (g *Gate) Full() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.slots) == cap(g.slots) && g.queueDepth >= 0 && g.waiting >= g.queueDepth
}

// Refusal is the answer a full gate gives.
func (g *Gate) Refusal() error { return apperr.Busy(g.retryAfter()) }

// Acquire returns a release func that frees the slot exactly once.
// Full queue or timeout -> 503 busy with Retry-After; ctx cancel -> 499 client_disconnected.
func (g *Gate) Acquire(ctx context.Context) (func(), error) {
	select {
	case g.slots <- struct{}{}:
		return g.releaser(), nil
	default:
	}
	g.mu.Lock()
	if g.queueDepth >= 0 && g.waiting >= g.queueDepth {
		g.mu.Unlock()
		return nil, apperr.Busy(g.retryAfter())
	}
	g.waiting++
	g.mu.Unlock()
	defer func() { g.mu.Lock(); g.waiting--; g.mu.Unlock() }()

	// queueTimeout <= 0 waits as long as it takes (Python bounded_slot).
	var expire <-chan time.Time
	if g.queueTimeout > 0 {
		timer := time.NewTimer(g.queueTimeout)
		defer timer.Stop()
		expire = timer.C
	}
	select {
	case g.slots <- struct{}{}:
		return g.releaser(), nil
	case <-expire:
		return nil, apperr.Busy(g.retryAfter())
	case <-ctx.Done():
		return nil, apperr.ClientDisconnected()
	}
}

func (g *Gate) releaser() func() {
	var once sync.Once
	return func() { once.Do(func() { <-g.slots }) }
}

func (g *Gate) retryAfter() int {
	s := int(math.Ceil(g.queueTimeout.Seconds()))
	if s < 1 {
		s = 1
	}
	return s
}
