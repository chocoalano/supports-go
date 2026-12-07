// Command fsa is the single binary for all runtime roles. Production runs one process per role.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/httpapi"
	"github.com/esas/supports-go/internal/liveness"
	"github.com/esas/supports-go/internal/observability"
	"github.com/esas/supports-go/internal/ocr"
	"github.com/esas/supports-go/internal/speech"
	"github.com/esas/supports-go/internal/version"
)

func main() {
	role := flag.String("role", "", "runtime role: face|speech|ocr|all (overrides FSA_RUNTIME_ROLE)")
	showVersion := flag.Bool("version", false, "print version and exit")
	showManifest := flag.Bool("build-manifest", false, "print build manifest and exit")
	writeSTTManifest := flag.String("write-stt-manifest", "", "write model_manifest.json for an STT model directory you trust, and exit")
	sttRepository := flag.String("stt-repository", "", "with --write-stt-manifest: where the model came from")
	sttRevision := flag.String("stt-revision", "", "with --write-stt-manifest: its commit, if known")
	flag.Parse()

	if *writeSTTManifest != "" {
		dir := filepath.Clean(*writeSTTManifest)
		if err := speech.WriteModelManifest(dir, filepath.Base(dir), *sttRepository, *sttRevision); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("wrote", filepath.Join(dir, speech.ManifestFile))
		return
	}
	if *showVersion {
		fmt.Printf("fsa %s (commit %s, built %s)\n", version.Version, version.Commit, version.Date)
		return
	}
	if *showManifest {
		b, _ := json.MarshalIndent(version.Current(buildTags(), compiledFaceTag, nativeLibraries()), "", "  ")
		fmt.Println(string(b))
		return
	}
	cfg, err := config.Load(*role)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	disableCoreDumps()
	log := observability.NewLogger(cfg.LogLevel)
	for _, weakness := range cfg.Weaknesses() {
		log.Warn(weakness)
	}
	if n := httpapi.SweepStaleUploads("", ocr.StaleWorkdirAge); n > 0 {
		log.Warn("removed uploads a dead process left behind", "count", n)
	}
	if cfg.Debug {
		log.Warn("FSA_DEBUG=true: development mode, do not use in production")
	}
	if len(cfg.APIKeys) == 0 && !cfg.Debug {
		log.Error("FSA_API_KEYS is not set: every guarded request will be refused with 503 until it is")
	}
	if len(cfg.MalformedKeys) > 0 { // positions only, never values
		log.Error("FSA_API_KEYS has entries with no usable key, which are ignored", "entries", cfg.MalformedKeys)
	}
	if cfg.Role.Serves(config.RoleFace) && !cfg.Liveness.SecretSet {
		log.Warn("FSA_CHALLENGE_SECRET is not set; challenge tokens will not verify across restarts or workers")
	}
	if over := config.OCRProfileOverrides(os.LookupEnv); len(over) > 0 && cfg.Role.Serves(config.RoleOCR) {
		log.Warn("FSA_OCR_PROFILE=low_resource is on but explicit settings override it", "settings", over)
	}

	var ocrEngine ocr.Engine = ocr.Unavailable{}
	if cfg.Role.Serves(config.RoleOCR) && cfg.OCR.Enabled {
		if n := ocr.SweepStaleWorkdirs(cfg.OCR.TempDir, ocr.StaleWorkdirAge); n > 0 {
			log.Warn("removed OCR working directories a dead process left behind", "count", n)
		}
		eng := ocr.NewTesseract(&cfg.OCR)
		ocrEngine = eng
		if rd := eng.Ready(context.Background()); !rd.Ready {
			log.Error("OCR is enabled but cannot read documents; requests will be refused with 503", "reason", rd.Reason)
		} else if rd.Reason != "" {
			log.Warn("OCR reads documents, but not as configured", "reason", rd.Reason)
		}
	}

	faceEngine, sampler := newFace(cfg, log)
	var stt speech.SpeechToText
	var nativeSTT *speech.NativeSTT
	if cfg.Role.Serves(config.RoleSpeech) && cfg.STT.Enabled {
		nativeSTT = speech.NewNativeSTT(&cfg.STT)
		stt = nativeSTT
		if note := speech.CheckDecoder(context.Background(), &cfg.STT); note != "" {
			log.Warn("STT audio decoder differs from the verified FFmpeg", "detail", note)
		}
		if reason := stt.Ready(); reason != "" {
			log.Error("STT is enabled but cannot transcribe", "reason", reason)
		} else if cfg.STT.WarmUp {
			if err := nativeSTT.WarmUp(context.Background()); err != nil {
				log.Error("STT warm-up failed", "reason", err)
			}
		}
	}
	if nativeSTT != nil {
		defer nativeSTT.Close()
	}
	var tts speech.TextToSpeech
	if cfg.Role.Serves(config.RoleSpeech) && cfg.TTS.Enabled {
		switch cfg.TTS.Provider {
		case "edge":
			tts = speech.NewEdgeTTS(&cfg.TTS)
		case "offline":
			tts = speech.NewOfflineTTS(&cfg.TTS)
		case "command":
			tts = speech.NewCommandTTS(&cfg.TTS)
		case "http":
			tts = speech.NewHTTPTTS(&cfg.TTS)
		}
		if tts != nil {
			if reason := tts.Ready(); reason != "" {
				log.Error("TTS is enabled but cannot synthesize", "reason", reason)
			}
		}
	}
	challenges, err := liveness.NewService(string(cfg.Liveness.Secret), cfg.Liveness.TTL, cfg.Liveness.ActionCount, cfg.Liveness.Actions)
	if err != nil {
		log.Error("challenge service", "err", err)
		os.Exit(2)
	}
	challenges.Harden(cfg.Liveness.SingleUse, cfg.Liveness.MinActionCount)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           httpapi.New(httpapi.Deps{Settings: cfg, Log: log, Face: faceEngine, Sampler: sampler, Challenges: challenges, OCR: ocrEngine, STT: stt, TTS: tts}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second, // the whole upload; does not limit the work after it
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		// A backstop only: each response sets its own, much shorter, deadline when it is written.
		// Non-zero so that net/http renews it for every request on a kept-alive connection.
		WriteTimeout: 30 * time.Minute,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", cfg.ListenAddr, "role", cfg.Role, "version", version.Version)

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		log.Info("shutting down", "timeout", cfg.ShutdownTimeout)
		sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil {
			log.Error("shutdown", "err", err)
			os.Exit(1)
		}
	}
}
