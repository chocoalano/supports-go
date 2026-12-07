package speech

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
)

// TestEdgeTTSNetwork is opt-in because it contacts an external provider. It
// verifies real non-empty MP3 bytes and ffprobe decodability, not a mock or a
// silent placeholder.
func TestEdgeTTSNetwork(t *testing.T) {
	if os.Getenv("FSA_TTS_NETWORK_TEST") != "1" {
		t.Skip("set FSA_TTS_NETWORK_TEST=1 to run authorized Edge provider verification")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is required to verify the returned audio")
	}
	cfg := &config.TTSSettings{Provider: "edge", DefaultVoice: "id-ID-ArdiNeural", Timeout: 30 * time.Second, MaxOutput: 10 << 20}
	provider := NewEdgeTTS(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()
	reader, err := provider.Synthesize(ctx, "Ini adalah uji audio sintetis.", "id-ID-ArdiNeural", "+0%", "+0%")
	if err != nil {
		t.Fatal(err)
	}
	audio, err := io.ReadAll(reader)
	if err != nil || len(audio) < 128 {
		t.Fatalf("provider returned unusable audio: %v, %d bytes", err, len(audio))
	}
	probe := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-f", "mp3", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", "pipe:0")
	probe.Stdin = bytes.NewReader(audio)
	out, err := probe.Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("ffprobe could not decode Edge MP3: %v %q", err, out)
	}
}
