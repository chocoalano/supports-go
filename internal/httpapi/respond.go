package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/pyjson"
)

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	// Marshalled first: a value JSON cannot hold must be a 500, not an empty 200.
	body, err := pyjson.Marshal(v)
	if err != nil {
		slog.Error("response could not be encoded", "error", err.Error())
		status, body = http.StatusInternalServerError, []byte(`{"error":{"code":"internal_error","message":"Internal server error.","details":{}}}`)
	}
	w.Header().Set("Content-Type", "application/json")
	send(w, status, append(body, '\n'))
}

// writeTimeout bounds how long a client may take to accept a response.
const writeTimeout = 60 * time.Second

// send writes a finished response under its own deadline. Set here rather than as the server's
// WriteTimeout, which would also count the time spent working on the request.
func send(w http.ResponseWriter, status int, body []byte) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(writeTimeout))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeError renders any error in the stable envelope; non-AppErrors become a generic 500
// so raw library messages never leak.
// detailError is Starlette's own bare `{"detail": "..."}` refusal (multipart parser limits), which the
// baseline passes through unchanged.
type detailError struct {
	Status int
	Msg    string
}

func (e *detailError) Error() string { return e.Msg }

func writeError(w http.ResponseWriter, err error) {
	var de *detailError
	if errors.As(err, &de) {
		writeJSON(w, de.Status, map[string]string{"detail": de.Msg})
		return
	}
	e, ok := apperr.As(err)
	if !ok {
		e = apperr.Internal()
	}
	for k, v := range e.Headers {
		w.Header().Set(k, v)
	}
	details := e.Details
	if details == nil {
		details = map[string]any{}
	}
	writeJSON(w, e.Status, errorEnvelope{Error: errorBody{Code: e.Code, Message: e.Message, Details: details}})
}

// writeDetail is FastAPI's default error body, {"detail": msg}.
func writeDetail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"detail": msg})
}
