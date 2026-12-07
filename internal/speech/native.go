package speech

// The native STT adapter owns the process boundary to fsa-stt-helper: one persistent child
// that loads the model once and answers one request at a time (a JSON header followed by
// float32 samples). The child is its own process group, everything read from it is bounded,
// and a request is never sent again to a helper it may have crashed.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/process"
)

// Reasons a caller may read, with what is said about each (the baseline's words).
var unavailableMessages = map[string]string{
	"engine_not_installed":  "The speech-to-text engine is not installed on this server.",
	"decoder_not_installed": "The audio decoder is not installed on this server.",
	"model_not_provisioned": "The speech-to-text model is not provisioned on this server.",
	"model_not_verified":    "The speech-to-text model on this server could not be verified.",
	"engine_failed_to_load": "The speech-to-text engine could not be started.",
}

func engineUnavailable(reason string) *apperr.Error {
	message, ok := unavailableMessages[reason]
	if !ok {
		message = unavailableMessages["engine_failed_to_load"]
	}
	return apperr.New(http.StatusServiceUnavailable, "speech_engine_unavailable", message).With("reason", reason)
}

const (
	maxReadyLine = 64 << 10
	maxReplyLine = 4 << 20
	startTimeout = 10 * time.Minute
)

// errNotDelivered: the helper was already gone, so it never saw the request.
var errNotDelivered = errors.New("speech: stt worker exited before the request")

type NativeSTT struct {
	cfg    *config.STTSettings
	helper string
	model  string
	vad    string
	slot   chan struct{} // one request at a time; waiting for it honours the context

	load     sync.Mutex // held while a helper starts; Ready never waits for it
	mu       sync.Mutex // guards the fields below, briefly
	worker   *sttWorker
	failed   *apperr.Error
	failedAt time.Time
	closes   int // counts Close calls, so a helper that was starting is not kept
}

type sttWorker struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   *bufio.Reader
	pipe     *os.File // stdout's read end, ours to close
	stderr   *tail
	dead     chan struct{}
	killOnce sync.Once
}

type helperResponse struct {
	ID                  string  `json:"id"`
	Event               string  `json:"event"`
	OK                  bool    `json:"ok"`
	Code                string  `json:"code"`
	Language            string  `json:"language"`
	LanguageProbability float64 `json:"language_probability"`
	Segments            []struct {
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Text  string  `json:"text"`
	} `json:"segments"`
}

// tail keeps the last 4 KiB a child wrote to stderr. The helper never writes audio or text there.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if extra := len(t.buf) - 4096; extra > 0 {
		t.buf = t.buf[extra:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

func NewNativeSTT(cfg *config.STTSettings) *NativeSTT {
	// Absolute, because the helper does not run in this process's working directory.
	abs := func(p string) string {
		if a, err := filepath.Abs(p); err == nil && p != "" {
			return a
		}
		return p
	}
	model := resolveModelDir(cfg)
	vad := cfg.VADModel
	if strings.TrimSpace(vad) == "" {
		vad = filepath.Join(model, "silero_vad_v6.onnx")
	}
	helper := cfg.HelperBinary
	if found, err := exec.LookPath(helper); err == nil {
		helper = abs(found)
	}
	return &NativeSTT{cfg: cfg, helper: helper, model: abs(model), vad: abs(vad), slot: make(chan struct{}, 1)}
}

func resolveModelDir(cfg *config.STTSettings) string {
	if filepath.IsAbs(cfg.Model) {
		return cfg.Model
	}
	root := cfg.ModelRoot
	if root == "" {
		root = "models/stt"
	}
	return filepath.Join(root, cfg.Model)
}

// provisioned is what only configuration and the filesystem can answer: "" or a reason.
func (n *NativeSTT) provisioned(verifyContents bool) (reason, detail string) {
	if n.helper == "" {
		return "engine_not_installed", "no helper configured"
	}
	if _, err := exec.LookPath(n.helper); err != nil {
		return "engine_not_installed", err.Error()
	}
	if reason, detail = checkModel(n.model, n.cfg.ModelRevision, verifyContents); reason != "" {
		return reason, detail
	}
	if st, err := os.Stat(n.vad); err != nil || !st.Mode().IsRegular() {
		return "model_not_provisioned", "no VAD model at " + n.vad
	}
	return "", ""
}

// Ready is the readiness probe: no model is loaded and no file is read.
func (n *NativeSTT) Ready() string {
	n.mu.Lock()
	loaded := n.worker != nil && !n.worker.exited()
	var recent string
	if n.failed != nil && time.Since(n.failedAt) < n.cfg.LoadRetry {
		recent, _ = n.failed.Details["reason"].(string)
	}
	n.mu.Unlock()
	switch {
	case !DecoderAvailable(n.cfg):
		return "decoder_not_installed"
	case loaded:
		return ""
	case recent != "":
		return recent
	case n.cfg.Device == "cuda": // this build has no CUDA backend
		return "device_unavailable"
	}
	reason, _ := n.provisioned(false)
	return reason
}

// WarmUp starts the persistent helper and loads the model once.
func (n *NativeSTT) WarmUp(ctx context.Context) error {
	_, err := n.getWorker(ctx)
	return err
}

// Close stops the persistent helper and is safe to call more than once.
func (n *NativeSTT) Close() {
	n.mu.Lock()
	w := n.worker
	n.worker = nil
	n.closes++
	n.mu.Unlock()
	if w != nil {
		w.kill()
	}
}

// Transcribe decodes the upload and has the helper read it. Errors are *apperr.Error, or the
// context's own.
func (n *NativeSTT) Transcribe(ctx context.Context, audioPath, language string, segments bool) (*Transcript, error) {
	samples, err := ReadAudio(ctx, n.cfg, audioPath)
	if err != nil {
		return nil, err
	}

	select {
	case n.slot <- struct{}{}:
		defer func() { <-n.slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	id := fmt.Sprintf("stt-%d", time.Now().UnixNano())
	header := map[string]any{"id": id, "op": "transcribe", "samples": len(samples), "vad": n.cfg.VADFilter}
	if language != "" {
		header["language"] = language
	}
	payload, err := json.Marshal(header)
	if err != nil {
		return nil, apperr.Internal()
	}
	payload = append(payload, '\n')
	for _, s := range samples {
		payload = binary.LittleEndian.AppendUint32(payload, math.Float32bits(s))
	}

	reply, err := n.callWorker(ctx, id, payload)
	if err != nil {
		return nil, err
	}
	if !reply.OK {
		if reply.Code == "language_not_supported" {
			return nil, unprocessable("language_not_supported",
				"Language '"+language+"' is not supported by the speech engine.").With("language", language)
		}
		slog.Error("STT helper failed a request", "code", reply.Code)
		return nil, apperr.Internal()
	}
	return transcriptFrom(reply, language, segments, float64(len(samples))/SampleRate), nil
}

// transcriptFrom is what app/services/speech does with the engine's answer.
func transcriptFrom(reply helperResponse, language string, segments bool, seconds float64) *Transcript {
	out := &Transcript{Duration: round(seconds, 3)}
	var words []string
	for _, s := range reply.Segments {
		if s.Text != "" {
			words = append(words, s.Text)
		}
		if segments {
			out.Segments = append(out.Segments, Segment{Start: s.Start, End: s.End, Text: s.Text})
		}
	}
	out.Text = strings.Join(words, " ")
	// Nothing asked for and nothing said: the model's "language" is its default, not a detection.
	if language == "" && strings.TrimSpace(out.Text) == "" {
		return out
	}
	if reply.Language != "" {
		out.Language = &reply.Language
	}
	// A given language has no measured probability: say nothing rather than 1.0.
	if language == "" {
		p := round(reply.LanguageProbability, 4)
		out.LanguageP = &p
	}
	return out
}

func (n *NativeSTT) workerArgs() []string {
	return []string{"--model-dir", n.model, "--vad-model", n.vad,
		"--device", n.cfg.Device, "--compute-type", n.cfg.ComputeType,
		"--threads", fmt.Sprint(n.cfg.CPUThreads), "--beam-size", fmt.Sprint(n.cfg.BeamSize),
		"--max-samples", fmt.Sprint(int64(n.cfg.MaxAudioSecond*SampleRate) + 2*SampleRate)}
}

// getWorker returns the running helper, starting one if needed. A load that failed is answered
// from memory for FSA_STT_LOAD_RETRY_SECONDS: a broken deployment under traffic must not read
// the same broken model once per request.
func (n *NativeSTT) getWorker(ctx context.Context) (*sttWorker, error) {
	n.load.Lock()
	defer n.load.Unlock()
	n.mu.Lock()
	old, failed, failedAt, closes := n.worker, n.failed, n.failedAt, n.closes
	if old != nil && !old.exited() {
		n.mu.Unlock()
		return old, nil
	}
	n.worker = nil
	n.mu.Unlock()
	if old != nil {
		old.kill()
	}
	if failed != nil && time.Since(failedAt) < n.cfg.LoadRetry {
		return nil, failed
	}
	w, err := n.startWorker(ctx)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.failed = nil
	if err != nil {
		if e, ok := apperr.As(err); ok {
			n.failed, n.failedAt = e, time.Now()
		}
		return nil, err
	}
	if n.closes != closes {
		w.kill()
		return nil, apperr.Internal()
	}
	n.worker = w
	return w, nil
}

func (n *NativeSTT) startWorker(ctx context.Context) (*sttWorker, error) {
	if reason, detail := n.provisioned(true); reason != "" {
		slog.Error("speech-to-text model cannot be used", "reason", reason, "detail", detail)
		return nil, engineUnavailable(reason)
	}
	failed := func(why string) error {
		slog.Error("speech-to-text engine failed to load", "detail", why)
		return engineUnavailable("engine_failed_to_load")
	}
	cmd := exec.Command(n.helper, n.workerArgs()...)
	cmd.Env = process.SafeEnv("LC_ALL=C")
	cmd.Dir = os.TempDir()
	errTail := &tail{}
	cmd.Stderr = errTail
	cmd.WaitDelay = process.KillWait
	process.Isolate(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, failed("stdin: " + err.Error())
	}
	// An os.Pipe of our own, so Wait does not close the read end under a reader.
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, failed("stdout: " + err.Error())
	}
	cmd.Stdout = pw
	err = cmd.Start()
	pw.Close()
	if err != nil {
		pr.Close()
		return nil, failed("start: " + err.Error())
	}
	w := &sttWorker{cmd: cmd, stdin: stdin, stdout: bufio.NewReaderSize(pr, 64<<10), pipe: pr, stderr: errTail, dead: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(w.dead)
	}()

	timer := time.NewTimer(startTimeout)
	defer timer.Stop()
	type ready struct {
		response helperResponse
		err      error
	}
	ch := make(chan ready, 1)
	go func() {
		r, err := w.readResponse(maxReadyLine)
		ch <- ready{r, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil || r.response.Event != "ready" {
			w.kill()
			return nil, failed(fmt.Sprintf("code=%q err=%v stderr=%q", r.response.Code, r.err, errTail.String()))
		}
		return w, nil
	case <-ctx.Done():
		w.kill()
		return nil, ctx.Err()
	case <-timer.C:
		w.kill()
		return nil, failed("start timed out")
	}
}

// readResponse reads one JSON line of at most limit bytes.
func (w *sttWorker) readResponse(limit int) (helperResponse, error) {
	var line []byte
	for {
		chunk, err := w.stdout.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > limit {
			return helperResponse{}, errors.New("helper line too long")
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return helperResponse{}, err
		}
		var r helperResponse
		err = json.Unmarshal(bytes.TrimSpace(line), &r)
		return r, err
	}
}

func (n *NativeSTT) callWorker(ctx context.Context, id string, payload []byte) (helperResponse, error) {
	for attempt := 0; ; attempt++ {
		w, err := n.getWorker(ctx)
		if err != nil {
			return helperResponse{}, err
		}
		reply, err := w.call(ctx, id, payload)
		if err == nil {
			return reply, nil
		}
		n.mu.Lock()
		if n.worker == w {
			n.worker = nil
		}
		n.mu.Unlock()
		w.kill()
		switch {
		case ctx.Err() != nil:
			return helperResponse{}, ctx.Err()
		case errors.Is(err, errNotDelivered) && attempt == 0:
			continue // it was gone before this request: a fresh one may answer
		}
		slog.Error("STT helper died or broke protocol during a request", "detail", err.Error(), "stderr", w.stderr.String())
		return helperResponse{}, apperr.Internal()
	}
}

func (w *sttWorker) exited() bool {
	select {
	case <-w.dead:
		return true
	default:
		return false
	}
}

func (w *sttWorker) kill() {
	w.killOnce.Do(func() {
		_ = w.stdin.Close()
		process.KillGroup(w.cmd)
		select {
		case <-w.dead:
		case <-time.After(process.KillWait):
		}
		_ = w.pipe.Close()
	})
}

// call sends one request and reads its answer. The caller holds the request slot, and kills the
// worker on any error: after one, the stream cannot be trusted.
func (w *sttWorker) call(ctx context.Context, id string, payload []byte) (helperResponse, error) {
	if w.exited() {
		return helperResponse{}, errNotDelivered
	}
	type result struct {
		response helperResponse
		err      error
	}
	done := make(chan result, 1)
	go func() {
		if sent, err := w.stdin.Write(payload); err != nil {
			if sent == 0 {
				err = errNotDelivered
			}
			done <- result{err: err}
			return
		}
		r, err := w.readResponse(maxReplyLine)
		if err == nil && r.ID != id {
			err = errors.New("answer to another request")
		}
		done <- result{r, err}
	}()
	select {
	case r := <-done:
		return r.response, r.err
	case <-ctx.Done():
		w.kill() // the model call cannot be interrupted; the process can
		return helperResponse{}, ctx.Err()
	}
}
