package speech

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
)

// The provider command is given a directory of its own, not the service's.
func TestCommandTTSRunsInItsOwnDirectory(t *testing.T) {
	needsPOSIXShell(t)
	script := filepath.Join(t.TempDir(), "tts.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\npwd\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := NewCommandTTS(&config.TTSSettings{Command: script, Timeout: 10 * time.Second, MaxOutput: 4096}).Synthesize(context.Background(), "a", "v", "+0%", "+0%")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(out)
	got := strings.TrimSpace(string(b))
	cwd, _ := os.Getwd()
	if got == cwd || !strings.Contains(filepath.Base(got), "fsa-tts-") {
		t.Fatalf("ran in %q", got)
	}
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Errorf("the directory was left behind: %v", err)
	}
}
