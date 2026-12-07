package speech

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// The STT helper's log-mel features must equal the Python baseline's bit for bit: the int8
// Whisper model turns differences of 1e-6 into different words (measured, see
// docs/reports/SPEECH_DIFFERENTIAL.md), so there is no tolerance to give here.
func TestSTTFeaturesMatchPythonBaseline(t *testing.T) {
	// The stored golden features come from the darwin/arm64 baseline. Another platform is checked
	// against its own: gen_stt_feature_golden.py there, and the flags that link NumPy's BLAS.
	dir, link := "testdata/features", []string{"-framework", "Accelerate"}
	if other := os.Getenv("FSA_FEATURES_GOLDEN_DIR"); other != "" {
		dir, link = other, strings.Fields(os.Getenv("FSA_FEATURES_BUILD_FLAGS"))
	} else if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skipf("golden features come from the darwin/arm64 baseline; not certified on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	cxx, err := exec.LookPath("c++")
	if err != nil {
		t.Skip("no C++ compiler")
	}
	bin := filepath.Join(t.TempDir(), "features_dump")
	args := []string{"-std=c++17", "-O2", "-I../../native/stt", "../../native/stt/features_dump.cpp", "-o", bin}
	build := exec.Command(cxx, append(args, link...)...)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v\n%s", err, out)
	}
	for _, name := range []string{"speechlike", "short"} {
		t.Run(name, func(t *testing.T) {
			golden, err := os.ReadFile(filepath.Join(dir, name+".mel.f32"))
			if err != nil {
				t.Fatal(err)
			}
			got := filepath.Join(t.TempDir(), "mel.f32")
			if out, err := exec.Command(bin, filepath.Join(dir, name+".audio.f32"), got).CombinedOutput(); err != nil {
				t.Fatalf("features_dump: %v\n%s", err, out)
			}
			have, err := os.ReadFile(got)
			if err != nil {
				t.Fatal(err)
			}
			if len(have) != len(golden) {
				t.Fatalf("size %d, baseline %d", len(have), len(golden))
			}
			if bytes.Equal(have, golden) {
				return
			}
			differing, worst := 0, 0.0
			for i := 0; i+4 <= len(have); i += 4 {
				a := math.Float32frombits(binary.LittleEndian.Uint32(have[i:]))
				b := math.Float32frombits(binary.LittleEndian.Uint32(golden[i:]))
				if a != b {
					differing++
					worst = math.Max(worst, math.Abs(float64(a-b)))
				}
			}
			t.Fatalf("%d of %d values differ from the baseline, worst |delta| %g", differing, len(have)/4, worst)
		})
	}
	t.Run("long", func(t *testing.T) { checkLongFeatures(t, bin, dir) })
}

// lcgAudio is gen_stt_feature_golden.py's integer-only signal: long enough to reach the
// BLAS kernels short inputs never use.
func lcgAudio(n int) []byte {
	floorDiv := func(a, b int64) int64 {
		q := a / b
		if a%b != 0 && (a < 0) != (b < 0) {
			q--
		}
		return q
	}
	x, out := int64(20261207), make([]byte, 4*n)
	for i := 0; i < n; i++ {
		x = (x*1103515245 + 12345) % (1 << 31)
		loud := int64(4)
		if (i/8000)%3 != 0 {
			loud = 1
		}
		tri := int64(i%160 - 80)
		if tri < 0 {
			tri = -tri
		}
		v := floorDiv((x>>16)-16384, loud*2) + tri*120 - 4800
		binary.LittleEndian.PutUint32(out[4*i:], math.Float32bits(float32(float64(v)/32768)))
	}
	return out
}

func checkLongFeatures(t *testing.T, bin, golden string) {
	raw, err := os.ReadFile(filepath.Join(golden, "lcg.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		seconds, digest, _ := strings.Cut(line, " ")
		n, err := strconv.Atoi(seconds)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		in, out := filepath.Join(dir, "audio.f32"), filepath.Join(dir, "mel.f32")
		if err := os.WriteFile(in, lcgAudio(16000*n+7), 0o600); err != nil {
			t.Fatal(err)
		}
		if o, err := exec.Command(bin, in, out).CombinedOutput(); err != nil {
			t.Fatalf("features_dump: %v\n%s", err, o)
		}
		have, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(have)); got != digest {
			t.Errorf("%d s: features differ from the baseline (sha256 %s, want %s)", n, got, digest)
		}
	}
}
