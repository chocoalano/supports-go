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
	"strings"
	"testing"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/ocr"
)

// nameDocument is a text-layer page that says one thing.
func nameDocument() *ocr.Document {
	const text = "Nama: BUDI SANTOSO RAHARJA"
	return &ocr.Document{FileType: "png", TotalPages: 1, PageFrom: 1, PageTo: 1, Engine: "tesseract", EngineVersion: "x",
		Pages: []ocr.PageOut{{Page: 1, Method: "native", Status: "completed", Text: text, Warnings: []string{},
			Lines: []ocr.LineOut{{Index: 0, Text: text}}}}}
}

func callFields(t *testing.T, cfg *config.Settings, engine ocr.Engine, method, path string, form map[string]string, logs io.Writer) (int, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if form != nil {
		part, err := w.CreateFormFile("file", "page.png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(smallPNG(t))
		for k, v := range form {
			_ = w.WriteField(k, v)
		}
	}
	_ = w.Close()
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(logs, nil)), OCR: engine})
	req := httptest.NewRequest(method, path, &body)
	req.Header.Set("X-API-Key", "k1")
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body)
	}
	return rec.Code, out
}

func fieldsEngine(t *testing.T, cfg *config.Settings, reads *int) spyReader {
	return spyReader{Tesseract: ocr.NewTesseract(&cfg.OCR), read: func(string, ocr.Params) (*ocr.Document, error) {
		*reads++
		return nameDocument(), nil
	}}
}

func errorOf(body map[string]any) (string, map[string]any) {
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	details, _ := e["details"].(map[string]any)
	return code, details
}

const extractFieldsPath = "/api/v1/ocr/extract-fields"

func TestExtractFieldsRefusesBeforeTheDocumentIsRead(t *testing.T) {
	cfg := ocrSettings(t, map[string]string{"FSA_OCR_TEMP_DIR": t.TempDir()})
	for name, want := range map[string]struct {
		form   map[string]string
		status int
		code   string
	}{
		"schema":    {map[string]string{"schema": `{"a":"text"}`}, 422, "invalid_schema"},
		"options":   {map[string]string{"schema": `{"a":"string"}`, "options": `{"evidence":"all"}`}, 422, "invalid_options"},
		"no model":  {map[string]string{"schema": `{"a":"string"}`, "options": `{"semantic":"required"}`}, 503, "ocr_semantic_unavailable"},
		"reference": {map[string]string{"schema": `{"b":"date","a":{"type":"integer","derive":{"operation":"age_in_years","from":"b"}}}`}, 422, "invalid_schema"},
	} {
		reads := 0
		status, body := callFields(t, cfg, fieldsEngine(t, cfg, &reads), http.MethodPost, extractFieldsPath, want.form, io.Discard)
		if code, _ := errorOf(body); status != want.status || code != want.code || reads != 0 {
			t.Errorf("%s: HTTP %d %v, document read %d times", name, status, body, reads)
		}
	}
}

// The single log line says what happened and how much - never a value, a label or a schema -
// and the upload goes with the request.
func TestExtractFieldsAnswersAndLogsNoContent(t *testing.T) {
	for _, singleSlot := range []string{"false", "true"} {
		temp := t.TempDir()
		cfg := ocrSettings(t, map[string]string{"FSA_OCR_TEMP_DIR": temp, "FSA_OCR_SINGLE_SLOT": singleSlot})
		reads := 0
		var logs bytes.Buffer
		status, body := callFields(t, cfg, fieldsEngine(t, cfg, &reads), http.MethodPost, extractFieldsPath,
			map[string]string{"schema": `{"nama":{"type":"string","description":"rahasia-deskripsi"}}`}, &logs)
		if status != 200 {
			t.Fatalf("HTTP %d %v", status, body)
		}
		data, _ := body["data"].(map[string]any)
		meta, _ := body["meta"].(map[string]any)
		if data["nama"] != "BUDI SANTOSO RAHARJA" || meta["status"] != "completed" || meta["extracted_fields"] != 1.0 {
			t.Fatalf("single slot %s: %v", singleSlot, body)
		}
		line := logs.String()
		if !strings.Contains(line, "ocr.extract_fields") || !strings.Contains(line, "outcome=ok") || !strings.Contains(line, "extracted=1") {
			t.Fatalf("log: %s", line)
		}
		for _, secret := range []string{"BUDI", "RAHARJA", "nama", "rahasia"} {
			if strings.Contains(line, secret) {
				t.Fatalf("the log holds %q: %s", secret, line)
			}
		}
		if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
			t.Fatalf("left behind: %v %v", left, err)
		}
	}
}

func TestExtractFieldsLimits(t *testing.T) {
	for name, want := range map[string]struct{ setting, value, limit string }{
		"characters": {"FSA_OCR_EXTRACT_MAX_CHARS", "5", "extract_chars"},
		"output":     {"FSA_OCR_EXTRACT_MAX_OUTPUT_BYTES", "100", "extract_output_bytes"},
	} {
		cfg := ocrSettings(t, map[string]string{"FSA_OCR_TEMP_DIR": t.TempDir(), want.setting: want.value})
		reads := 0
		status, body := callFields(t, cfg, fieldsEngine(t, cfg, &reads), http.MethodPost, extractFieldsPath,
			map[string]string{"schema": `{"nama":"string"}`}, io.Discard)
		code, details := errorOf(body)
		if status != 413 || code != "payload_too_large" || details["limit"] != want.limit {
			t.Errorf("%s: HTTP %d %v", name, status, body)
		}
	}
}

func TestExtractFieldsWithOCRDisabled(t *testing.T) {
	cfg := ocrSettings(t, map[string]string{"FSA_OCR_ENABLED": "false"})
	for method, path := range map[string]string{http.MethodPost: extractFieldsPath, http.MethodGet: extractFieldsPath + "/capabilities"} {
		var form map[string]string
		if method == http.MethodPost {
			form = map[string]string{"schema": `{"a":"string"}`}
		}
		status, body := callFields(t, cfg, ocr.NewTesseract(&cfg.OCR), method, path, form, io.Discard)
		if code, _ := errorOf(body); status != 503 || code != "ocr_disabled" {
			t.Errorf("%s: HTTP %d %v", path, status, body)
		}
	}
}
