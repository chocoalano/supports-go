package admission

import (
	"context"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/apperr"
)

func TestFullQueueIsBusy(t *testing.T) {
	g := NewGate(1, 0, time.Second)
	rel, err := g.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.Acquire(context.Background())
	if e, ok := apperr.As(err); !ok || e.Code != "busy" || e.Headers["Retry-After"] == "" {
		t.Fatalf("got %v", err)
	}
	rel()
	rel() // idempotent: slot freed exactly once
	if _, err := g.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestQueueTimeoutAndCancel(t *testing.T) {
	g := NewGate(1, 1, 20*time.Millisecond)
	rel, _ := g.Acquire(context.Background())
	defer rel()
	if _, err := g.Acquire(context.Background()); err == nil {
		t.Fatal("expected busy after queue timeout")
	}
	g2 := NewGate(1, 1, time.Second)
	rel2, _ := g2.Acquire(context.Background())
	defer rel2()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := g2.Acquire(ctx)
	if e, ok := apperr.As(err); !ok || e.Status != 499 {
		t.Fatalf("got %v", err)
	}
}
