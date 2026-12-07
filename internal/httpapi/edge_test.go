package httpapi

import (
	"bytes"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/liveness"
	"github.com/esas/supports-go/internal/ocr"
)

func sendWith(h http.Handler, method, target string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(""))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func corsServer(t *testing.T, origins string) http.Handler {
	t.Helper()
	return newTestServer(t, map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_CHALLENGE_SECRET": "x", "FSA_CORS_ORIGINS": origins}, "face")
}

// The expected values are those of the baseline's CORS middleware.
func TestCORSAnyOriginNeverNamesTheOrigin(t *testing.T) {
	h := corsServer(t, "*")
	for _, origin := range []string{"https://anything.example", "null"} {
		r := sendWith(h, "GET", "/api/v1/health", map[string]string{"Origin": origin})
		if got := r.Header().Get("Access-Control-Allow-Origin"); r.Code != 200 || got != "*" {
			t.Fatalf("origin %q: %d, allow-origin %q", origin, r.Code, got)
		}
	}
	r := sendWith(h, "OPTIONS", "/api/v1/face/verify", map[string]string{"Origin": "https://a.example", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "x-api-key"})
	if r.Code != 200 || r.Body.String() != "OK" || r.Header().Get("Access-Control-Allow-Origin") != "*" ||
		r.Header().Get("Access-Control-Allow-Headers") != "x-api-key" || r.Header().Get("Access-Control-Max-Age") != "600" {
		t.Fatalf("preflight: %d %q %v", r.Code, r.Body, r.Header())
	}
}

func TestCORSListedOriginsOnly(t *testing.T) {
	h := corsServer(t, "https://app.example.com")
	r := sendWith(h, "GET", "/api/v1/health", map[string]string{"Origin": "https://app.example.com"})
	if r.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" || r.Header().Get("Vary") != "Origin" {
		t.Fatalf("listed origin: %v", r.Header())
	}
	r = sendWith(h, "GET", "/api/v1/health", map[string]string{"Origin": "https://evil.example"})
	if r.Code != 200 || r.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unlisted origin: %d %v", r.Code, r.Header())
	}
	r = sendWith(h, "OPTIONS", "/api/v1/face/verify", map[string]string{"Origin": "https://evil.example", "Access-Control-Request-Method": "POST"})
	if r.Code != 400 || r.Body.String() != "Disallowed CORS origin" || r.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unlisted preflight: %d %q %v", r.Code, r.Body, r.Header())
	}
	// Not a preflight: the route answers, and it has no OPTIONS.
	if r = sendWith(h, "OPTIONS", "/api/v1/face/verify", map[string]string{"Origin": "https://evil.example"}); r.Code != 405 {
		t.Fatalf("plain OPTIONS: %d %v", r.Code, r.Header())
	}
}

// A redirect built from the Host header sends the client, key and all, wherever that header says,
// and downgrades to http behind a TLS proxy.
func TestTrailingSlashRedirectIsRelative(t *testing.T) {
	h := corsServer(t, "*")
	req := httptest.NewRequest("POST", "/api/v1/face/verify/?a=1", strings.NewReader(""))
	req.Host = "evil.example"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 307 || rec.Header().Get("Location") != "/api/v1/face/verify?a=1" {
		t.Fatalf("%d Location=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestAccessLogNamesTheCaller(t *testing.T) {
	var out bytes.Buffer
	env := map[string]string{"FSA_API_KEYS": "laravel:secret-key-value", "FSA_CHALLENGE_SECRET": "x", "FSA_RATE_LIMIT_PER_MINUTE": "1"}
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "face")
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewJSONHandler(&out, nil)), Face: face.Unavailable{}, OCR: ocr.Unavailable{}})
	for _, want := range []int{422, 429} {
		out.Reset()
		r := sendWith(h, "POST", "/api/v1/face/verify", map[string]string{"X-API-Key": "secret-key-value"})
		if r.Code != want {
			t.Fatalf("want %d, got %d %s", want, r.Code, r.Body)
		}
		if !strings.Contains(out.String(), `"caller":"laravel"`) || strings.Contains(out.String(), "secret-key-value") {
			t.Fatalf("log of a %d: %s", want, out.String())
		}
	}
}

func TestKeyWideRateLimitCannotBeSidesteppedByTenant(t *testing.T) {
	h := newTestServer(t, map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_CHALLENGE_SECRET": "x", "FSA_CALLER_RATE_LIMIT_PER_MINUTE": "2"}, "face")
	var got []int
	for _, tenant := range []string{"a", "b", "c"} {
		got = append(got, sendWith(h, "POST", "/api/v1/face/verify", map[string]string{"X-API-Key": "secret", "X-Tenant": tenant}).Code)
	}
	if got[0] != 422 || got[1] != 422 || got[2] != 429 {
		t.Fatalf("%v", got)
	}
}

func TestSingleUseChallengeIsRefusedTheSecondTime(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_CHALLENGE_SECRET": "x", "FSA_CHALLENGE_SINGLE_USE": "true"}
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "face")
	if err != nil {
		t.Fatal(err)
	}
	challenges, err := liveness.NewService("x", cfg.Liveness.TTL, cfg.Liveness.ActionCount, cfg.Liveness.Actions)
	if err != nil {
		t.Fatal(err)
	}
	challenges.Harden(cfg.Liveness.SingleUse, cfg.Liveness.MinActionCount)
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Face: face.Unavailable{}, OCR: ocr.Unavailable{}, Challenges: challenges})
	_, token, err := challenges.Issue(0)
	if err != nil {
		t.Fatal(err)
	}
	verify := func() *httptest.ResponseRecorder {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		_ = w.WriteField("token", token)
		part, _ := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="video"; filename="a.mp4"`}, "Content-Type": {"video/mp4"}})
		_, _ = part.Write([]byte("not really a video"))
		_ = w.Close()
		req := httptest.NewRequest("POST", "/api/v1/liveness/verify", &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.Header.Set("X-API-Key", "secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if first := verify(); first.Code == 400 {
		t.Fatalf("first use: %d %s", first.Code, first.Body)
	}
	if second := verify(); second.Code != 400 || code(t, second) != "invalid_challenge" {
		t.Fatalf("second use: %d %s", second.Code, second.Body)
	}
}
