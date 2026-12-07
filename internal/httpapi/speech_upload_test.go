package httpapi

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/speech"
)

type countingSTT struct{ calls int }

func (s *countingSTT) Ready() string { return "" }
func (s *countingSTT) Transcribe(context.Context, string, string, bool) (*speech.Transcript, error) {
	s.calls++
	return &speech.Transcript{}, nil
}

// Security finding S2-03: an over-limit upload used to reach the engine as an empty file.
func TestSpeechOversizedAudioNeverReachesTheEngine(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "test:k1", "FSA_STT_ENABLED": "true", "FSA_STT_MAX_AUDIO_BYTES": "1024"}
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "speech")
	if err != nil {
		t.Fatal(err)
	}
	engine := &countingSTT{}
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Face: face.Unavailable{}, STT: engine})

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	pw, err := mw.CreateFormFile("audio", "over.wav")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = pw.Write(bytes.Repeat([]byte("A"), 1025))
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/speech/transcribe", &body)
	req.Header.Set("X-API-Key", "k1")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge || engine.calls != 0 {
		t.Fatalf("status=%d engine calls=%d body=%s", rec.Code, engine.calls, rec.Body.String())
	}
}

// stuckWriter is a client that stops reading: Write does not return until released.
type stuckWriter struct {
	*httptest.ResponseRecorder
	writing, release chan struct{}
}

func (w *stuckWriter) Write(b []byte) (int, error) {
	close(w.writing)
	<-w.release
	return w.ResponseRecorder.Write(b)
}

// Security finding S1-04/S3-03: a client that does not read its answer must not keep the slot.
func TestSpeechSlotIsFreeWhileTheResponseIsBeingWritten(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "test:k1", "FSA_STT_ENABLED": "true", "FSA_STT_MAX_CONCURRENT": "1", "FSA_STT_QUEUE_TIMEOUT_SECONDS": "1"}
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "speech")
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Face: face.Unavailable{}, STT: &countingSTT{}})
	request := func() *http.Request {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		pw, _ := mw.CreateFormFile("audio", "a.wav")
		_, _ = pw.Write([]byte("RIFF....WAVE"))
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/speech/transcribe", &body)
		req.Header.Set("X-API-Key", "k1")
		req.Header.Set("Content-Type", mw.FormDataContentType())
		return req
	}
	stuck := &stuckWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	go func() { h.ServeHTTP(stuck, request()); close(done) }()
	<-stuck.writing

	second := httptest.NewRecorder()
	h.ServeHTTP(second, request())
	close(stuck.release)
	<-done
	if second.Code != http.StatusOK {
		t.Fatalf("second request: %d %s", second.Code, second.Body.String())
	}
}
