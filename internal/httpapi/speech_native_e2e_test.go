package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/ocr"
	"github.com/esas/supports-go/internal/speech"
)

func TestSpeechTranscribeNativeHTTP(t *testing.T) {
	helper, model, audio := os.Getenv("FSA_STT_HELPER_E2E"), os.Getenv("FSA_STT_MODEL_E2E"), os.Getenv("FSA_STT_AUDIO_E2E")
	if helper == "" || model == "" || audio == "" {
		t.Skip("set FSA_STT_HELPER_E2E, FSA_STT_MODEL_E2E and FSA_STT_AUDIO_E2E for native HTTP STT verification")
	}
	payload, err := os.ReadFile(audio)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"FSA_API_KEYS":               "test:secret",
		"FSA_STT_ENABLED":            "true",
		"FSA_STT_HELPER_BINARY":      helper,
		"FSA_STT_MODEL":              model,
		"FSA_STT_VAD_MODEL":          os.Getenv("FSA_STT_VAD_MODEL_E2E"),
		"FSA_STT_DEFAULT_LANGUAGE":   "en",
		"FSA_STT_ALLOWED_LANGUAGES":  "en",
		"FSA_STT_LOAD_RETRY_SECONDS": "120",
		"FSA_STT_MAX_AUDIO_SECONDS":  "30",
	}
	cfg, err := config.LoadFrom(func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok && v != ""
	}, "speech")
	if err != nil {
		t.Fatal(err)
	}
	engine := speech.NewNativeSTT(&cfg.STT)
	if reason := engine.Ready(); reason != "" {
		t.Fatalf("native STT not ready: %s", reason)
	}
	defer engine.Close()
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Face: face.Unavailable{}, OCR: ocr.Unavailable{}, STT: engine})
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("audio", "speech.wav")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(payload)
	_ = form.WriteField("language", "en")
	_ = form.WriteField("include_segments", "true")
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/speech/transcribe", &body)
	req.Header.Set("X-API-Key", "secret")
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("native HTTP STT failed: %d %s", rec.Code, rec.Body)
	}
	var response struct {
		Text     string              `json:"text"`
		Language string              `json:"language"`
		Segments []transcriptSegment `json:"segments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Language != "en" || response.Text == "" || len(response.Segments) == 0 {
		t.Fatalf("unexpected native HTTP STT response: %s", rec.Body)
	}
}
