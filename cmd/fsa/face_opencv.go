//go:build opencv

package main

import (
	"log/slog"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/face/opencv"
)

func newFace(cfg *config.Settings, log *slog.Logger) (face.Engine, face.Sampler) {
	eng := opencv.New(&cfg.Face)
	if p := eng.Problems(); len(p) > 0 {
		log.Error("face engine cannot load; face requests will be refused with 503", "problems", p)
	} else if err := eng.Load(); err != nil {
		log.Error("face engine failed to load", "err", err)
	}
	return eng, opencv.NewSampler(&cfg.Face)
}
