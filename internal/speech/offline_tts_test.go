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
	"sync"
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

func TestEdgeTTSIntact(t *testing.T) {
	p := NewEdgeTTS(&config.TTSSettings{Provider: "edge", Timeout: 5 * time.Second, MaxOutput: 1 << 20})
	if r := p.Ready(); r != "" {
		t.Fatalf("edge ready: %q", r)
	}
	if r := NewEdgeTTS(&config.TTSSettings{Provider: "offline"}).Ready(); r != "provider_not_configured" {
		t.Fatalf("wrong provider ready: %q", r)
	}
}

func TestProsodyAndMP3Helpers(t *testing.T) {
	if rMin, rMax := TTSRateRange("offline"); rMin != -50 || rMax != 100 {
		t.Fatalf("offline rate range: %d..%d", rMin, rMax)
	}
	if rMin, rMax := TTSRateRange("edge"); rMin != -100 || rMax != 100 {
		t.Fatalf("edge rate range: %d..%d", rMin, rMax)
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

func TestOfflineTTSReadinessAndChecksumGate(t *testing.T) {
	needsPOSIXShell(t)
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "fake-tts")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeFFmpeg := filepath.Join(tmp, "fake-ffmpeg")
	if err := os.WriteFile(fakeFFmpeg, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Wrong provider
	p := NewOfflineTTS(&config.TTSSettings{Provider: "edge"})
	if r := p.Ready(); r != "provider_not_configured" {
		t.Fatalf("wrong provider: got %q", r)
	}

	// Missing binary
	p = NewOfflineTTS(&config.TTSSettings{
		Provider:       "offline",
		OfflineCommand: filepath.Join(tmp, "missing-bin"),
		FFmpegBinary:   fakeFFmpeg,
	})
	if r := p.Ready(); r != "engine_not_installed" {
		t.Fatalf("missing binary: got %q", r)
	}

	// Missing model dir
	p = NewOfflineTTS(&config.TTSSettings{
		Provider:        "offline",
		OfflineCommand:  fakeBin,
		FFmpegBinary:    fakeFFmpeg,
		OfflineModelDir: filepath.Join(tmp, "does-not-exist"),
		Aliases:         []config.VoiceAlias{{ID: "default", ProviderVoice: "id_ID-news_tts-medium"}},
	})
	if r := p.Ready(); r != "model_not_provisioned" {
		t.Fatalf("missing model dir: got %q", r)
	}

	// Path traversal voice rejected
	modelDir := filepath.Join(tmp, "models")
	if err := os.MkdirAll(filepath.Join(modelDir, "id_ID-test"), 0o755); err != nil {
		t.Fatal(err)
	}
	p = NewOfflineTTS(&config.TTSSettings{
		Provider:        "offline",
		OfflineCommand:  fakeBin,
		FFmpegBinary:    fakeFFmpeg,
		OfflineModelDir: modelDir,
		Aliases:         []config.VoiceAlias{{ID: "bad", ProviderVoice: "../etc/passwd"}},
	})
	if r := p.Ready(); r != "voice_not_configured" {
		t.Fatalf("path traversal voice: got %q", r)
	}

	// Provision valid files + matching SHA256SUMS -> ready
	onnxPath := filepath.Join(modelDir, "id_ID-test", "id_ID-test.onnx")
	tokPath := filepath.Join(modelDir, "id_ID-test", "tokens.txt")
	if err := os.WriteFile(onnxPath, []byte("onnx-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokPath, []byte("a 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	onnxSum, _ := fileSHA256(onnxPath)
	tokSum, _ := fileSHA256(tokPath)
	sums := fmt.Sprintf("%s  id_ID-test/id_ID-test.onnx\n%s  id_ID-test/tokens.txt\n", onnxSum, tokSum)
	if err := os.WriteFile(filepath.Join(modelDir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		t.Fatal(err)
	}

	p = NewOfflineTTS(&config.TTSSettings{
		Provider:        "offline",
		OfflineCommand:  fakeBin,
		FFmpegBinary:    fakeFFmpeg,
		OfflineModelDir: modelDir,
		Aliases:         []config.VoiceAlias{{ID: "default", ProviderVoice: "id_ID-test"}},
	})
	if r := p.Ready(); r != "" {
		t.Fatalf("expected ready, got %q", r)
	}

	// Tamper with model file -> model_not_verified
	if err := os.WriteFile(onnxPath, []byte("tampered-onnx-bytes!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := p.Ready(); r != "model_not_verified" {
		t.Fatalf("tampered model must fail checksum gate, got %q", r)
	}
}

func TestOfflineTTSTimeoutCancelReapAndSafeEnv(t *testing.T) {
	needsPOSIXShell(t)
	tmp := t.TempDir()
	modelDir := filepath.Join(tmp, "models")
	if err := os.MkdirAll(filepath.Join(modelDir, "id_ID-test"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(modelDir, "id_ID-test", "id_ID-test.onnx"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(modelDir, "id_ID-test", "tokens.txt"), []byte("a 1\n"), 0o644)

	fakeFFmpeg := filepath.Join(tmp, "fake-ffmpeg")
	_ = os.WriteFile(fakeFFmpeg, []byte("#!/bin/sh\nexit 0\n"), 0o755)

	// 1. SafeEnv: verify parent FSA_API_KEYS never reaches child
	t.Setenv("FSA_API_KEYS", "prod:TOP_SECRET_DO_NOT_LEAK")
	envDump := filepath.Join(tmp, "env.txt")
	envProbe := filepath.Join(tmp, "env-probe")
	_ = os.WriteFile(envProbe, []byte(fmt.Sprintf("#!/bin/sh\nenv > %q\nexit 1\n", envDump)), 0o755)
	pEnv := NewOfflineTTS(&config.TTSSettings{
		Provider:        "offline",
		OfflineCommand:  envProbe,
		FFmpegBinary:    fakeFFmpeg,
		OfflineModelDir: modelDir,
		Aliases:         []config.VoiceAlias{{ID: "default", ProviderVoice: "id_ID-test"}},
		Timeout:         5 * time.Second,
		MaxOutput:       1 << 20,
	})
	_, _ = pEnv.Synthesize(context.Background(), "halo", "id_ID-test", "+0%", "+0%")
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
	pTimeout := NewOfflineTTS(&config.TTSSettings{
		Provider:        "offline",
		OfflineCommand:  slowBin,
		FFmpegBinary:    fakeFFmpeg,
		OfflineModelDir: modelDir,
		Aliases:         []config.VoiceAlias{{ID: "default", ProviderVoice: "id_ID-test"}},
		Timeout:         150 * time.Millisecond,
		MaxOutput:       1 << 20,
	})
	_, err = pTimeout.Synthesize(context.Background(), "halo", "id_ID-test", "+0%", "+0%")
	if !errors.Is(err, ErrTTSTimeout) {
		t.Fatalf("expected ErrTTSTimeout, got %v", err)
	}

	// 3. Cancellation: child spawns grandchild, both must be killed and reaped on cancel
	pidFile := filepath.Join(tmp, "pids.txt")
	cancelBin := filepath.Join(tmp, "cancel-tts")
	script := fmt.Sprintf("#!/bin/sh\nsleep 30 &\nchild=$!\nprintf '%%s %%s\\n' \"$$\" \"$child\" > %q\nwait\n", pidFile)
	_ = os.WriteFile(cancelBin, []byte(script), 0o755)
	pCancel := NewOfflineTTS(&config.TTSSettings{
		Provider:        "offline",
		OfflineCommand:  cancelBin,
		FFmpegBinary:    fakeFFmpeg,
		OfflineModelDir: modelDir,
		Aliases:         []config.VoiceAlias{{ID: "default", ProviderVoice: "id_ID-test"}},
		Timeout:         10 * time.Second,
		MaxOutput:       1 << 20,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := pCancel.Synthesize(ctx, "halo", "id_ID-test", "+0%", "+0%")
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

func TestOfflineTTSNativeSynthesisIDAndEN(t *testing.T) {
	helper, modelDir := resolveOfflineTestPaths(t)
	if helper == "" || modelDir == "" {
		t.Skip("offline TTS native helper or models/tts not provisioned")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe required for audio verification")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg required for audio verification")
	}

	cfg := &config.TTSSettings{
		Enabled:         true,
		Provider:        "offline",
		OfflineCommand:  helper,
		OfflineModelDir: modelDir,
		OfflineThreads:  2,
		FFmpegBinary:    "ffmpeg",
		DefaultVoice:    "default",
		Aliases: []config.VoiceAlias{
			{ID: "default", ProviderVoice: "id_ID-news_tts-medium", Label: "ID Default", Language: "id-ID", Gender: "female"},
			{ID: "en_female", ProviderVoice: "en_US-ljspeech-medium", Label: "EN Female", Language: "en-US", Gender: "female"},
			{ID: "en_male", ProviderVoice: "en_US-joe-medium", Label: "EN Male", Language: "en-US", Gender: "male"},
		},
		Timeout:   30 * time.Second,
		MaxOutput: 10 << 20,
	}
	// These Piper voices are not shipped (their licence terms are unresolved), so a host built from
	// the package's model list does not have them; the Supertonic voices have their own tests.
	if _, err := os.Stat(filepath.Join(modelDir, "id_ID-news_tts-medium")); errors.Is(err, os.ErrNotExist) {
		t.Skip("the Piper voices are not provisioned in " + modelDir)
	}
	p := NewOfflineTTS(cfg)
	if r := p.Ready(); r != "" {
		t.Fatalf("OfflineTTS not ready: %s", r)
	}

	ctx := context.Background()

	// 1. Indonesian short vs long (verify duration > 0.5s, proportional to text, non-silent RMS > -40 dBFS)
	idShortReader, err := p.Synthesize(ctx, "Selamat pagi.", "id_ID-news_tts-medium", "+0%", "+0%")
	if err != nil {
		t.Fatalf("Indonesian short synth failed: %v", err)
	}
	idShortBytes, _ := io.ReadAll(idShortReader)
	idShort := probeAndMeasureMP3(t, idShortBytes)

	idLongReader, err := p.Synthesize(ctx, "Selamat pagi, layanan sintesis suara luring sudah aktif dan berjalan tanpa Python di server ini.", "id_ID-news_tts-medium", "+0%", "+0%")
	if err != nil {
		t.Fatalf("Indonesian long synth failed: %v", err)
	}
	idLongBytes, _ := io.ReadAll(idLongReader)
	idLong := probeAndMeasureMP3(t, idLongBytes)

	if idShort.Codec != "mp3" || idShort.Channels != 1 || idShort.SampleRate != 22050 {
		t.Fatalf("unexpected ID short audio params: %+v", idShort)
	}
	if idShort.Duration <= 0.5 || idLong.Duration <= idShort.Duration+1.0 {
		t.Fatalf("ID duration not plausible/proportional: short=%.2fs long=%.2fs", idShort.Duration, idLong.Duration)
	}
	if idShort.RMSdBFS <= -40.0 || idLong.RMSdBFS <= -40.0 {
		t.Fatalf("ID audio appears silent: short=%.2f dBFS, long=%.2f dBFS", idShort.RMSdBFS, idLong.RMSdBFS)
	}

	// 2. English Female & Male
	enFReader, err := p.Synthesize(ctx, "Good morning, the offline speech synthesis engine is ready without Python.", "en_US-ljspeech-medium", "+0%", "+0%")
	if err != nil {
		t.Fatalf("EN female synth failed: %v", err)
	}
	enFBytes, _ := io.ReadAll(enFReader)
	enF := probeAndMeasureMP3(t, enFBytes)

	enMReader, err := p.Synthesize(ctx, "Good morning, the offline speech synthesis engine is ready without Python.", "en_US-joe-medium", "+0%", "+0%")
	if err != nil {
		t.Fatalf("EN male synth failed: %v", err)
	}
	enMBytes, _ := io.ReadAll(enMReader)
	enM := probeAndMeasureMP3(t, enMBytes)

	for name, m := range map[string]audioMetrics{"en_female": enF, "en_male": enM} {
		if m.Codec != "mp3" || m.Channels != 1 || m.SampleRate != 22050 {
			t.Fatalf("%s unexpected audio params: %+v", name, m)
		}
		if m.Duration <= 1.0 || m.RMSdBFS <= -40.0 {
			t.Fatalf("%s implausible/silent audio: %+v", name, m)
		}
	}
	if idLong.SHA256 == enF.SHA256 || enF.SHA256 == enM.SHA256 {
		t.Fatalf("voices must produce distinct audio: id=%s enF=%s enM=%s", idLong.SHA256, enF.SHA256, enM.SHA256)
	}

	// 3. Rate & Volume controls have measurable physical effect
	slowR, err := p.Synthesize(ctx, "Testing speaking rate control in offline synthesis.", "en_US-joe-medium", "-30%", "+0%")
	if err != nil {
		t.Fatalf("slow rate failed: %v", err)
	}
	slowM := probeAndMeasureMP3(t, mustReadAll(t, slowR))

	fastR, err := p.Synthesize(ctx, "Testing speaking rate control in offline synthesis.", "en_US-joe-medium", "+50%", "+0%")
	if err != nil {
		t.Fatalf("fast rate failed: %v", err)
	}
	fastM := probeAndMeasureMP3(t, mustReadAll(t, fastR))
	if !(fastM.Duration < slowM.Duration*0.75) {
		t.Fatalf("rate control did not measurably speed up speech: slow=%.2fs fast=%.2fs", slowM.Duration, fastM.Duration)
	}

	quietR, err := p.Synthesize(ctx, "Testing volume control.", "en_US-joe-medium", "+0%", "-60%")
	if err != nil {
		t.Fatalf("quiet volume failed: %v", err)
	}
	quietM := probeAndMeasureMP3(t, mustReadAll(t, quietR))

	loudR, err := p.Synthesize(ctx, "Testing volume control.", "en_US-joe-medium", "+0%", "+50%")
	if err != nil {
		t.Fatalf("loud volume failed: %v", err)
	}
	loudM := probeAndMeasureMP3(t, mustReadAll(t, loudR))
	if !(loudM.RMSdBFS > quietM.RMSdBFS+5.0) {
		t.Fatalf("volume control did not measurably change RMS: quiet=%.2f dBFS loud=%.2f dBFS", quietM.RMSdBFS, loudM.RMSdBFS)
	}

	// 4. 10 concurrent synthesis requests (mixed Indonesian + English)
	const workers = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			voice := "id_ID-news_tts-medium"
			txt := fmt.Sprintf("Permintaan serentak nomor %d selesai diproses.", idx+1)
			if idx%2 == 1 {
				voice = "en_US-joe-medium"
				txt = fmt.Sprintf("Concurrent request number %d completed.", idx+1)
			}
			r, err := p.Synthesize(ctx, txt, voice, "+0%", "+0%")
			if err != nil {
				errs <- fmt.Errorf("worker %d: %w", idx, err)
				return
			}
			b, err := io.ReadAll(r)
			if err != nil || len(b) < 1000 || !LooksLikeMP3(b) {
				errs <- fmt.Errorf("worker %d: invalid MP3 (len=%d err=%v)", idx, len(b), err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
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
