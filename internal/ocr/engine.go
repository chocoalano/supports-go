// Package ocr: raw OCR boundary. Tesseract and PDFium run as child processes (internal/process).
package ocr

import "context"

// Readiness mirrors the baseline's EngineReadiness: Ready with a Reason means "reads documents,
// but not as configured" (degraded); not Ready always has a stable code, never a path or raw
// library message.
type Readiness struct {
	Ready  bool
	Reason string
}

type Engine interface {
	Name() string
	Version(ctx context.Context) string
	Ready(ctx context.Context) Readiness
}

type Unavailable struct{}

func (Unavailable) Name() string                    { return "tesseract" }
func (Unavailable) Version(context.Context) string  { return "" }
func (Unavailable) Ready(context.Context) Readiness { return Readiness{Reason: "engine_not_installed"} }
