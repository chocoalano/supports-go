// Package auth implements X-API-Key checking and the fixed-window rate limiter (GuardDep equivalent).
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"strings"
	"sync"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
)

const DebugCaller = "debug"

type Authenticator struct {
	keys  []entry
	debug bool
}

type entry struct {
	label string
	hash  [32]byte
}

func New(keys []config.APIKey, debug bool) *Authenticator {
	a := &Authenticator{debug: debug}
	for _, k := range keys {
		a.keys = append(a.keys, entry{label: k.Label, hash: sha256.Sum256([]byte(k.Key))})
	}
	return a
}

// Authenticate returns the caller label. No keys configured: 503 unless debug.
// Every configured key is compared (constant time) so timing doesn't reveal which matched.
func (a *Authenticator) Authenticate(presented string) (string, error) {
	if len(a.keys) == 0 {
		if a.debug {
			return DebugCaller, nil
		}
		return "", apperr.APIKeysNotConfigured()
	}
	if presented == "" {
		return "", apperr.MissingKey()
	}
	h := sha256.Sum256([]byte(presented))
	label, found := "", 0
	for _, k := range a.keys {
		if subtle.ConstantTimeCompare(h[:], k.hash[:]) == 1 {
			label, found = k.label, 1
		}
	}
	if found == 0 {
		return "", apperr.Unauthorized()
	}
	return label, nil
}

// Limiter is a per-process fixed-window limiter keyed by caller + tenant.
type Limiter struct {
	limit  int
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	sweepAt time.Time
}

type bucket struct {
	start time.Time
	count int
}

// NewLimiter: limit <= 0 disables limiting.
func NewLimiter(limitPerMinute int) *Limiter {
	return &Limiter{limit: limitPerMinute, window: time.Minute, now: time.Now, buckets: map[string]*bucket{}}
}

func (l *Limiter) Allow(caller, tenant string) error {
	if l.limit <= 0 {
		return nil
	}
	now := l.now()
	key := Scope(caller, tenant)
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.After(l.sweepAt) {
		for k, b := range l.buckets {
			if now.Sub(b.start) >= l.window {
				delete(l.buckets, k)
			}
		}
		l.sweepAt = now.Add(l.window)
	}
	b := l.buckets[key]
	if b == nil || now.Sub(b.start) >= l.window {
		b = &bucket{start: now}
		l.buckets[key] = b
	}
	if b.count >= l.limit {
		// Python: int(window - elapsed) + 1
		retry := int(b.start.Add(l.window).Sub(now).Seconds()) + 1
		return apperr.RateLimited(retry, l.limit)
	}
	b.count++
	return nil
}

// Scope is the rate-limit bucket: caller, plus the X-Tenant workspace when given. Trimmed and cut
// to 64 characters because it comes off the wire (Python app/api/deps.py `scope`).
func Scope(caller, tenant string) string {
	t := strings.TrimSpace(tenant)
	if r := []rune(t); len(r) > 64 {
		t = string(r[:64])
	}
	if t == "" {
		return caller
	}
	return caller + "|" + t
}
