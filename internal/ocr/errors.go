package ocr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/esas/supports-go/internal/apperr"
)

// Codes, messages and details are the baseline's (app/core/errors.py and app/services/ocr).

func invalidRequest(msg string) *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "invalid_request", msg)
}

func invalidUpload(msg string) *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "invalid_upload", msg)
}

func tooLarge(msg, limit string) *apperr.Error {
	return apperr.New(http.StatusRequestEntityTooLarge, "payload_too_large", msg).With("limit", limit)
}

func unsupportedMedia() *apperr.Error {
	return apperr.New(http.StatusUnsupportedMediaType, "unsupported_media_type", "Only PNG and PDF documents are accepted.").
		With("supported", []string{"png", "pdf"})
}

func decodeFailed(msg string) *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "document_decode_failed", msg)
}

func passwordProtected() *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "pdf_password_protected", "The PDF is password protected and cannot be read.")
}

func unavailable(msg, reason string) *apperr.Error {
	return apperr.New(http.StatusServiceUnavailable, "ocr_engine_unavailable", msg).With("reason", reason)
}

func languageDataMissing() *apperr.Error {
	return apperr.New(http.StatusServiceUnavailable, "ocr_language_data_missing",
		"Language data for this request is not installed on this server.").With("reason", ReasonLangMissing)
}

func engineFailed(msg string) *apperr.Error {
	return apperr.New(http.StatusInternalServerError, "ocr_engine_failed", msg)
}

func imageSideTooLong() *apperr.Error {
	return tooLarge(fmt.Sprintf("A page is longer than %d pixels on one side, which is more than the OCR engine reads.", maxImageSide),
		"image_side_pixels").With("max", maxImageSide)
}

type deadlineKey struct{}

// WithDeadline bounds one request's reading and remembers the figure its refusal reports.
func WithDeadline(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithValue(ctx, deadlineKey{}, d), d)
}

// Checkpoint is the refusal for a request whose client has gone or whose time is up, else nil.
func Checkpoint(ctx context.Context) error { return checkpoint(ctx) }

// checkpoint raises if the client has gone or the time is up. Called at every safe point.
func checkpoint(ctx context.Context) error {
	switch {
	case ctx.Err() == nil:
		return nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		d, _ := ctx.Value(deadlineKey{}).(time.Duration)
		return apperr.New(http.StatusGatewayTimeout, "processing_timeout", "The document took longer to read than this service allows.").
			With("deadline_seconds", d.Seconds())
	default:
		return apperr.ClientDisconnected()
	}
}
