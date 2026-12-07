package httpapi

import (
	"embed"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/openapi"
)

//go:embed webassets/*
var webassets embed.FS

func reflectTypeOf(v any) reflect.Type { return reflect.TypeOf(v) }

// challengeRequest is the optional JSON body of POST /liveness/challenge (ChallengeRequest in the baseline).
type challengeRequest struct {
	ActionCount *int `json:"action_count" oa:"min=1,max=6"`
}

func (challengeRequest) OpenAPIName() string  { return "ChallengeRequest" }
func (healthResponse) OpenAPIName() string    { return "HealthResponse" }
func (challengeResponse) OpenAPIName() string { return "ChallengeResponse" }
func (challengeAction) OpenAPIName() string   { return "ChallengeAction" }
func (speechReadiness) OpenAPIName() string   { return "SpeechReadiness" }
func (featureReadiness) OpenAPIName() string  { return "FeatureReadiness" }
func (ocrReadiness) OpenAPIName() string      { return "OcrReadiness" }

const (
	faceDescription = "Stateless face-similarity API. Send 5 reference photos plus either a " +
		"captured still (`/face/verify-image`) or a recorded video clip " +
		"(`/face/verify`); the response reports how closely the person in it " +
		"matches the photos. Nothing is persisted.\n\n" +
		"Liveness is a property of a clip and never of a still: `/face/verify` " +
		"can check a signed challenge across frames, and `/face/verify-image` " +
		"reports no liveness at all. A caller sending a photograph owns that " +
		"question and has to answer it some other way."
	speechDescription = "Speech: `/speech/transcribe` turns a recording into text and " +
		"`/speech/synthesize` turns text into MP3. Voices are this service's own " +
		"aliases, listed by `/speech/voices`; no provider's identifiers are part of " +
		"the contract. Nothing is persisted."
	ocrDescription = "OCR: `/ocr/extract` reads a PNG or a PDF and returns its text as an array of pages, " +
		"each with lines, positions and the engine's own confidence. `/ocr/extract-fields` reads " +
		"a document against a schema the caller sends and returns exactly those fields, each " +
		"with the text it was read from and a status that says when it could not be - never a " +
		"guess. `/ocr/ready` says whether it could. Nothing is persisted."
)

// add registers a route AND records its description, so the generated document is the route table.
func (s *server) add(op openapi.Op, h http.HandlerFunc) {
	s.ops = append(s.ops, op)
	s.mux.HandleFunc(op.Method+" "+s.Settings.APIPrefix+op.Path, h)
}

// OpenAPIDocument is the document this server serves at /openapi.json.
func (s *server) openAPIDocument() ([]byte, error) {
	cfg := s.Settings
	ops := make([]openapi.Op, len(s.ops))
	for i, op := range s.ops {
		op.Path = cfg.APIPrefix + op.Path
		ops[i] = op
	}
	return openapi.Doc{Title: cfg.AppName, Version: cfg.AppVersion, Description: description(cfg), Ops: ops}.Build()
}

// OpenAPI renders the document for a settings object and the routes it would serve, for tests and tooling.
func OpenAPI(d Deps) ([]byte, error) {
	h := New(d).(*root)
	return h.srv.openAPIDocument()
}

type root struct {
	http.Handler
	srv *server
}

// mountDocs registers /openapi.json, /docs, /redoc (every role) and `/` + `/demo` (Face role), each behind its switch.
func (s *server) mountDocs() {
	cfg := s.Settings
	if cfg.EnableDocs {
		var once sync.Once
		var doc []byte
		var docErr error
		s.mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { doc, docErr = s.openAPIDocument() })
			if docErr != nil {
				writeError(w, docErr)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(doc)
		})
		page := func(body string) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; worker-src 'self' blob:")
				_, _ = w.Write([]byte(body))
			}
		}
		title := cfg.AppName
		s.mux.HandleFunc("GET /docs", page(`<!DOCTYPE html>
<html><head><meta name="viewport" content="width=device-width, initial-scale=1.0">
<link type="text/css" rel="stylesheet" href="/docs/assets/swagger-ui.css"><title>`+htmlEscape(title)+` - Swagger UI</title></head>
<body><div id="swagger-ui"></div>
<script src="/docs/assets/swagger-ui-bundle.js"></script>
<script src="/docs/assets/init.js"></script></body></html>`))
		s.mux.HandleFunc("GET /docs/assets/init.js", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = w.Write([]byte(`SwaggerUIBundle({url: '/openapi.json', dom_id: '#swagger-ui', layout: 'BaseLayout', deepLinking: true, showExtensions: true, showCommonExtensions: true, presets: [SwaggerUIBundle.presets.apis]})`))
		})
		s.mux.HandleFunc("GET /docs/oauth2-redirect", page(`<!doctype html><html><body><script>window.close()</script></body></html>`))
		s.mux.HandleFunc("GET /redoc", page(`<!DOCTYPE html>
<html><head><title>`+htmlEscape(title)+` - ReDoc</title><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"></head>
<body><redoc spec-url="/openapi.json"></redoc><script src="/docs/assets/redoc.standalone.js"></script></body></html>`))
		for _, f := range []struct{ name, ct string }{{"swagger-ui-bundle.js", "text/javascript"}, {"swagger-ui.css", "text/css"}, {"redoc.standalone.js", "text/javascript"}} {
			f := f
			b, _ := webassets.ReadFile("webassets/" + f.name)
			s.mux.HandleFunc("GET /docs/assets/"+f.name, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", f.ct+"; charset=utf-8")
				w.Header().Set("Cache-Control", "public, max-age=86400")
				_, _ = w.Write(b)
			})
		}
	}
	if cfg.EnableDemo && cfg.Role.Serves(config.RoleFace) {
		s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/demo")
			w.WriteHeader(http.StatusTemporaryRedirect)
		})
		// The page handles an API key: it runs only its own script and cannot be framed.
		for _, f := range []struct{ route, name, ct string }{
			{"GET /demo", "demo.html", "text/html; charset=utf-8"},
			{"GET /demo/app.js", "demo.js", "text/javascript; charset=utf-8"},
		} {
			b, _ := webassets.ReadFile("webassets/" + f.name)
			content := string(b)
			if cfg.APIPrefix != "/api/v1" {
				content = strings.ReplaceAll(content, "/api/v1/", cfg.APIPrefix+"/")
			}
			s.mux.HandleFunc(f.route, func(w http.ResponseWriter, r *http.Request) {
				h := w.Header()
				h.Set("Content-Type", f.ct)
				h.Set("Content-Security-Policy", demoPolicy)
				h.Set("X-Content-Type-Options", "nosniff")
				h.Set("X-Frame-Options", "DENY")
				h.Set("Referrer-Policy", "no-referrer")
				_, _ = io.WriteString(w, content)
			})
		}
	}
}

const demoPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; media-src 'self' blob:; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}
