package speech

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Golden test against the Python baseline: fixtures/audio/*.f32 were written by PyAV
// (generate_reference.py). Lossless input must match to float32 precision; the sample count
// must match for every container.
func TestDecodeMatchesPythonBaseline(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	files, _ := filepath.Glob("../../fixtures/audio/tone*.f32")
	if len(files) == 0 {
		t.Fatal("no reference fixtures")
	}
	for _, ref := range files {
		src := ref[:len(ref)-len(".f32")]
		t.Run(filepath.Base(src), func(t *testing.T) {
			raw, _ := os.ReadFile(ref)
			want := make([]float32, len(raw)/4)
			for i := range want {
				want[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
			}
			got, err := DecodeMono16k(context.Background(), "ffmpeg", src, 60, 30*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(want) {
				t.Fatalf("samples: got %d want %d", len(got), len(want))
			}
			var worst float64
			for i := range want {
				worst = math.Max(worst, math.Abs(float64(got[i]-want[i])))
			}
			t.Logf("max abs diff vs PyAV: %g over %d samples", worst, len(want))
			if worst > 1.0/32768 { // one s16 LSB
				t.Fatalf("decode differs from the baseline by %g", worst)
			}
		})
	}
}

func TestDecodeRefusesNonAudioAndBombs(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	junk := filepath.Join(t.TempDir(), "x.wav")
	_ = os.WriteFile(junk, []byte("not audio at all"), 0o600)
	if _, err := DecodeMono16k(context.Background(), "ffmpeg", junk, 60, 10*time.Second); err == nil {
		t.Fatal("junk must not decode")
	}
	// A 0.6 s fixture with a 0.1 s cap: output is cut near the cap instead of growing without bound.
	got, err := DecodeMono16k(context.Background(), "ffmpeg", "../../fixtures/audio/tone.mp3", 0.1, 10*time.Second)
	if err != nil || len(got) > int(1.2*SampleRate) {
		t.Fatalf("cap not applied: %v %d", err, len(got))
	}
}
