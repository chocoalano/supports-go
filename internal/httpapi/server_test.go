package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/ocr"
)

func newTestServer(t *testing.T, env map[string]string, role string) http.Handler {
	t.Helper()
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, role)
	if err != nil {
		t.Fatal(err)
	}
	return New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Face: face.Unavailable{}, OCR: ocr.Unavailable{}})
}

func do(h http.Handler, method, path, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(""))
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func code(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("not an error envelope: %s", rec.Body)
	}
	return e.Error.Code
}

var base = map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_CHALLENGE_SECRET": "x"}

func TestAuthMatrix(t *testing.T) {
	h := newTestServer(t, base, "all")
	if r := do(h, "POST", "/api/v1/face/verify", ""); r.Code != 401 || code(t, r) != "unauthorized" {
		t.Fatalf("missing key: %d %s", r.Code, r.Body)
	}
	if r := do(h, "POST", "/api/v1/face/verify", "wrong"); r.Code != 401 {
		t.Fatalf("wrong key: %d", r.Code)
	}
	if r := do(h, "POST", "/api/v1/face/verify", "secret"); r.Code != 422 {
		t.Fatalf("valid key, no form (FastAPI validates after auth): %d %s", r.Code, r.Body)
	}
}

func TestNoKeysIsClosedUnlessDebug(t *testing.T) {
	h := newTestServer(t, map[string]string{"FSA_CHALLENGE_SECRET": "x"}, "all")
	if r := do(h, "POST", "/api/v1/ocr/extract", "anything"); r.Code != 503 || code(t, r) != "api_keys_not_configured" {
		t.Fatalf("got %d %s", r.Code, r.Body)
	}
	h = newTestServer(t, map[string]string{"FSA_DEBUG": "true"}, "all")
	if r := do(h, "POST", "/api/v1/ocr/extract", ""); r.Code != 503 || code(t, r) != "ocr_disabled" {
		t.Fatalf("debug: %d %s", r.Code, r.Body)
	}
}

func TestProbesAreOpen(t *testing.T) {
	h := newTestServer(t, base, "all")
	for _, p := range []string{"/api/v1/health", "/api/v1/ocr/ready", "/api/v1/speech/ready"} {
		if r := do(h, "GET", p, ""); r.Code == 401 {
			t.Fatalf("%s must not require a key", p)
		}
	}
}

func TestRoleMountingAndHiddenRoutes(t *testing.T) {
	h := newTestServer(t, base, "ocr")
	if r := do(h, "POST", "/api/v1/face/verify", "secret"); r.Code != 404 || !strings.Contains(r.Body.String(), `{"detail":"Not Found"}`) {
		t.Fatalf("face on ocr role (baseline: bare FastAPI detail): %d %s", r.Code, r.Body)
	}
	if r := do(h, "GET", "/api/v1/health", ""); r.Code != 200 {
		t.Fatalf("health must exist on every role: %d", r.Code)
	}
	// The Face playground exists only where /face/* does; the API documents exist on every role (docs_test.go).
	for _, p := range []string{"/", "/demo"} {
		if r := do(h, "GET", p, ""); r.Code != 404 {
			t.Fatalf("%s should be 404 off the Face role, got %d", p, r.Code)
		}
	}
	if r := do(h, "GET", "/api/v1/ocr/extract", "secret"); r.Code != 405 {
		t.Fatalf("wrong method: %d", r.Code)
	}
}

func TestRateLimitedHasRetryAfter(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "a:k", "FSA_CHALLENGE_SECRET": "x", "FSA_RATE_LIMIT_PER_MINUTE": "1"}
	h := newTestServer(t, env, "ocr")
	do(h, "POST", "/api/v1/ocr/extract", "k")
	r := do(h, "POST", "/api/v1/ocr/extract", "k")
	if r.Code != 429 || code(t, r) != "rate_limited" || r.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d %v", r.Code, r.Header())
	}
}

func TestRequestID(t *testing.T) {
	h := newTestServer(t, base, "ocr")
	req := httptest.NewRequest("GET", "/api/v1/ocr/ready", nil) // the baseline stamps X-Request-ID on OCR paths only
	req.Header.Set("X-Request-ID", "abc-12345")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("X-Request-ID") != "abc-12345" {
		t.Fatal("valid id must be kept")
	}
	req.Header.Set("X-Request-ID", "bad id!!")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Request-ID"); got == "" || got == "bad id!!" {
		t.Fatalf("invalid id must be replaced, got %q", got)
	}
}

func TestOversizedBodyRejected(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "a:k", "FSA_OCR_ENABLED": "true", "FSA_OCR_MAX_UPLOAD_BYTES": "10", "FSA_OCR_SCHEMA_MAX_BYTES": "1"}
	h := newTestServer(t, env, "ocr")
	req := httptest.NewRequest("POST", "/api/v1/ocr/extract", strings.NewReader(strings.Repeat("x", 70<<10)))
	req.Header.Set("X-API-Key", "k")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 413 || code(t, rec) != "payload_too_large" {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

func TestOCRDisabledReadiness(t *testing.T) {
	h := newTestServer(t, base, "ocr")
	r := do(h, "GET", "/api/v1/ocr/ready", "")
	var got map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &got)
	if r.Code != 503 || got["status"] != "not_ready" || got["reason"] != "disabled" || got["engine"] != "tesseract" {
		t.Fatalf("got %d %s", r.Code, r.Body)
	}
}

func TestHealthShapeMatchesBaseline(t *testing.T) {
	h := newTestServer(t, base, "speech")
	r := do(h, "GET", "/api/v1/health", "")
	var got map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &got)
	for _, k := range []string{"status", "version", "model", "model_loaded"} {
		if _, ok := got[k]; !ok {
			t.Fatalf("missing %s in %s", k, r.Body)
		}
	}
	if len(got) != 4 {
		t.Fatalf("extra fields: %s", r.Body)
	}
}

func TestSpeechReadyBaselineShape(t *testing.T) {
	h := newTestServer(t, base, "speech")
	r := do(h, "GET", "/api/v1/speech/ready", "")
	var got struct {
		Status string
		STT    struct {
			Enabled, Ready bool
			Reason         *string
		}
	}
	_ = json.Unmarshal(r.Body.Bytes(), &got)
	if r.Code != 503 || got.Status != "not_ready" || got.STT.Enabled || got.STT.Reason == nil || *got.STT.Reason != "disabled" {
		t.Fatalf("got %d %s", r.Code, r.Body)
	}
}

func TestTenantBucketsAreSeparate(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "a:k", "FSA_RATE_LIMIT_PER_MINUTE": "1"}
	h := newTestServer(t, env, "ocr")
	send := func(tenant string) int {
		req := httptest.NewRequest("POST", "/api/v1/ocr/extract", strings.NewReader(""))
		req.Header.Set("X-API-Key", "k")
		req.Header.Set("X-Tenant", tenant)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if send("acme") == 429 || send("globex") == 429 || send("acme") != 429 {
		t.Fatal("rate limit must count per key and workspace")
	}
}
