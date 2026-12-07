package auth

import (
	"strconv"
	"testing"
)

func TestCallerAndTenantAreNotOneString(t *testing.T) {
	l := NewLimiter(1)
	if err := l.Allow("appA", "victim"); err != nil {
		t.Fatal(err)
	}
	if err := l.Allow("appA|victim", ""); err != nil {
		t.Fatalf("a different caller was counted in the same bucket: %v", err)
	}
}

// X-Tenant comes off the wire: any number of values must not mean any amount of memory, and one
// caller's values must not use up another's.
func TestTenantsOfOneCallerAreBounded(t *testing.T) {
	l := NewLimiter(5)
	allowed := 0
	for i := range 3 * maxTenantsPerCaller {
		if l.Allow("laravel", "t"+strconv.Itoa(i)) == nil {
			allowed++
		}
	}
	// Past the bound, new values share one bucket.
	if want := maxTenantsPerCaller + 5; allowed != want || len(l.buckets) != maxTenantsPerCaller+1 {
		t.Fatalf("allowed %d (want %d), buckets %d", allowed, want, len(l.buckets))
	}
	if err := l.Allow("other", "t1"); err != nil {
		t.Fatal(err)
	}
	if err := l.Allow("laravel", "t1"); err != nil {
		t.Fatalf("a tenant already counted keeps its own bucket: %v", err)
	}
}

func TestCallerCeilingCountsAcrossTenants(t *testing.T) {
	l := NewLimiter(100).WithCallerLimit(3)
	for i := range 3 {
		if err := l.Allow("laravel", "t"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if l.Allow("laravel", "t9") == nil {
		t.Fatal("the fourth call of one key went through")
	}
	if err := l.Allow("other", "t9"); err != nil {
		t.Fatal(err)
	}
}
