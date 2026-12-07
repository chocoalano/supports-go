package face

import (
	"net/http"

	"github.com/esas/supports-go/internal/apperr"
)

// Error constructors carry the baseline's code, status and details (app/core/errors.py).

var ErrUnavailable = apperr.EngineUnavailable("engine_unavailable")

func EngineUnavailable(msg, reason string) *apperr.Error {
	return apperr.New(http.StatusServiceUnavailable, "engine_unavailable", msg).With("reason", reason)
}

func InvalidUpload(msg string) *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "invalid_upload", msg)
}

func UnsupportedMedia(msg string) *apperr.Error {
	return apperr.New(http.StatusUnsupportedMediaType, "unsupported_media_type", msg)
}

func PayloadTooLarge(msg string) *apperr.Error {
	return apperr.New(http.StatusRequestEntityTooLarge, "payload_too_large", msg)
}

func NoFaceDetected(msg string) *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "no_face_detected", msg)
}

func ReferenceFacesUnusable(msg string) *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "reference_faces_unusable", msg)
}

func VideoDecode(msg string) *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, "video_decode_failed", msg)
}

func ProcessingTimeout(msg string) *apperr.Error {
	return apperr.New(http.StatusGatewayTimeout, "processing_timeout", msg)
}
