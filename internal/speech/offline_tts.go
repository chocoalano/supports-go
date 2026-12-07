package speech

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/process"
)

// OfflineTTS synthesizes speech offline using the native C++ helper (fsa-tts-helper,
// backed by Apache-2.0 sherpa-onnx v2.x) plus FFmpeg for volume adjustment and MP3
// encoding. Zero Python is used at runtime. The default voices are Supertonic 3
// (OpenRAIL-M model); Piper VITS voices remain available when configured explicitly.
//
// Each synthesis call runs in isolated child processes through internal/process so
// timeouts, client disconnects, and output caps kill and reap the entire child
// process group deterministically.
type OfflineTTS struct {
	cfg      *config.TTSSettings
	command  string
	ffmpeg   string
	modelDir string

	mu         sync.Mutex
	sumsLoaded bool
	sumsMod    time.Time
	sums       map[string]string
	verified   map[string]fileStamp
}

type fileStamp struct {
	size    int64
	modTime time.Time
}

func NewOfflineTTS(cfg *config.TTSSettings) *OfflineTTS {
	p := &OfflineTTS{
		cfg:      cfg,
		verified: map[string]fileStamp{},
	}
	if cfg != nil {
		p.command = strings.TrimSpace(cfg.OfflineCommand)
		if p.command == "" {
			p.command = "fsa-tts-helper"
		}
		p.ffmpeg = strings.TrimSpace(cfg.FFmpegBinary)
		if p.ffmpeg == "" {
			p.ffmpeg = "ffmpeg"
		}
		p.modelDir = strings.TrimSpace(cfg.OfflineModelDir)
		if p.modelDir == "" {
			p.modelDir = "models/tts"
		}
	}
	return p
}

// Ready reports a machine-readable readiness code (or "" when ready).
// It inspects configuration, executable availability, required model files, and
// pinned SHA256SUMS without loading ONNX models into RAM.
func (p *OfflineTTS) Ready() string {
	if p.cfg == nil || p.cfg.Provider != "offline" {
		return "provider_not_configured"
	}
	if p.command == "" {
		return "engine_not_installed"
	}
	if _, err := exec.LookPath(p.command); err != nil {
		return "engine_not_installed"
	}
	if p.ffmpeg == "" {
		return "ffmpeg_not_installed"
	}
	if _, err := exec.LookPath(p.ffmpeg); err != nil {
		return "ffmpeg_not_installed"
	}
	st, err := os.Stat(p.modelDir)
	if err != nil || !st.IsDir() {
		return "model_not_provisioned"
	}
	if len(p.cfg.Aliases) == 0 {
		return "voice_not_configured"
	}
	seen := map[string]bool{}
	for _, alias := range p.cfg.Aliases {
		voice := resolveOfflineVoice(alias.ProviderVoice)
		if !validOfflineVoice(voice) {
			return "voice_not_configured"
		}
		if seen[voice] {
			continue
		}
		seen[voice] = true
		if reason := p.checkVoiceFiles(voice); reason != "" {
			return reason
		}
	}
	return ""
}

func (p *OfflineTTS) requiredFiles(voice string) []string {
	if strings.HasPrefix(voice, supertonicPrefix) {
		files := []string{"duration_predictor.int8.onnx", "text_encoder.int8.onnx",
			"vector_estimator.int8.onnx", "vocoder.int8.onnx", "tts.json", "unicode_indexer.bin", "voice.bin"}
		for i := range files {
			files[i] = "supertonic-3/" + files[i]
		}
		return files
	}
	required := []string{
		filepath.ToSlash(filepath.Join(voice, voice+".onnx")),
		filepath.ToSlash(filepath.Join(voice, "tokens.txt")),
	}
	if !isIndonesianVoice(voice) {
		voiceLex := filepath.ToSlash(filepath.Join(voice, "lexicon.txt"))
		if isRegularFile(filepath.Join(p.modelDir, filepath.FromSlash(voiceLex))) {
			required = append(required, voiceLex)
		} else {
			required = append(required, "lexicon-en-us.txt")
		}
	}
	return required
}

func (p *OfflineTTS) checkVoiceFiles(voice string) string {
	if strings.HasPrefix(voice, supertonicPrefix) && !supertonicVoiceRE.MatchString(voice) {
		return "voice_not_configured"
	}
	required := p.requiredFiles(voice)
	for _, rel := range required {
		full := filepath.Join(p.modelDir, filepath.FromSlash(rel))
		if !isRegularFile(full) {
			return "model_not_provisioned"
		}
	}
	if err := p.verifyPinnedChecksums(required); err != nil {
		return "model_not_verified"
	}
	return ""
}

func (p *OfflineTTS) verifyPinnedChecksums(relPaths []string) error {
	sumsPath := filepath.Join(p.modelDir, "SHA256SUMS")
	st, err := os.Stat(sumsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.sumsLoaded || !p.sumsMod.Equal(st.ModTime()) {
		sums, err := parseSHA256Sums(sumsPath)
		if err != nil {
			return err
		}
		p.sums = sums
		p.sumsMod = st.ModTime()
		p.sumsLoaded = true
		p.verified = map[string]fileStamp{}
	}
	for _, rel := range relPaths {
		want, ok := p.sums[rel]
		if !ok {
			continue
		}
		full := filepath.Join(p.modelDir, filepath.FromSlash(rel))
		fst, err := os.Stat(full)
		if err != nil || !fst.Mode().IsRegular() {
			return fmt.Errorf("missing %s", rel)
		}
		stamp := fileStamp{size: fst.Size(), modTime: fst.ModTime()}
		if prev, ok := p.verified[rel]; ok && prev == stamp {
			continue
		}
		got, err := fileSHA256(full)
		if err != nil {
			return err
		}
		if !strings.EqualFold(got, want) {
			return fmt.Errorf("checksum mismatch for %s", rel)
		}
		p.verified[rel] = stamp
	}
	return nil
}

func (p *OfflineTTS) Synthesize(ctx context.Context, text, providerVoice, rate, volume string) (io.Reader, error) {
	if reason := p.Ready(); reason != "" {
		return nil, fmt.Errorf("%w: %s", ErrTTSNotReady, reason)
	}
	voice := resolveOfflineVoice(providerVoice)
	if !validOfflineVoice(voice) {
		return nil, fmt.Errorf("%w: voice_not_configured", ErrTTSProvider)
	}
	if reason := p.checkVoiceFiles(voice); reason != "" {
		return nil, fmt.Errorf("%w: %s", ErrTTSNotReady, reason)
	}
	rateMin, rateMax := TTSRateRange("offline")
	ratePct, ok := ParseProsodyPercent(rate, rateMin, rateMax)
	if !ok {
		return nil, fmt.Errorf("%w: invalid rate", ErrTTSProvider)
	}
	volMin, volMax := TTSVolumeRange("offline")
	volPct, ok := ParseProsodyPercent(volume, volMin, volMax)
	if !ok {
		return nil, fmt.Errorf("%w: invalid volume", ErrTTSProvider)
	}

	speed := 1.0 + float64(ratePct)/100.0
	if speed < 0.5 {
		speed = 0.5
	}
	if speed > 2.0 {
		speed = 2.0
	}

	timeout := ttsDeadline(p.cfg.Timeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxMP3 := p.cfg.MaxOutput
	if maxMP3 <= 0 {
		maxMP3 = 10 << 20
	}
	maxWAV := maxMP3 * 12
	if maxWAV < 32<<20 {
		maxWAV = 32 << 20
	}
	if maxWAV > 128<<20 {
		maxWAV = 128 << 20
	}

	supertonic := strings.HasPrefix(voice, supertonicPrefix)
	if supertonic && strings.HasSuffix(voice, "-id") {
		text = spokenIndonesian(text)
	}

	reqBody, err := json.Marshal(map[string]any{
		"text":  text,
		"voice": voice,
		"speed": speed,
	})
	if err != nil {
		return nil, ErrTTSProvider
	}
	reqBody = append(reqBody, '\n')

	args := []string{"--model-dir", p.modelDir}
	if p.cfg.OfflineThreads > 0 {
		args = append(args, "--threads", fmt.Sprint(p.cfg.OfflineThreads))
	}

	wavRes, err := process.Run(ctx, process.Spec{
		Path:      p.command,
		Args:      args,
		Env:       process.SafeEnv("LC_ALL=C"),
		Stdin:     reqBody,
		MaxOutput: maxWAV,
	})
	if err != nil {
		return nil, classifyProcessError(err)
	}
	if wavRes.ExitCode != 0 || !looksLikeWAV(wavRes.Stdout) {
		return nil, ErrTTSProvider
	}

	ffArgs := []string{
		"-nostdin", "-v", "error",
		"-f", "wav", "-i", "pipe:0",
		"-vn", "-sn", "-dn",
	}
	if volPct != 0 {
		gain := 1.0 + float64(volPct)/100.0
		if gain < 0 {
			gain = 0
		}
		ffArgs = append(ffArgs, "-af", fmt.Sprintf("volume=%.4f", gain))
	}
	bitrate := "64k"
	if supertonic {
		// The format the baseline's Edge provider returns: 24 kHz mono, 48 kbit/s.
		ffArgs = append(ffArgs, "-ar", "24000")
		bitrate = "48k"
	}
	ffArgs = append(ffArgs,
		"-c:a", "libmp3lame",
		"-b:a", bitrate,
		"-ac", "1",
		"-f", "mp3", "pipe:1",
	)

	mp3Res, err := process.Run(ctx, process.Spec{
		Path:      p.ffmpeg,
		Args:      ffArgs,
		Env:       process.SafeEnv("LC_ALL=C"),
		Stdin:     wavRes.Stdout,
		MaxOutput: maxMP3 + 1,
	})
	if err != nil {
		return nil, classifyProcessError(err)
	}
	if mp3Res.ExitCode != 0 || len(mp3Res.Stdout) == 0 || int64(len(mp3Res.Stdout)) > maxMP3 || !LooksLikeMP3(mp3Res.Stdout) {
		return nil, ErrTTSProvider
	}
	return bytes.NewReader(mp3Res.Stdout), nil
}

func classifyProcessError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrTTSTimeout, err)
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return ErrTTSProvider
}

func validOfflineVoice(v string) bool {
	if v == "" || len(v) > 128 || strings.Contains(v, "..") {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '/' || c == '\\' || c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

const supertonicPrefix = "supertonic-"

// supertonic-<f|m><1..5>-<language>, e.g. supertonic-m1-id.
var supertonicVoiceRE = regexp.MustCompile(`^supertonic-[fm][1-5]-[a-z]{2}$`)

// edgeVoiceStandIns lets a deployment that moves from the edge provider keep its
// FSA_TTS_VOICE_ALIASES: the baseline's two voices map to a voice of the same gender.
var edgeVoiceStandIns = map[string]string{
	"id-ID-ArdiNeural":  "supertonic-m1-id",
	"id-ID-GadisNeural": "supertonic-f3-id",
}

func resolveOfflineVoice(name string) string {
	name = strings.TrimSpace(name)
	if v, ok := edgeVoiceStandIns[name]; ok {
		return v
	}
	return name
}

func isIndonesianVoice(v string) bool {
	return strings.HasPrefix(v, "id_") || strings.HasPrefix(v, "id-")
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func looksLikeWAV(b []byte) bool {
	return len(b) >= 44 &&
		b[0] == 'R' && b[1] == 'I' && b[2] == 'F' && b[3] == 'F' &&
		b[8] == 'W' && b[9] == 'A' && b[10] == 'V' && b[11] == 'E'
}

func parseSHA256Sums(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || len(fields[0]) != 64 {
			return nil, fmt.Errorf("malformed SHA256SUMS line")
		}
		rel := strings.TrimPrefix(fields[1], "*")
		out[filepath.ToSlash(rel)] = strings.ToLower(fields[0])
	}
	return out, sc.Err()
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
