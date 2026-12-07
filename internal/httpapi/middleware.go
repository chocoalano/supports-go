package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/esas/supports-go/internal/apperr"
)

type ctxKey int

const (
	ctxRequestID ctxKey = iota
	ctxCaller
)

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

func RequestID(ctx context.Context) string { s, _ := ctx.Value(ctxRequestID).(string); return s }
func Caller(ctx context.Context) string    { s, _ := ctx.Value(ctxCaller).(string); return s }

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
		ctx := context.WithValue(r.Context(), ctxRequestID, id)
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
				"caller", Caller(ctx), "status", sw.status, "latency_ms", time.Since(start).Milliseconds())
		}()
		next.ServeHTTP(sw, r.WithContext(ctx))
	})
}

// withCORS is NOT access control; it only sets headers for configured origins.
func withCORS(origins []string, next http.Handler) http.Handler {
	if len(origins) == 0 {
		return next
	}
	allowed := map[string]bool{}
	for _, o := range origins {
		allowed[o] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && (allowed["*"] || allowed[o]) {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "X-API-Key, X-Tenant, X-Request-ID, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
