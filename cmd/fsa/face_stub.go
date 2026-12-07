//go:build !opencv

package main

import (
	"log/slog"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
)

// Built without -tags opencv: Face stays honest and answers engine_unavailable.
func newFace(cfg *config.Settings, log *slog.Logger) (face.Engine, face.Sampler) {
	if cfg.Role.Serves(config.RoleFace) {
		log.Error("this binary was built without the opencv tag; face requests will be refused with 503")
	}
	return face.Unavailable{}, nil
}
