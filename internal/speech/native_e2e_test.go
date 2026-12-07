package speech

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
)

// TestNativeSTTEndToEnd is opt-in and requires the reviewed native helper,
// model/VAD assets, and an authorized audio fixture. It proves the Go API
// adapter can decode real audio and obtain a transcript without Python.
func TestNativeSTTEndToEnd(t *testing.T) {
	helper := os.Getenv("FSA_STT_HELPER_E2E")
	model := os.Getenv("FSA_STT_MODEL_E2E")
	audio := os.Getenv("FSA_STT_AUDIO_E2E")
	if helper == "" || model == "" || audio == "" {
		t.Skip("set FSA_STT_HELPER_E2E, FSA_STT_MODEL_E2E and FSA_STT_AUDIO_E2E for native E2E verification")
	}
	values := map[string]string{
		"FSA_STT_ENABLED":            "true",
		"FSA_STT_HELPER_BINARY":      helper,
		"FSA_STT_MODEL":              model,
		"FSA_STT_VAD_MODEL":          os.Getenv("FSA_STT_VAD_MODEL_E2E"),
		"FSA_FFMPEG_BINARY":          "ffmpeg",
		"FSA_STT_DEFAULT_LANGUAGE":   "en",
		"FSA_STT_ALLOWED_LANGUAGES":  "en",
		"FSA_STT_LOAD_RETRY_SECONDS": "120",
	}
	s, err := config.LoadFrom(func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok && v != ""
	}, "speech")
	if err != nil {
		t.Fatal(err)
	}
	engine := NewNativeSTT(&s.STT)
	if reason := engine.Ready(); reason != "" {
		t.Fatalf("native STT not ready: %s", reason)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := engine.WarmUp(ctx); err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	result, err := engine.Transcribe(ctx, audio, "en", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Language == nil || *result.Language != "en" || strings.TrimSpace(result.Text) == "" || len(result.Segments) == 0 {
		t.Fatalf("unexpected native result: %+v", result)
	}
}
