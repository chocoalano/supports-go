package speech

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
)

var supertonicFiles = []string{
	"duration_predictor.int8.onnx", "text_encoder.int8.onnx", "vector_estimator.int8.onnx",
	"vocoder.int8.onnx", "tts.json", "unicode_indexer.bin", "voice.bin",
}

// fakeSupertonic provisions placeholder model files and a helper that records the request
// it is sent. Only the process boundary is faked; the model itself is covered natively.
func fakeSupertonic(t *testing.T, voices ...string) (*config.TTSSettings, string) {
	t.Helper()
	needsPOSIXShell(t)
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "models", "supertonic-3")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var sums strings.Builder
	for _, name := range supertonicFiles {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		sum, err := fileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%s  supertonic-3/%s\n", sum, name)
	}
	if err := os.WriteFile(filepath.Join(tmp, "models", "SHA256SUMS"), []byte(sums.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	request := filepath.Join(tmp, "request.json")
	helper := filepath.Join(tmp, "helper")
	script := fmt.Sprintf("#!/bin/sh\ncat > %q\nexit 1\n", request)
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpeg := filepath.Join(tmp, "ffmpeg")
	if err := os.WriteFile(ffmpeg, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.TTSSettings{
		Provider: "offline", OfflineCommand: helper, FFmpegBinary: ffmpeg,
		OfflineModelDir: filepath.Join(tmp, "models"), Timeout: 5 * time.Second, MaxOutput: 1 << 20,
	}
	for i, v := range voices {
		cfg.Aliases = append(cfg.Aliases, config.VoiceAlias{ID: fmt.Sprintf("v%d", i), ProviderVoice: v})
	}
	return cfg, request
}

func TestOfflineSupertonicReadiness(t *testing.T) {
	// The baseline's voice names in an existing deployment's FSA_TTS_VOICE_ALIASES are accepted.
	cfg, _ := fakeSupertonic(t, "supertonic-m1-id", "supertonic-f3-en", "id-ID-ArdiNeural", "id-ID-GadisNeural")
	if r := NewOfflineTTS(cfg).Ready(); r != "" {
		t.Fatalf("ready: %q", r)
	}
	for _, bad := range []string{"supertonic-x1-id", "supertonic-m6-id", "supertonic-m1-indonesia", "en-US-GuyNeural"} {
		cfg, _ := fakeSupertonic(t, bad)
		if r := NewOfflineTTS(cfg).Ready(); r == "" {
			t.Fatalf("%s must not be ready", bad)
		}
	}

	cfg, _ = fakeSupertonic(t, "supertonic-m1-id")
	if err := os.Remove(filepath.Join(cfg.OfflineModelDir, "supertonic-3", "voice.bin")); err != nil {
		t.Fatal(err)
	}
	if r := NewOfflineTTS(cfg).Ready(); r != "model_not_provisioned" {
		t.Fatalf("missing file: %q", r)
	}

	cfg, _ = fakeSupertonic(t, "supertonic-m1-id")
	if err := os.WriteFile(filepath.Join(cfg.OfflineModelDir, "supertonic-3", "vocoder.int8.onnx"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := NewOfflineTTS(cfg).Ready(); r != "model_not_verified" {
		t.Fatalf("tampered file: %q", r)
	}
}

func TestOfflineSupertonicHelperRequest(t *testing.T) {
	for _, tc := range []struct{ voice, text, wantVoice, wantText string }{
		{"id-ID-ArdiNeural", "Cuti 2 hari", "supertonic-m1-id", "Cuti dua hari"},
		{"id-ID-GadisNeural", "Cuti 2 hari", "supertonic-f3-id", "Cuti dua hari"},
		{"supertonic-f3-en", "Leave: 2 days", "supertonic-f3-en", "Leave: 2 days"},
	} {
		cfg, request := fakeSupertonic(t, tc.voice)
		_, _ = NewOfflineTTS(cfg).Synthesize(context.Background(), tc.text, tc.voice, "+0%", "+0%")
		raw, err := os.ReadFile(request)
		if err != nil {
			t.Fatalf("%s: helper was not called: %v", tc.voice, err)
		}
		var got struct{ Text, Voice string }
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Voice != tc.wantVoice || got.Text != tc.wantText {
			t.Errorf("%s: helper got voice=%q text=%q, want %q %q", tc.voice, got.Voice, got.Text, tc.wantVoice, tc.wantText)
		}
	}
}

func TestOfflineSupertonicNativeSynthesis(t *testing.T) {
	helper, modelDir := resolveOfflineTestPaths(t)
	if helper == "" || modelDir == "" {
		t.Skip("offline TTS native helper or models/tts not provisioned")
	}
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " required")
		}
	}
	if _, err := os.Stat(filepath.Join(modelDir, "supertonic-3")); err != nil {
		t.Skip("models/tts/supertonic-3 not provisioned")
	}
	cfg := &config.TTSSettings{
		Provider: "offline", OfflineCommand: helper, OfflineModelDir: modelDir, FFmpegBinary: "ffmpeg",
		Aliases: []config.VoiceAlias{{ID: "default", ProviderVoice: "supertonic-m1-id"}},
		Timeout: 60 * time.Second, MaxOutput: 10 << 20,
	}
	p := NewOfflineTTS(cfg)
	if r := p.Ready(); r != "" {
		t.Fatalf("not ready: %s", r)
	}
	say := func(voice, text, rate string) audioMetrics {
		r, err := p.Synthesize(context.Background(), text, voice, rate, "+0%")
		if err != nil {
			t.Fatalf("%s: %v", voice, err)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		m := probeAndMeasureMP3(t, b)
		// The format the baseline returns.
		if m.Codec != "mp3" || m.Channels != 1 || m.SampleRate != 24000 {
			t.Fatalf("%s: format %+v", voice, m)
		}
		if m.Duration < 1 || m.RMSdBFS <= -40 {
			t.Fatalf("%s: implausible or silent audio %+v", voice, m)
		}
		return m
	}
	const text = "Pengajuan cuti Anda telah disetujui oleh atasan."
	male := say("id-ID-ArdiNeural", text, "+0%")
	female := say("id-ID-GadisNeural", text, "+0%")
	if male.SHA256 == female.SHA256 {
		t.Fatal("male and female audio are identical")
	}
	say("supertonic-f3-en", "Your leave request has been approved.", "+0%")
	slow, fast := say("supertonic-m1-id", text, "-30%"), say("supertonic-m1-id", text, "+50%")
	if slow.Duration <= fast.Duration*1.5 {
		t.Fatalf("rate has no effect: slow=%.2fs fast=%.2fs", slow.Duration, fast.Duration)
	}

	volume := func(v string) float64 {
		r, err := p.Synthesize(context.Background(), text, "supertonic-m1-id", "+0%", v)
		if err != nil {
			t.Fatalf("volume %s: %v", v, err)
		}
		return probeAndMeasureMP3(t, mustReadAll(t, r)).RMSdBFS
	}
	if quiet, loud := volume("-60%"), volume("+50%"); loud <= quiet+5 {
		t.Fatalf("volume has no effect: quiet=%.2f dBFS loud=%.2f dBFS", quiet, loud)
	}

	// Requests at once each run in their own process.
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := p.Synthesize(context.Background(), fmt.Sprintf("Permintaan nomor %d selesai.", i+1), "supertonic-m1-id", "+0%", "+0%")
			if err != nil {
				t.Errorf("request %d: %v", i, err)
				return
			}
			if b, err := io.ReadAll(r); err != nil || !LooksLikeMP3(b) {
				t.Errorf("request %d: no MP3 (%d bytes, %v)", i, len(b), err)
			}
		}()
	}
	wg.Wait()
}

// Piper voices are not used: the licence terms of their data are unclear. Provisioning one by
// hand must not bring it back.
func TestOfflineRefusesPiperVoices(t *testing.T) {
	cfg, _ := fakeSupertonic(t, "id_ID-news_tts-medium")
	dir := filepath.Join(cfg.OfflineModelDir, "id_ID-news_tts-medium")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"id_ID-news_tts-medium.onnx", "tokens.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if r := NewOfflineTTS(cfg).Ready(); r != "voice_not_configured" {
		t.Fatalf("ready = %q", r)
	}
}
