package auth

import (
	"fmt"
	"testing"
	"time"
)

// Tenant names come off the wire: an unbounded stream of new ones must not grow the table forever.
func TestLimiterForgetsExpiredBuckets(t *testing.T) {
	l := NewLimiter(5)
	now := time.Unix(1_000_000, 0)
	l.now = func() time.Time { return now }
	for i := range maxTenantsPerCaller {
		if err := l.Allow("k", fmt.Sprintf("tenant-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(l.buckets) != maxTenantsPerCaller {
		t.Fatalf("expected %d live buckets, got %d", maxTenantsPerCaller, len(l.buckets))
	}
	now = now.Add(2 * time.Minute)
	_ = l.Allow("k", "fresh") // any hit after the window sweeps the expired ones
	if len(l.buckets) > 2 {
		t.Fatalf("expired buckets were not forgotten: %d left", len(l.buckets))
	}
}
