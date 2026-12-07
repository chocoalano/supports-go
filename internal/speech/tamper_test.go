//go:build unix

package speech

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/esas/supports-go/internal/apperr"
)

// A model file changed after provisioning, same size, is never handed to the helper.
func TestChangedSTTModelIsNotLoaded(t *testing.T) {
	stt, starts := scripted(t, "sleep 30")
	if err := os.WriteFile(filepath.Join(stt.model, "model.bin"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := stt.WarmUp(context.Background())
	e, ok := apperr.As(err)
	if !ok || e.Details["reason"] != "model_not_verified" || len(started(t, starts)) != 0 {
		t.Fatalf("err=%v, helper starts=%v", err, started(t, starts))
	}
}
