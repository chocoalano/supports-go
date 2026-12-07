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

// maxTenantsPerCaller bounds the X-Tenant values counted apart for one key in one window; the
// values past it share one bucket. X-Tenant is whatever the client sends.
const maxTenantsPerCaller = 5000

// Limiter is a per-process fixed-window limiter keyed by caller + tenant, with an optional
// ceiling for a caller across its tenants.
type Limiter struct {
	limit       int
	callerLimit int
	window      time.Duration
	now         func() time.Time

	mu      sync.Mutex
	buckets map[bucketKey]*bucket
	callers map[string]*bucket
	tenants map[string]int // buckets held per caller
	sweepAt time.Time
}

type bucketKey struct {
	caller, tenant string
	overflow       bool
}

type bucket struct {
	start time.Time
	count int
}

// NewLimiter: limit <= 0 disables limiting.
func NewLimiter(limitPerMinute int) *Limiter {
	return &Limiter{limit: limitPerMinute, window: time.Minute, now: time.Now,
		buckets: map[bucketKey]*bucket{}, callers: map[string]*bucket{}, tenants: map[string]int{}}
}

// WithCallerLimit also counts each caller across all tenants; n <= 0 leaves that off.
func (l *Limiter) WithCallerLimit(n int) *Limiter {
	l.callerLimit = n
	return l
}

func (l *Limiter) Allow(caller, tenant string) error {
	if l.limit <= 0 && l.callerLimit <= 0 {
		return nil
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.After(l.sweepAt) {
		for k, b := range l.buckets {
			if now.Sub(b.start) >= l.window {
				delete(l.buckets, k)
				if !k.overflow {
					l.tenants[k.caller]--
				}
			}
		}
		l.sweepAt = now.Add(l.window)
	}

	var total *bucket
	if l.callerLimit > 0 {
		if total = l.callers[caller]; total == nil || now.Sub(total.start) >= l.window {
			total = &bucket{start: now}
			l.callers[caller] = total
		}
		if total.count >= l.callerLimit {
			return l.refuse(total, now, l.callerLimit)
		}
	}
	if l.limit > 0 {
		key := bucketKey{caller: caller, tenant: Tenant(tenant)}
		b := l.buckets[key]
		if b == nil && l.tenants[caller] >= maxTenantsPerCaller {
			key = bucketKey{caller: caller, overflow: true}
			b = l.buckets[key]
		}
		if b == nil && !key.overflow {
			l.tenants[caller]++
		}
		if b == nil || now.Sub(b.start) >= l.window {
			b = &bucket{start: now}
			l.buckets[key] = b
		}
		if b.count >= l.limit {
			return l.refuse(b, now, l.limit)
		}
		b.count++
	}
	if total != nil {
		total.count++
	}
	return nil
}

func (l *Limiter) refuse(b *bucket, now time.Time, limit int) error {
	// Python: int(window - elapsed) + 1
	return apperr.RateLimited(int(b.start.Add(l.window).Sub(now).Seconds())+1, limit)
}

// Tenant is the X-Tenant value as it is counted and logged: trimmed and cut to 64 characters.
func Tenant(header string) string {
	t := strings.TrimSpace(header)
	if r := []rune(t); len(r) > 64 {
		t = string(r[:64])
	}
	return t
}
