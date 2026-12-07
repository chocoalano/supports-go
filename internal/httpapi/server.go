// Package httpapi mounts routes by runtime role. DTOs live here, separate from domain types.
package httpapi

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/esas/supports-go/internal/admission"
	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/auth"
	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/fields"
	"github.com/esas/supports-go/internal/liveness"
	"github.com/esas/supports-go/internal/ocr"
	"github.com/esas/supports-go/internal/openapi"
	"github.com/esas/supports-go/internal/speech"
)

type Deps struct {
	Settings   *config.Settings
	Log        *slog.Logger
	Face       face.Engine
	Sampler    face.Sampler
	Challenges *liveness.Service
	OCR        ocr.Engine
	STT        speech.SpeechToText
	TTS        speech.TextToSpeech
}

type server struct {
	Deps
	mux     *http.ServeMux
	auth    *auth.Authenticator
	limiter *auth.Limiter

	ops          []openapi.Op
	faceGate     *admission.Gate
	sttGate      *admission.Gate
	ttsGate      *admission.Gate
	faceBytes    *admission.Budget
	ocrGate      *admission.Gate
	ocrFieldGate *admission.Gate
	ocrProbe     sync.Mutex
	ocrAskedAt   time.Time
	ocrVersion   string
	ocrState     ocr.Readiness
	scorer       fields.SemanticScorer // nil when the local model cannot be used
}

// New builds the root handler. Routes outside the role (and /, /docs, /openapi.json) are 404 envelopes.
func New(d Deps) http.Handler {
	s := &server{Deps: d}
	cfg := d.Settings
	s.auth = auth.New(cfg.APIKeys, cfg.Debug)
	s.limiter = auth.NewLimiter(cfg.RateLimitPerMinute).WithCallerLimit(cfg.CallerRateLimit)

	mux := http.NewServeMux()
	s.mux = mux

	// Probes are open; /health keeps the Face contract on every role (docs/ARCHITECTURE.md §11).
	s.add(healthOp(), s.health)

	if cfg.Role.Serves(config.RoleFace) {
		g := cfg.Face.Gate
		s.faceGate = admission.NewGate(g.MaxConcurrent, g.QueueDepth, g.QueueTimeout)
		s.faceBytes = admission.NewBudget(cfg.Face.MaxBufferedBytes)
		fops := faceOps()
		s.add(fops[0], s.guarded(cfg.MaxFaceRequestBytes(), s.faceAdmission(cfg.MaxFaceRequestBytes(), s.verifyFace)))
		s.add(fops[1], s.guarded(cfg.MaxFaceImageRequestBytes(), s.faceAdmission(cfg.MaxFaceImageRequestBytes(), s.verifyFaceImage)))
		s.add(fops[2], s.guarded(1<<20, s.livenessChallenge))
		s.add(fops[3], s.guarded(cfg.MaxFaceRequestBytes(), s.livenessVerify))
	}
	if cfg.Role.Serves(config.RoleSpeech) {
		s.sttGate = admission.NewGate(cfg.STT.Gate.MaxConcurrent, cfg.STT.Gate.QueueDepth, cfg.STT.Gate.QueueTimeout)
		s.ttsGate = admission.NewGate(cfg.TTS.Gate.MaxConcurrent, cfg.TTS.Gate.QueueDepth, cfg.TTS.Gate.QueueTimeout)
		sops := pendingSpeechOps()
		s.add(sops[0], s.guarded((cfg.STT.MaxAudioBytes+1<<20), s.transcribe))
		s.add(sops[1], s.synthesizeRoute())
		s.add(sops[2], s.guarded(0, s.speechVoices))
		s.add(sops[3], s.guarded(0, s.speechCapabilities))
		s.add(sops[4], s.speechReady)
	}
	if cfg.Role.Serves(config.RoleOCR) {
		o := cfg.OCR
		s.ocrGate = admission.NewGate(o.Gate.MaxConcurrent, o.Gate.QueueDepth, o.Gate.QueueTimeout)
		s.ocrFieldGate = admission.NewGate(o.ExtractGate.MaxConcurrent, o.ExtractGate.QueueDepth, o.ExtractGate.QueueTimeout)
		if o.SingleSlot {
			s.ocrFieldGate = s.ocrGate
		}
		if o.Enabled {
			s.scorer = fields.BuildScorer(o)
		}
		oops := ocrOps()
		// Admission is outside the guard, as the baseline's middleware is; it bounds the body.
		s.add(oops[0], s.ocrAdmission(s.guarded(0, s.extractOCR)))
		s.add(oops[1], s.ocrAdmission(s.guarded(0, s.extractFields)))
		s.add(oops[2], s.guarded(0, s.fieldsCapabilities))
		s.add(oops[3], s.ocrReady)
	}

	s.mountDocs()
	mux.HandleFunc("/", s.fallback)
	return &root{Handler: withBase(d.Log, withCORS(cfg.CORSOrigins, s.headGuard(mux))), srv: s}
}

// headGuard: FastAPI routes answer only the methods they declare, so HEAD on a GET route is a 405
// (Go's mux would serve it as GET).
func (s *server) headGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			s.fallback(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// allowedMethods lists the methods some registered route answers for this path.
func (s *server) allowedMethods(r *http.Request, path string) []string {
	var out []string
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		probe := r.Clone(r.Context())
		probe.Method, probe.URL.Path = m, path
		if _, pattern := s.mux.Handler(probe); pattern != "" && pattern != "/" {
			out = append(out, m)
		}
	}
	return out
}

// fallback reproduces Starlette's router misses: bare {"detail": ...} bodies, `Allow` on 405, and a 307
// to the slash-less path when that one exists (redirect_slashes).
func (s *server) fallback(w http.ResponseWriter, r *http.Request) {
	if allow := s.allowedMethods(r, r.URL.Path); len(allow) > 0 {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		writeDetail(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	if p := r.URL.Path; len(p) > 1 && strings.HasSuffix(p, "/") {
		if t := strings.TrimRight(p, "/"); !strings.HasPrefix(t, "//") && len(s.allowedMethods(r, t)) > 0 {
			// Relative: the Host header is the client's, and TLS may end at a proxy.
			u := url.URL{Path: t, RawQuery: r.URL.RawQuery}
			w.Header().Set("Location", u.String())
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
	}
	writeDetail(w, http.StatusNotFound, "Not Found")
}

// guarded runs API key check, then rate limit, then caps the body, all before the handler
// touches (and therefore before any multipart parsing of) the body.
func (s *server) guarded(maxBody int64, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Answers hold biometric scores and document contents.
		w.Header().Set("Cache-Control", "no-store")
		caller, err := s.auth.Authenticate(r.Header.Get("X-API-Key"))
		if err != nil {
			writeError(w, err)
			return
		}
		who := meta(r.Context())
		who.caller, who.tenant = caller, auth.Tenant(r.Header.Get("X-Tenant"))
		if err := s.limiter.Allow(caller, r.Header.Get("X-Tenant")); err != nil {
			writeError(w, err)
			return
		}
		if maxBody > 0 {
			if r.ContentLength > maxBody {
				writeError(w, apperr.PayloadTooLarge("upload"))
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		h(w, r)
	}
}

// faceAdmission refuses before the upload is read when no more may wait: the photos of a waiting
// request are held in memory.
func (s *server) faceAdmission(maxBody int64, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		size := r.ContentLength
		if size < 0 {
			size = maxBody
		}
		release, ok := s.faceBytes.Take(size)
		if !ok || s.faceGate.Full() {
			if ok {
				release()
			}
			writeError(w, s.faceGate.Refusal())
			return
		}
		defer release()
		h(w, r)
	}
}

// healthResponse is the baseline's HealthResponse (contract/openapi-python-all.json): all four
// fields required. `model` is the Face engine's id, on every role, as the Python route does.
type healthResponse struct {
	Status      string `json:"status"`
	Version     string `json:"version"`
	Model       string `json:"model"`
	ModelLoaded bool   `json:"model_loaded"`
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, healthResponse{Status: "ok", Version: s.Settings.AppVersion, Model: s.Face.Name(), ModelLoaded: s.Face.Loaded()})
}

// featureReadiness / speechReadiness: FeatureReadiness and SpeechReadiness in the baseline.
type featureReadiness struct {
	Enabled bool    `json:"enabled"`
	Ready   bool    `json:"ready"`
	Reason  *string `json:"reason"`
}

type speechReadiness struct {
	Status string           `json:"status"`
	STT    featureReadiness `json:"stt"`
	TTS    featureReadiness `json:"tts"`
}

func reasonPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// speechReady answers 200 when every enabled feature could serve and at least one is enabled,
// else 503 with the same body (baseline routes/speech.py). No native engine yet: an enabled
// feature is "engine_not_installed".
func (s *server) speechReady(w http.ResponseWriter, r *http.Request) {
	feat := func(enabled bool, reason string) featureReadiness {
		if !enabled {
			return featureReadiness{Enabled: false, Ready: false, Reason: reasonPtr("disabled")}
		}
		return featureReadiness{Enabled: true, Ready: reason == "", Reason: reasonPtr(reason)}
	}
	sttReason, ttsReason := "engine_not_installed", "engine_not_installed"
	if s.STT != nil {
		sttReason = s.STT.Ready()
	}
	if s.TTS != nil {
		ttsReason = s.TTS.Ready()
	}
	stt, tts := feat(s.Settings.STT.Enabled, sttReason), feat(s.Settings.TTS.Enabled, ttsReason)
	ready := false
	for _, f := range []featureReadiness{stt, tts} {
		if f.Enabled {
			ready = f.Ready || ready
		}
	}
	for _, f := range []featureReadiness{stt, tts} {
		if f.Enabled && !f.Ready {
			ready = false
		}
	}
	status, code := "not_ready", http.StatusServiceUnavailable
	if ready {
		status, code = "ready", http.StatusOK
	}
	writeJSON(w, code, speechReadiness{Status: status, STT: stt, TTS: tts})
}

type ocrReadiness struct {
	Status        string  `json:"status" oa:"enum=ready|not_ready"`
	Engine        string  `json:"engine"`
	EngineVersion *string `json:"engine_version"`
	Reason        *string `json:"reason"`
}

// ocrReadyFor is how long a readiness answer is repeated.
const ocrReadyFor = 5 * time.Second

// ocrReady is open like /health. The engine is asked about itself by a child process, so one
// probe runs at a time and the others find the answer cached (baseline `_probe_lock`).
func (s *server) ocrReady(w http.ResponseWriter, r *http.Request) {
	if !s.Settings.OCR.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, ocrReadiness{Status: "not_ready", Engine: s.OCR.Name(), Reason: reasonPtr("disabled")})
		return
	}
	s.ocrProbe.Lock()
	if time.Since(s.ocrAskedAt) >= ocrReadyFor {
		s.ocrVersion, s.ocrState = s.OCR.Version(r.Context()), s.OCR.Ready(r.Context())
		if r.Context().Err() == nil { // an answer cut short by a client that left is not remembered
			s.ocrAskedAt = time.Now()
		}
	}
	ver, rd := s.ocrVersion, s.ocrState
	s.ocrProbe.Unlock()
	status, code := "ready", http.StatusOK
	if !rd.Ready {
		status, code = "not_ready", http.StatusServiceUnavailable
	}
	writeJSON(w, code, ocrReadiness{Status: status, Engine: s.OCR.Name(), EngineVersion: reasonPtr(ver), Reason: reasonPtr(rd.Reason)})
}
