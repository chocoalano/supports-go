package liveness

import (
	"testing"
	"time"
)

func hardened(t *testing.T, singleUse bool, minActions int) *Service {
	t.Helper()
	s, err := NewService("secret", time.Minute, 2, []string{"turn_left", "turn_right", "look_up", "look_down"})
	if err != nil {
		t.Fatal(err)
	}
	return s.Harden(singleUse, minActions)
}

func TestChallengeCanBeSpentOnce(t *testing.T) {
	s := hardened(t, true, 1)
	now := time.Unix(1_000_000, 0)
	s.now = func() time.Time { return now }
	c, _, err := s.Issue(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Spend(c); err != nil {
		t.Fatal(err)
	}
	if err := s.Spend(c); err == nil {
		t.Fatal("the same challenge was accepted twice")
	}
	// Forgotten once the token itself no longer verifies.
	now = now.Add(2 * time.Minute)
	other, _, _ := s.Issue(0)
	if err := s.Spend(other); err != nil || len(s.spent) != 1 {
		t.Fatalf("err=%v, remembered=%d", err, len(s.spent))
	}
}

// Off unless asked for: the baseline accepts a token until it expires.
func TestChallengeIsReusableByDefault(t *testing.T) {
	s := hardened(t, false, 1)
	c, _, _ := s.Issue(0)
	for range 3 {
		if err := s.Spend(c); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMinimumActionsOverridesTheRequest(t *testing.T) {
	c, _, _ := hardened(t, false, 2).Issue(1)
	if len(c.Actions) != 2 {
		t.Fatalf("asked for 1 with a minimum of 2, got %v", c.Actions)
	}
	c, _, _ = hardened(t, false, 1).Issue(1)
	if len(c.Actions) != 1 {
		t.Fatalf("minimum 1: got %v", c.Actions)
	}
}
