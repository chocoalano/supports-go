package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/process"
)

var (
	ErrTTSNotReady = errors.New("speech: tts provider is not ready")
	ErrTTSProvider = errors.New("speech: tts provider failed")
	ErrTTSTimeout  = errors.New("speech: tts provider timed out")
	ErrTTSTooLarge = errors.New("speech: tts provider produced too much audio")
)

// TTSProvider is deliberately provider-neutral.  The HTTP implementation is
// suitable for a locally supervised Edge gateway or another authorized provider;
// the command implementation supports an offline native provider without
// smuggling Python into the production binary.
type TTSProvider interface {
	TextToSpeech
}

type HTTPTTS struct {
	cfg    *config.TTSSettings
	client *http.Client
}

func NewHTTPTTS(cfg *config.TTSSettings) *HTTPTTS {
	return &HTTPTTS{cfg: cfg, client: &http.Client{Timeout: cfg.Timeout}}
}

func (p *HTTPTTS) Ready() string {
	if strings.TrimSpace(p.cfg.Endpoint) == "" {
		return "provider_not_configured"
	}
	return ""
}

func (p *HTTPTTS) Synthesize(ctx context.Context, text, voice, rate, volume string) (io.Reader, error) {
	if reason := p.Ready(); reason != "" {
		return nil, fmt.Errorf("%w: %s", ErrTTSNotReady, reason)
	}
	body, _ := json.Marshal(map[string]string{"text": text, "voice": voice, "rate": rate, "volume": volume})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, ErrTTSProvider
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %w", ErrTTSTimeout, err)
		}
		return nil, ErrTTSProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, ErrTTSProvider
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, p.cfg.MaxOutput+1))
	if err != nil {
		return nil, ErrTTSProvider
	}
	if int64(len(b)) > p.cfg.MaxOutput {
		return nil, ErrTTSTooLarge
	}
	return bytes.NewReader(b), nil
}

// CommandTTS uses a documented, provider-independent helper contract: the
// helper reads one JSON request from stdin and writes an MP3 to stdout.  This
// is useful for Piper/native Edge bridges and keeps process isolation identical
// to FFmpeg/Tesseract/STT. It is never used as a silent/fake fallback.
type CommandTTS struct{ cfg *config.TTSSettings }

func NewCommandTTS(cfg *config.TTSSettings) *CommandTTS { return &CommandTTS{cfg: cfg} }

func (p *CommandTTS) Ready() string {
	if strings.TrimSpace(p.cfg.Command) == "" {
		return "provider_not_configured"
	}
	if _, err := exec.LookPath(p.cfg.Command); err != nil {
		return "engine_not_installed"
	}
	return ""
}

func (p *CommandTTS) Synthesize(ctx context.Context, text, voice, rate, volume string) (io.Reader, error) {
	if reason := p.Ready(); reason != "" {
		return nil, fmt.Errorf("%w: %s", ErrTTSNotReady, reason)
	}
	in, _ := json.Marshal(map[string]string{"text": text, "voice": voice, "rate": rate, "volume": volume})
	command, err := exec.LookPath(p.cfg.Command)
	if err == nil {
		command, err = filepath.Abs(command) // it runs elsewhere
	}
	if err != nil {
		return nil, ErrTTSProvider
	}
	dir, err := os.MkdirTemp("", "fsa-tts-")
	if err != nil {
		return nil, ErrTTSProvider
	}
	defer os.RemoveAll(dir)
	res, err := process.Run(ctx, process.Spec{Path: command, Dir: dir, Env: process.SafeEnv("LC_ALL=C"), Stdin: append(in, '\n'), Timeout: p.cfg.Timeout, MaxOutput: p.cfg.MaxOutput})
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w: %w", ErrTTSTimeout, err)
	}
	if errors.Is(err, process.ErrOutputLimit) {
		return nil, ErrTTSTooLarge
	}
	if err != nil || res.ExitCode != 0 {
		return nil, ErrTTSProvider
	}
	return bytes.NewReader(res.Stdout), nil
}

func ttsDeadline(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return 30 * time.Second
	}
	return timeout
}

// LooksLikeMP3 verifies that audio begins with an ID3 header or an MPEG frame sync word.
func LooksLikeMP3(b []byte) bool {
	if len(b) >= 3 && b[0] == 'I' && b[1] == 'D' && b[2] == '3' {
		return true
	}
	return len(b) >= 2 && b[0] == 0xFF && (b[1]&0xE0) == 0xE0
}

// TTSRateRange reports the signed percentage bounds accepted for speaking rate.
// The offline VITS provider supports -50%..+100% (speed 0.5x..2.0x) natively via
// duration scaling without pitch distortion; Edge and external providers keep -100..+100.
func TTSRateRange(provider string) (int, int) {
	if provider == "offline" {
		return -50, 100
	}
	return -100, 100
}

// TTSVolumeRange reports the signed percentage bounds accepted for volume.
func TTSVolumeRange(provider string) (int, int) {
	return -100, 100
}

// ParseProsodyPercent parses "+10%" / "-25%" and validates it lies within [minVal, maxVal]. As
// the baseline: a sign, one to three decimal digits of any script, and a percent sign.
func ParseProsodyPercent(raw string, minVal, maxVal int) (int, bool) {
	r := []rune(raw)
	if len(r) < 3 || len(r) > 5 || r[len(r)-1] != '%' || (r[0] != '+' && r[0] != '-') {
		return 0, false
	}
	n := 0
	for _, c := range r[1 : len(r)-1] {
		d, ok := digitValue(c)
		if !ok {
			return 0, false
		}
		n = n*10 + d
	}
	if r[0] == '-' {
		n = -n
	}
	if n < minVal || n > maxVal {
		return 0, false
	}
	return n, true
}

// digitValue reads a Unicode decimal digit: each range of the table holds whole runs of 0..9.
func digitValue(c rune) (int, bool) {
	for _, r := range unicode.Digit.R16 {
		if c >= rune(r.Lo) && c <= rune(r.Hi) {
			return int(c-rune(r.Lo)) % 10, true
		}
	}
	for _, r := range unicode.Digit.R32 {
		if c >= rune(r.Lo) && c <= rune(r.Hi) {
			return int(c-rune(r.Lo)) % 10, true
		}
	}
	return 0, false
}
