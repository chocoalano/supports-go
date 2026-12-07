package httpapi

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/ocr"
)

// A process that dies mid-request leaves uploads behind: the next start removes the old ones.
func TestStartupRemovesAbandonedUploads(t *testing.T) {
	dir, old := t.TempDir(), time.Now().Add(-2*time.Hour)
	write := func(name string, at time.Time) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stale, fresh, other := write("fsa-upload-1.bin", old), write("fsa-upload-2.bin", time.Now()), write("notes.txt", old)
	if err := os.Symlink(other, filepath.Join(dir, "fsa-upload-3.bin")); err != nil {
		t.Skip("SKIPPED: symbolic links are not available:", err)
	}
	if n := SweepStaleUploads(dir, time.Hour); n != 1 {
		t.Fatalf("removed %d", n)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("the abandoned upload is still there")
	}
	for _, keep := range []string{fresh, other, filepath.Join(dir, "fsa-upload-3.bin")} {
		if _, err := os.Lstat(keep); err != nil {
			t.Errorf("%s was removed", keep)
		}
	}
}

func TestAnswersAboutPeopleAreNotCached(t *testing.T) {
	h := newTestServer(t, base, "face")
	r := sendWith(h, "POST", "/api/v1/face/verify", map[string]string{"X-API-Key": "secret"})
	if r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control %q", r.Header().Get("Cache-Control"))
	}
}

type countingOCR struct {
	ocr.Unavailable
	asked *int
}

func (c countingOCR) Ready(context.Context) ocr.Readiness {
	*c.asked++
	return ocr.Readiness{Ready: true}
}

// /ocr/ready needs no key, and answering it means disk work: a flood must not repeat that work.
func TestOCRReadinessIsRememberedBriefly(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_OCR_ENABLED": "true"}
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "ocr")
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Face: face.Unavailable{}, OCR: countingOCR{asked: &asked}})
	for range 5 {
		if r := sendWith(h, "GET", "/api/v1/ocr/ready", nil); r.Code != 200 {
			t.Fatal(r.Code, r.Body)
		}
	}
	if asked != 1 {
		t.Fatalf("the engine was asked %d times", asked)
	}
}
