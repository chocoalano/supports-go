package speech

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
)

func resolveOfflineTestPaths(t *testing.T) (string, string) {
	t.Helper()
	helper := os.Getenv("FSA_TTS_OFFLINE_HELPER_E2E")
	if helper == "" {
		cand := filepath.Join("..", "..", "bin", "native", "fsa-tts-helper")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			abs, _ := filepath.Abs(cand)
			helper = abs
		}
	}
	modelDir := os.Getenv("FSA_TTS_OFFLINE_MODEL_DIR_E2E")
	if modelDir == "" {
		cand := filepath.Join("..", "..", "models", "tts")
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			abs, _ := filepath.Abs(cand)
			modelDir = abs
		}
	}
	return helper, modelDir
}

type audioMetrics struct {
	Codec      string
	SampleRate int
	Channels   int
	Duration   float64
	RMSdBFS    float64
	PeakdBFS   float64
	SHA256     string
	Bytes      int
}

func probeAndMeasureMP3(t *testing.T, mp3 []byte) audioMetrics {
	t.Helper()
	if !LooksLikeMP3(mp3) {
		t.Fatalf("audio does not look like MP3 (len=%d)", len(mp3))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tmpFile := filepath.Join(t.TempDir(), "sample.mp3")
	if err := os.WriteFile(tmpFile, mp3, 0o600); err != nil {
		t.Fatalf("write temp mp3: %v", err)
	}

	probe := exec.CommandContext(ctx, "ffprobe",
		"-v", "error",
		"-show_entries", "stream=codec_name,sample_rate,channels,duration:format=duration",
		"-of", "json",
		tmpFile,
	)
	out, err := probe.Output()
	if err != nil {
		t.Fatalf("ffprobe failed: %v", err)
	}
	var parsed struct {
		Streams []struct {
			CodecName  string `json:"codec_name"`
			SampleRate string `json:"sample_rate"`
			Channels   int    `json:"channels"`
			Duration   string `json:"duration"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil || len(parsed.Streams) == 0 {
		t.Fatalf("unexpected ffprobe json: %v %s", err, out)
	}
	st := parsed.Streams[0]
	sr, err := strconv.Atoi(st.SampleRate)
	if err != nil || sr <= 0 {
		t.Fatalf("invalid sample rate: %q", st.SampleRate)
	}
	durStr := st.Duration
	if durStr == "" {
		durStr = parsed.Format.Duration
	}
	dur, err := strconv.ParseFloat(durStr, 64)
	if err != nil || dur <= 0 {
		t.Fatalf("invalid duration: %q", durStr)
	}

	// Decode MP3 to raw s16le PCM to compute exact RMS and Peak in dBFS.
	dec := exec.CommandContext(ctx, "ffmpeg",
		"-nostdin", "-v", "error",
		"-f", "mp3", "-i", "pipe:0",
		"-ac", "1", "-f", "s16le", "pipe:1",
	)
	dec.Stdin = bytes.NewReader(mp3)
	pcm, err := dec.Output()
	if err != nil || len(pcm) < 4 {
		t.Fatalf("ffmpeg decode failed: %v (pcm bytes=%d)", err, len(pcm))
	}
	n := len(pcm) / 2
	var sumSq float64
	var peak float64
	for i := 0; i < n; i++ {
		s := float64(int16(binary.LittleEndian.Uint16(pcm[2*i:]))) / 32768.0
		sumSq += s * s
		if a := math.Abs(s); a > peak {
			peak = a
		}
	}
	rms := math.Sqrt(sumSq / float64(n))
	rmsDB := -120.0
	if rms > 0 {
		rmsDB = 20.0 * math.Log10(rms)
	}
	peakDB := -120.0
	if peak > 0 {
		peakDB = 20.0 * math.Log10(peak)
	}
	sum := sha256.Sum256(mp3)
	return audioMetrics{
		Codec:      st.CodecName,
		SampleRate: sr,
		Channels:   st.Channels,
		Duration:   dur,
		RMSdBFS:    rmsDB,
		PeakdBFS:   peakDB,
		SHA256:     hex.EncodeToString(sum[:]),
		Bytes:      len(mp3),
	}
}

func TestProsodyAndMP3Helpers(t *testing.T) {
	if rMin, rMax := TTSRateRange("offline"); rMin != -50 || rMax != 100 {
		t.Fatalf("offline rate range: %d..%d", rMin, rMax)
	}
	if rMin, rMax := TTSRateRange("command"); rMin != -100 || rMax != 100 {
		t.Fatalf("external rate range: %d..%d", rMin, rMax)
	}
	if n, ok := ParseProsodyPercent("+25%", -50, 100); !ok || n != 25 {
		t.Fatalf("expected +25%% valid, got %d %v", n, ok)
	}
	if _, ok := ParseProsodyPercent("-80%", -50, 100); ok {
		t.Fatal("-80% must fail for -50..100")
	}
	if !LooksLikeMP3([]byte{'I', 'D', '3', 0x04}) || !LooksLikeMP3([]byte{0xFF, 0xFB, 0x90}) {
		t.Fatal("valid MP3 magic rejected")
	}
	if LooksLikeMP3([]byte("RIFF\x00\x00\x00\x00WAVE")) {
		t.Fatal("WAV must not pass LooksLikeMP3")
	}
}

func TestOfflineTTSReadiness(t *testing.T) {
	cfg, _ := fakeSupertonic(t, "supertonic-m1-id")
	if r := NewOfflineTTS(&config.TTSSettings{Provider: "command"}).Ready(); r != "provider_not_configured" {
		t.Fatalf("wrong provider: got %q", r)
	}
	missing := *cfg
	missing.OfflineCommand = filepath.Join(t.TempDir(), "missing-bin")
	if r := NewOfflineTTS(&missing).Ready(); r != "engine_not_installed" {
		t.Fatalf("missing binary: got %q", r)
	}
	nowhere := *cfg
	nowhere.OfflineModelDir = filepath.Join(t.TempDir(), "does-not-exist")
	if r := NewOfflineTTS(&nowhere).Ready(); r != "model_not_provisioned" {
		t.Fatalf("missing model dir: got %q", r)
	}
	traversal := *cfg
	traversal.Aliases = []config.VoiceAlias{{ID: "bad", ProviderVoice: "../etc/passwd"}}
	if r := NewOfflineTTS(&traversal).Ready(); r != "voice_not_configured" {
		t.Fatalf("path traversal voice: got %q", r)
	}
}

func TestOfflineTTSTimeoutCancelReapAndSafeEnv(t *testing.T) {
	base, _ := fakeSupertonic(t, "supertonic-m1-id")
	tmp := t.TempDir()
	with := func(command string, timeout time.Duration) *OfflineTTS {
		cfg := *base
		cfg.OfflineCommand, cfg.Timeout = command, timeout
		return NewOfflineTTS(&cfg)
	}

	// 1. SafeEnv: verify parent FSA_API_KEYS never reaches child
	t.Setenv("FSA_API_KEYS", "prod:TOP_SECRET_DO_NOT_LEAK")
	envDump := filepath.Join(tmp, "env.txt")
	envProbe := filepath.Join(tmp, "env-probe")
	_ = os.WriteFile(envProbe, []byte(fmt.Sprintf("#!/bin/sh\nenv > %q\nexit 1\n", envDump)), 0o755)
	_, _ = with(envProbe, 5*time.Second).Synthesize(context.Background(), "halo", "supertonic-m1-id", "+0%", "+0%")
	gotEnv, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatalf("env dump missing: %v", err)
	}
	if strings.Contains(string(gotEnv), "TOP_SECRET_DO_NOT_LEAK") || strings.Contains(string(gotEnv), "FSA_API_KEYS") {
		t.Fatalf("child process leaked FSA_API_KEYS: %s", gotEnv)
	}

	// 2. Timeout: slow child returns ErrTTSTimeout
	slowBin := filepath.Join(tmp, "slow-tts")
	_ = os.WriteFile(slowBin, []byte("#!/bin/sh\nsleep 10\n"), 0o755)
	_, err = with(slowBin, 150*time.Millisecond).Synthesize(context.Background(), "halo", "supertonic-m1-id", "+0%", "+0%")
	if !errors.Is(err, ErrTTSTimeout) {
		t.Fatalf("expected ErrTTSTimeout, got %v", err)
	}

	// 3. Cancellation: child spawns grandchild, both must be killed and reaped on cancel
	pidFile := filepath.Join(tmp, "pids.txt")
	cancelBin := filepath.Join(tmp, "cancel-tts")
	script := fmt.Sprintf("#!/bin/sh\nsleep 30 &\nchild=$!\nprintf '%%s %%s\\n' \"$$\" \"$child\" > %q\nwait\n", pidFile)
	_ = os.WriteFile(cancelBin, []byte(script), 0o755)
	pCancel := with(cancelBin, 10*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := pCancel.Synthesize(ctx, "halo", "supertonic-m1-id", "+0%", "+0%")
		done <- err
	}()
	// Wait until pidFile is populated
	var pids []int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			fields := strings.Fields(string(b))
			if len(fields) == 2 {
				p1, e1 := strconv.Atoi(fields[0])
				p2, e2 := strconv.Atoi(fields[1])
				if e1 == nil && e2 == nil {
					pids = []int{p1, p2}
					break
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(pids) != 2 {
		cancel()
		t.Fatalf("child did not record PIDs in time")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Synthesize did not exit promptly after cancellation")
	}
	// Verify child and grandchild are gone (ESRCH)
	time.Sleep(100 * time.Millisecond)
	for _, pid := range pids {
		if !processGone(pid) {
			t.Fatalf("process %d still alive after process-group kill", pid)
		}
	}
}

func mustReadAll(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
