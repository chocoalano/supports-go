package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/esas/supports-go/internal/apperr"
)

type ctxKey int

const (
	ctxRequestID ctxKey = iota
	ctxMeta
)

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

func RequestID(ctx context.Context) string { s, _ := ctx.Value(ctxRequestID).(string); return s }

// requestMeta is what later layers learn about a request, for the access log of the outer one.
type requestMeta struct{ caller, tenant string }

func meta(ctx context.Context) *requestMeta {
	m, _ := ctx.Value(ctxMeta).(*requestMeta)
	if m == nil {
		return &requestMeta{}
	}
	return m
}

func Caller(ctx context.Context) string { return meta(ctx).caller }

func newRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// maxDrain is the most of a refused upload that is read and thrown away: the largest body the
// reverse proxy lets through.
const maxDrain = 128 << 20

type statusWriter struct {
	http.ResponseWriter
	status int
	// The request's own body, taken before any handler wraps it. Nil when there is nothing to drain.
	body io.Reader
}

// WriteHeader reads what is left of a refused upload before answering. net/http closes a
// connection whose large body was not consumed, and a client still sending then sees a broken
// connection instead of the refusal.
func (s *statusWriter) WriteHeader(c int) {
	s.status = c
	if c >= http.StatusBadRequest && s.body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(s.body, maxDrain))
		s.body = nil
		// The time spent receiving is not time the client took to accept the answer.
		_ = http.NewResponseController(s.ResponseWriter).SetWriteDeadline(time.Now().Add(writeTimeout))
	}
	s.ResponseWriter.WriteHeader(c)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter } // for ResponseController

// withBase: request id (valid inbound id is kept, otherwise generated), panic recovery, access log.
func withBase(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !validRequestID.MatchString(id) {
			id = newRequestID()
		}
		if strings.Contains(r.URL.Path, "/ocr/") { // the baseline stamps the id on OCR responses only
			w.Header().Set("X-Request-ID", id)
		}
		who := &requestMeta{}
		ctx := context.WithValue(context.WithValue(r.Context(), ctxRequestID, id), ctxMeta, who)
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		// Not for `Expect: 100-continue`: nothing has been sent, and reading would ask for it.
		if r.Header.Get("Expect") == "" {
			sw.body = r.Body
		}
		start := time.Now()
		defer func() {
			if rec := recover(); rec != nil {
				log.Error("panic", "request_id", id, "path", r.URL.Path)
				writeError(sw, apperr.Internal())
			}
			log.Info("request", "request_id", id, "method", r.Method, "path", r.URL.Path,
				"caller", who.caller, "tenant", who.tenant, "status", sw.status, "latency_ms", time.Since(start).Milliseconds())
		}()
		next.ServeHTTP(sw, r.WithContext(ctx))
	})
}

// corsMethods and corsMaxAge are what the baseline's middleware announces.
const (
	corsMethods = "DELETE, GET, HEAD, OPTIONS, PATCH, POST, PUT"
	corsMaxAge  = "600"
)

// withCORS is NOT access control; it answers browsers as the baseline does (Starlette's
// CORSMiddleware, all methods and headers, no credentials). With `*` the answer is the literal
// `*`, never the caller's origin.
func withCORS(origins []string, next http.Handler) http.Handler {
	if len(origins) == 0 {
		return next
	}
	allowed := map[string]bool{}
	for _, o := range origins {
		allowed[o] = true
	}
	all := allowed["*"]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		method := r.Header.Get("Access-Control-Request-Method")
		if r.Method != http.MethodOptions || method == "" {
			switch {
			case all:
				h.Set("Access-Control-Allow-Origin", "*")
			case allowed[origin]:
				h.Set("Access-Control-Allow-Origin", origin)
				h.Add("Vary", "Origin")
			}
			next.ServeHTTP(w, r)
			return
		}
		var refused []string
		if all {
			h.Set("Access-Control-Allow-Origin", "*")
		} else {
			h.Set("Vary", "Origin")
			if allowed[origin] {
				h.Set("Access-Control-Allow-Origin", origin)
			} else {
				refused = append(refused, "origin")
			}
		}
		if !slices.Contains(strings.Split(corsMethods, ", "), method) {
			refused = append(refused, "method")
		}
		if asked := r.Header.Get("Access-Control-Request-Headers"); asked != "" {
			h.Set("Access-Control-Allow-Headers", asked)
		}
		if r.Header.Get("Access-Control-Request-Private-Network") != "" {
			refused = append(refused, "private-network")
		}
		h.Set("Access-Control-Allow-Methods", corsMethods)
		h.Set("Access-Control-Max-Age", corsMaxAge)
		h.Set("Content-Type", "text/plain; charset=utf-8")
		status, body := http.StatusOK, "OK"
		if len(refused) > 0 {
			status, body = http.StatusBadRequest, "Disallowed CORS "+strings.Join(refused, ", ")
		}
		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}
