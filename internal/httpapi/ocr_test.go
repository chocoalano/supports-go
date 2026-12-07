package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/ocr"
)

// spyReader keeps the real parameter and signature checks and replaces what needs the engine.
type spyReader struct {
	*ocr.Tesseract
	read func(path string, params ocr.Params) (*ocr.Document, error)
}

func (s spyReader) Accepts(context.Context, string, ocr.Params) error { return nil }

func (s spyReader) Read(_ context.Context, path, _ string, params ocr.Params) (*ocr.Document, error) {
	return s.read(path, params)
}

func ocrSettings(t *testing.T, env map[string]string) *config.Settings {
	t.Helper()
	all := map[string]string{"FSA_API_KEYS": "test:k1", "FSA_OCR_ENABLED": "true"}
	for k, v := range env {
		all[k] = v
	}
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := all[k]; return v, ok }, "ocr")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func smallPNG(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, image.NewGray(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func postDocument(t *testing.T, cfg *config.Settings, engine ocr.Engine, document []byte, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("file", "page.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(document)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	_ = w.Close()
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), OCR: engine})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ocr/extract", &body)
	req.Header.Set("X-API-Key", "k1")
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func textDocument(text string) *ocr.Document {
	return &ocr.Document{FileType: "png", TotalPages: 1, PageFrom: 1, PageTo: 1, Engine: "tesseract", EngineVersion: "x",
		Pages: []ocr.PageOut{{Page: 1, Method: "ocr", Status: "completed", Text: text, Lines: []ocr.LineOut{}, Warnings: []string{}}}}
}

// S2-07: the upload lives in a private directory under FSA_OCR_TEMP_DIR, which goes with the
// request, and nothing is left in the operating system's temporary directory.
func TestOCRUploadStaysInThePrivateWorkDirectory(t *testing.T) {
	osTmp, ocrTmp := t.TempDir(), t.TempDir()
	cfg := ocrSettings(t, map[string]string{"FSA_OCR_TEMP_DIR": ocrTmp})
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} { // the latter two are what Windows reads
		t.Setenv(name, osTmp)
	}

	var uploaded string
	var mode os.FileMode
	engine := spyReader{Tesseract: ocr.NewTesseract(&cfg.OCR), read: func(path string, _ ocr.Params) (*ocr.Document, error) {
		uploaded = path
		if st, err := os.Stat(filepath.Dir(path)); err == nil {
			mode = st.Mode().Perm()
		}
		return textDocument("ok"), nil
	}}
	if rec := postDocument(t, cfg, engine, smallPNG(t), nil); rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body)
	}
	resolved, err := filepath.EvalSymlinks(ocrTmp) // macOS: /var is a link
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no permission bits: there the directory takes the access list of its parent.
	private := mode == 0o700 || runtime.GOOS == "windows"
	if filepath.Dir(filepath.Dir(uploaded)) != resolved || !private {
		t.Fatalf("upload at %q (directory mode %v), want a 0700 directory under %q", uploaded, mode, ocrTmp)
	}
	for _, dir := range []string{osTmp, ocrTmp} {
		if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
			t.Fatalf("left behind in %s: %v %v", dir, left, err)
		}
	}
}

// S2-06 / S3-04: repeated language codes are one language, and the answer is bounded.
func TestOCRLanguagesAreDeduplicatedAndTheResponseIsBounded(t *testing.T) {
	cfg := ocrSettings(t, map[string]string{"FSA_OCR_TEMP_DIR": t.TempDir(), "FSA_OCR_MAX_RESPONSE_BYTES": "1024"})
	var languages []string
	engine := spyReader{Tesseract: ocr.NewTesseract(&cfg.OCR), read: func(_ string, p ocr.Params) (*ocr.Document, error) {
		languages = p.Languages
		return textDocument(strings.Repeat("X", 4096)), nil
	}}
	rec := postDocument(t, cfg, engine, smallPNG(t), map[string]string{"languages": strings.Repeat("eng,", 99) + "eng"})
	if len(languages) != 1 || languages[0] != "eng" {
		t.Fatalf("languages = %q", languages)
	}
	var answer struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusRequestEntityTooLarge || answer.Error.Code != "payload_too_large" || answer.Error.Details["limit"] != "response_bytes" {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body)
	}
}

// S2-06: a reading that runs out of time is a 504 that says how long it had, not a 500.
func TestOCRDeadlineIs504(t *testing.T) {
	needsPOSIXShell(t)
	dir := t.TempDir()
	script := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	engine := script("tesseract", `case "$1" in
--version) echo "tesseract 5.5.0" ;;
--list-langs) printf 'List of available languages (2):\neng\nind\n' ;;
esac
`)
	cfg := ocrSettings(t, map[string]string{
		"FSA_OCR_TEMP_DIR": t.TempDir(), "FSA_OCR_TESSERACT_BINARY": engine,
		"FSA_OCR_PDF_WORKER_COMMAND": script("worker", "exec sleep 30\n"), "FSA_OCR_PROCESSING_DEADLINE_SECONDS": "1",
	})
	rec := postDocument(t, cfg, ocr.NewTesseract(&cfg.OCR), []byte("%PDF-1.7\n"), nil)
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), `"processing_timeout"`) ||
		!strings.Contains(rec.Body.String(), `"deadline_seconds":1`) {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body)
	}
}
