// Package apperr defines the typed domain error that maps to the stable
// public error envelope {"error":{"code","message","details"}}.
package apperr

import (
	"errors"
	"net/http"
	"strconv"
)

type Error struct {
	Code    string
	Status  int
	Message string
	Details map[string]any
	Headers map[string]string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func New(status int, code, message string) *Error {
	return &Error{Code: code, Status: status, Message: message, Details: map[string]any{}}
}

func (e *Error) With(key string, v any) *Error {
	c := *e
	c.Details = map[string]any{}
	for k, val := range e.Details {
		c.Details[k] = val
	}
	c.Details[key] = v
	return &c
}

func (e *Error) WithRetryAfter(seconds int) *Error {
	c := *e
	c.Headers = map[string]string{}
	for k, v := range e.Headers {
		c.Headers[k] = v
	}
	c.Headers["Retry-After"] = strconv.Itoa(seconds)
	return &c
}

// As extracts an *Error from err, if any.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Constructors for the stable codes listed in docs/SCHEMA.md section 4.

// Messages and codes below are the Python baseline's (app/api/security.py, throttle.py,
// core/concurrency.py), verified against contract/openapi-python-all.json.

func Unauthorized() *Error {
	return New(http.StatusUnauthorized, "unauthorized", "That API key is not recognised.")
}

func MissingKey() *Error {
	return New(http.StatusUnauthorized, "unauthorized", "Missing X-API-Key header.")
}

// APIKeysNotConfigured: no usable key and debug off.
func APIKeysNotConfigured() *Error {
	return New(http.StatusServiceUnavailable, "api_keys_not_configured",
		"This service has no usable API keys configured and will not serve requests. Set FSA_API_KEYS.")
}

func RateLimited(retryAfter int, limit int) *Error {
	return New(http.StatusTooManyRequests, "rate_limited", "Too many requests. Try again in "+strconv.Itoa(retryAfter)+"s.").
		With("retry_after_seconds", retryAfter).With("limit", limit).WithRetryAfter(retryAfter)
}

func Busy(retryAfter int) *Error {
	return New(http.StatusServiceUnavailable, "busy", "The service is busy; try again shortly.").
		With("retry_after_seconds", retryAfter).WithRetryAfter(retryAfter)
}

func PayloadTooLarge(limit string) *Error {
	return New(http.StatusRequestEntityTooLarge, "payload_too_large", "The upload is larger than this service accepts.").With("limit", limit)
}

func InvalidRequest(msg string) *Error {
	return New(http.StatusUnprocessableEntity, "invalid_request", msg)
}

func ClientDisconnected() *Error {
	return New(499, "client_disconnected", "The client disconnected before the answer was ready.")
}

func EngineUnavailable(code string) *Error {
	return New(http.StatusServiceUnavailable, code, "Engine is not available.")
}

func NotFound() *Error {
	return New(http.StatusNotFound, "not_found", "Route not found.")
}

func MethodNotAllowed() *Error {
	return New(http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.")
}

func Internal() *Error {
	return New(http.StatusInternalServerError, "internal_error", "Internal server error.")
}

// PayloadTooLargeFor is a 413 with a caller-facing message (a single upload over its own limit).
func PayloadTooLargeFor(msg string) *Error {
	return New(http.StatusRequestEntityTooLarge, "payload_too_large", msg)
}
