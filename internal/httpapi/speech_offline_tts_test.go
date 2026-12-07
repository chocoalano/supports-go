package httpapi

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
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/ocr"
	"github.com/esas/supports-go/internal/speech"
)

func resolveOfflineTTSAssets(t *testing.T) (string, string) {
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

func newOfflineTTSTestHandler(t *testing.T, overrides map[string]string) (http.Handler, *config.Settings) {
	t.Helper()
	values := map[string]string{
		"FSA_API_KEYS":              "test:secret",
		"FSA_RATE_LIMIT_PER_MINUTE": "0",
		"FSA_TTS_ENABLED":           "true",
		"FSA_TTS_PROVIDER":          "offline",
		"FSA_TTS_OFFLINE_THREADS":   "2",
		"FSA_TTS_MAX_CONCURRENT":    "4",
		"FSA_TTS_TIMEOUT_SECONDS":   "30",
	}
	for k, v := range overrides {
		values[k] = v
	}
	cfg, err := config.LoadFrom(func(k string) (string, bool) {
		v, ok := values[k]
		return v, ok
	}, "speech")
	if err != nil {
		t.Fatal(err)
	}
	tts := speech.NewOfflineTTS(&cfg.TTS)
	h := New(Deps{
		Settings: cfg,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Face:     face.Unavailable{},
		OCR:      ocr.Unavailable{},
		TTS:      tts,
	})
	return h, cfg
}

type httpAudioInfo struct {
	Codec      string
	SampleRate int
	Channels   int
	Duration   float64
	RMSdBFS    float64
	SHA256     string
	Bytes      int
}

func verifyMP3(t *testing.T, mp3 []byte) httpAudioInfo {
	t.Helper()
	if !speech.LooksLikeMP3(mp3) {
		t.Fatalf("not valid MP3 header (len=%d)", len(mp3))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tmpFile := filepath.Join(t.TempDir(), "sample.mp3")
	if err := os.WriteFile(tmpFile, mp3, 0o600); err != nil {
		t.Fatalf("write temp mp3: %v", err)
	}

	probe := exec.CommandContext(ctx, "ffprobe", "-v", "error",
		"-show_entries", "stream=codec_name,sample_rate,channels,duration:format=duration", "-of", "json", tmpFile)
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
		t.Fatalf("ffprobe parse failed: %v %s", err, out)
	}
	st := parsed.Streams[0]
	sr, _ := strconv.Atoi(st.SampleRate)
	durStr := st.Duration
	if durStr == "" {
		durStr = parsed.Format.Duration
	}
	dur, _ := strconv.ParseFloat(durStr, 64)

	dec := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error",
		"-f", "mp3", "-i", "pipe:0", "-ac", "1", "-f", "s16le", "pipe:1")
	dec.Stdin = bytes.NewReader(mp3)
	pcm, err := dec.Output()
	if err != nil || len(pcm) < 4 {
		t.Fatalf("ffmpeg decode failed: %v", err)
	}
	n := len(pcm) / 2
	var sumSq float64
	for i := 0; i < n; i++ {
		s := float64(int16(binary.LittleEndian.Uint16(pcm[2*i:]))) / 32768.0
		sumSq += s * s
	}
	rms := math.Sqrt(sumSq / float64(n))
	rmsDB := -120.0
	if rms > 0 {
		rmsDB = 20.0 * math.Log10(rms)
	}
	sum := sha256.Sum256(mp3)
	return httpAudioInfo{
		Codec:      st.CodecName,
		SampleRate: sr,
		Channels:   st.Channels,
		Duration:   dur,
		RMSdBFS:    rmsDB,
		SHA256:     hex.EncodeToString(sum[:]),
		Bytes:      len(mp3),
	}
}

func postSynthesize(h http.Handler, key string, body any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/speech/synthesize", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSpeechOfflineTTSHTTPValidationAndErrors(t *testing.T) {
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "fake-tts")
	_ = os.WriteFile(fakeBin, []byte("#!/bin/sh\nsleep 10\n"), 0o755)
	fakeFFmpeg := filepath.Join(tmp, "fake-ffmpeg")
	_ = os.WriteFile(fakeFFmpeg, []byte("#!/bin/sh\nexit 0\n"), 0o755)

	// Missing model dir -> /ready 503 with model_not_provisioned, /synthesize 503 speech_engine_unavailable
	hMissing, _ := newOfflineTTSTestHandler(t, map[string]string{
		"FSA_TTS_OFFLINE_COMMAND":   fakeBin,
		"FSA_FFMPEG_BINARY":         fakeFFmpeg,
		"FSA_TTS_OFFLINE_MODEL_DIR": filepath.Join(tmp, "absent-models"),
		"FSA_TTS_MAX_TEXT_CHARS":    "64",
	})
	rec := do(hMissing, http.MethodGet, "/api/v1/speech/ready", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing model dir /ready: want 503, got %d %s", rec.Code, rec.Body)
	}
	var rd speechReadiness
	if err := json.Unmarshal(rec.Body.Bytes(), &rd); err != nil {
		t.Fatal(err)
	}
	if rd.Status != "not_ready" || !rd.TTS.Enabled || rd.TTS.Ready || rd.TTS.Reason == nil || *rd.TTS.Reason != "model_not_provisioned" {
		t.Fatalf("unexpected readiness body: %s", rec.Body)
	}

	// Capabilities & voices
	capRec := do(hMissing, http.MethodGet, "/api/v1/speech/capabilities", "secret")
	if capRec.Code != http.StatusOK {
		t.Fatalf("/capabilities: %d %s", capRec.Code, capRec.Body)
	}
	var caps speechCapabilities
	if err := json.Unmarshal(capRec.Body.Bytes(), &caps); err != nil {
		t.Fatal(err)
	}
	if caps.TTS.Provider != "offline" || caps.TTS.MediaType != "audio/mpeg" ||
		caps.TTS.Rate.Min != -50 || caps.TTS.Rate.Max != 100 ||
		caps.TTS.Volume.Min != -100 || caps.TTS.Volume.Max != 100 {
		t.Fatalf("unexpected offline capabilities: %+v", caps.TTS)
	}

	vRec := do(hMissing, http.MethodGet, "/api/v1/speech/voices", "secret")
	if vRec.Code != http.StatusOK {
		t.Fatalf("/voices: %d %s", vRec.Code, vRec.Body)
	}
	if strings.Contains(vRec.Body.String(), "provider_voice") || strings.Contains(vRec.Body.String(), "supertonic") {
		t.Fatalf("/voices leaked provider_voice: %s", vRec.Body)
	}

	// Error matrix
	if r := postSynthesize(hMissing, "", map[string]any{"text": "hello"}); r.Code != http.StatusUnauthorized {
		t.Fatalf("missing key: want 401, got %d", r.Code)
	}
	if r := postSynthesize(hMissing, "secret", map[string]any{"text": "   "}); r.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty text: want 422, got %d %s", r.Code, r.Body)
	}
	if r := postSynthesize(hMissing, "secret", map[string]any{"text": strings.Repeat("a", 65)}); r.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized text: want 413, got %d %s", r.Code, r.Body)
	}
	if r := postSynthesize(hMissing, "secret", map[string]any{"text": "hello", "voice": "unknown_voice"}); r.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown voice: want 422, got %d %s", r.Code, r.Body)
	}
	if r := postSynthesize(hMissing, "secret", map[string]any{"text": "hello", "voice": "supertonic-m1-id"}); r.Code != http.StatusUnprocessableEntity {
		t.Fatalf("raw provider voice must be rejected: want 422, got %d %s", r.Code, r.Body)
	}
	if r := postSynthesize(hMissing, "secret", map[string]any{"text": "hello", "rate": "-80%"}); r.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unsupported rate -80%% for offline: want 422, got %d %s", r.Code, r.Body)
	}
	if r := postSynthesize(hMissing, "secret", map[string]any{"text": "hello", "volume": "+150%"}); r.Code != http.StatusUnprocessableEntity {
		t.Fatalf("out-of-range volume +150%%: want 422, got %d %s", r.Code, r.Body)
	}
	if r := postSynthesize(hMissing, "secret", map[string]any{"text": "hello"}); r.Code != http.StatusServiceUnavailable || code(t, r) != "speech_engine_unavailable" {
		t.Fatalf("missing model dir /synthesize: want 503 speech_engine_unavailable, got %d %s", r.Code, r.Body)
	}

	// Timeout (504) & Cancellation (499 + process group reaped)
	modelDir := filepath.Join(tmp, "models")
	_ = os.MkdirAll(filepath.Join(modelDir, "supertonic-3"), 0o755)
	for _, name := range []string{"duration_predictor.int8.onnx", "text_encoder.int8.onnx",
		"vector_estimator.int8.onnx", "vocoder.int8.onnx", "tts.json", "unicode_indexer.bin", "voice.bin"} {
		_ = os.WriteFile(filepath.Join(modelDir, "supertonic-3", name), []byte("x"), 0o644)
	}

	hTimeout, _ := newOfflineTTSTestHandler(t, map[string]string{
		"FSA_TTS_OFFLINE_COMMAND":   fakeBin,
		"FSA_FFMPEG_BINARY":         fakeFFmpeg,
		"FSA_TTS_OFFLINE_MODEL_DIR": modelDir,
		"FSA_TTS_TIMEOUT_SECONDS":   "0.15",
	})
	if r := postSynthesize(hTimeout, "secret", map[string]any{"text": "hello"}); r.Code != http.StatusGatewayTimeout || code(t, r) != "speech_provider_timeout" {
		t.Fatalf("timeout: want 504 speech_provider_timeout, got %d %s", r.Code, r.Body)
	}

	pidFile := filepath.Join(tmp, "http-pids.txt")
	cancelBin := filepath.Join(tmp, "cancel-tts")
	_ = os.WriteFile(cancelBin, []byte(fmt.Sprintf("#!/bin/sh\nsleep 30 &\nchild=$!\nprintf '%%s %%s\\n' \"$$\" \"$child\" > %q\nwait\n", pidFile)), 0o755)
	hCancel, _ := newOfflineTTSTestHandler(t, map[string]string{
		"FSA_TTS_OFFLINE_COMMAND":   cancelBin,
		"FSA_FFMPEG_BINARY":         fakeFFmpeg,
		"FSA_TTS_OFFLINE_MODEL_DIR": modelDir,
		"FSA_TTS_TIMEOUT_SECONDS":   "10",
	})
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/speech/synthesize", strings.NewReader(`{"text":"halo"}`)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", "secret")
	recCancel := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		hCancel.ServeHTTP(recCancel, req)
		close(done)
	}()
	var pids []int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			f := strings.Fields(string(b))
			if len(f) == 2 {
				p1, _ := strconv.Atoi(f[0])
				p2, _ := strconv.Atoi(f[1])
				if p1 > 0 && p2 > 0 {
					pids = []int{p1, p2}
					break
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(pids) != 2 {
		cancel()
		t.Fatal("cancel child did not record PIDs")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP handler did not exit promptly after cancellation")
	}
	if recCancel.Code != 499 {
		t.Fatalf("cancelled request: want 499, got %d %s", recCancel.Code, recCancel.Body)
	}
	time.Sleep(100 * time.Millisecond)
	for _, pid := range pids {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("child pid %d survived HTTP cancellation (err=%v)", pid, err)
		}
	}
}

func TestSpeechOfflineTTSNativeHTTPEndToEnd(t *testing.T) {
	helper, modelDir := resolveOfflineTTSAssets(t)
	if helper == "" || modelDir == "" {
		t.Skip("offline TTS native helper or models/tts not provisioned")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe required")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg required")
	}

	h, _ := newOfflineTTSTestHandler(t, map[string]string{
		"FSA_TTS_OFFLINE_COMMAND":   helper,
		"FSA_TTS_OFFLINE_MODEL_DIR": modelDir,
		"FSA_TTS_MAX_CONCURRENT":    "4",
	})

	// 1. /api/v1/speech/ready -> 200 ready
	rReady := do(h, http.MethodGet, "/api/v1/speech/ready", "")
	if rReady.Code != http.StatusOK {
		t.Fatalf("/ready failed: %d %s", rReady.Code, rReady.Body)
	}
	var rd speechReadiness
	if err := json.Unmarshal(rReady.Body.Bytes(), &rd); err != nil {
		t.Fatal(err)
	}
	if rd.Status != "ready" || !rd.TTS.Enabled || !rd.TTS.Ready || rd.TTS.Reason != nil {
		t.Fatalf("unexpected ready state: %s", rReady.Body)
	}

	// 2. Synthesize Indonesian (default alias)
	rID := postSynthesize(h, "secret", map[string]any{
		"text": "Selamat datang di layanan verifikasi suara luring tanpa Python.",
	})
	if rID.Code != http.StatusOK {
		t.Fatalf("Indonesian /synthesize failed: %d %s", rID.Code, rID.Body)
	}
	if ct := rID.Header().Get("Content-Type"); ct != "audio/mpeg" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if hv := rID.Header().Get("X-Speech-Voice"); hv != "default" {
		t.Fatalf("unexpected X-Speech-Voice: %q", hv)
	}
	idInfo := verifyMP3(t, rID.Body.Bytes())
	if idInfo.Codec != "mp3" || idInfo.SampleRate != 24000 || idInfo.Channels != 1 || idInfo.Duration <= 0.5 || idInfo.RMSdBFS <= -40.0 {
		t.Fatalf("ID audio verification failed: %+v", idInfo)
	}

	// 3. Synthesize English Female & Male
	rENF := postSynthesize(h, "secret", map[string]any{
		"text":  "Welcome to the offline speech synthesis service running natively.",
		"voice": "en_female",
		"rate":  "+10%",
	})
	if rENF.Code != http.StatusOK || rENF.Header().Get("X-Speech-Voice") != "en_female" {
		t.Fatalf("EN female /synthesize failed: %d %s", rENF.Code, rENF.Body)
	}
	enFInfo := verifyMP3(t, rENF.Body.Bytes())
	if enFInfo.Codec != "mp3" || enFInfo.SampleRate != 24000 || enFInfo.Channels != 1 || enFInfo.Duration <= 0.5 || enFInfo.RMSdBFS <= -40.0 {
		t.Fatalf("EN female audio verification failed: %+v", enFInfo)
	}

	rENM := postSynthesize(h, "secret", map[string]any{
		"text":   "Welcome to the offline speech synthesis service running natively.",
		"voice":  "en_male",
		"volume": "-15%",
	})
	if rENM.Code != http.StatusOK || rENM.Header().Get("X-Speech-Voice") != "en_male" {
		t.Fatalf("EN male /synthesize failed: %d %s", rENM.Code, rENM.Body)
	}
	enMInfo := verifyMP3(t, rENM.Body.Bytes())
	if enMInfo.Codec != "mp3" || enMInfo.SampleRate != 24000 || enMInfo.Channels != 1 || enMInfo.Duration <= 0.5 || enMInfo.RMSdBFS <= -40.0 {
		t.Fatalf("EN male audio verification failed: %+v", enMInfo)
	}
	if idInfo.SHA256 == enFInfo.SHA256 || enFInfo.SHA256 == enMInfo.SHA256 {
		t.Fatalf("voices must yield distinct MP3 audio")
	}

	// 4. 10 concurrent HTTP requests through admission gate (max_concurrent=4)
	const nConcurrent = 10
	var wg sync.WaitGroup
	errs := make(chan error, nConcurrent)
	for i := 0; i < nConcurrent; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := map[string]any{
				"text":  fmt.Sprintf("Pengujian serentak nomor %d berhasil.", idx+1),
				"voice": "id_female",
			}
			if idx%2 == 1 {
				payload = map[string]any{
					"text":  fmt.Sprintf("Concurrent HTTP request number %d succeeded.", idx+1),
					"voice": "en_male",
				}
			}
			rec := postSynthesize(h, "secret", payload)
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("req %d: status=%d body=%s", idx, rec.Code, rec.Body.String())
				return
			}
			if !speech.LooksLikeMP3(rec.Body.Bytes()) || rec.Body.Len() < 1000 {
				errs <- fmt.Errorf("req %d: unusable mp3 len=%d", idx, rec.Body.Len())
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
