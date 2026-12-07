package speech

// Audio uploads: deciding whether they are audio at all, and decoding them. The port of
// app/services/speech/audio.py - same layers, same refusals, same words - with FFmpeg's own
// programs as child processes in place of PyAV.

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
	"regexp"
	"strconv"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/process"
)

// signatures, in the order they are tried. An early rejection, not a verdict.
var signatures = []struct {
	name    string
	matches func([]byte) bool
}{
	{"wav", func(h []byte) bool {
		return len(h) >= 12 && string(h[:4]) == "RIFF" && string(h[8:12]) == "WAVE"
	}},
	{"flac", func(h []byte) bool { return bytes.HasPrefix(h, []byte("fLaC")) }},
	{"ogg", func(h []byte) bool { return bytes.HasPrefix(h, []byte("OggS")) }},
	{"webm", func(h []byte) bool { return bytes.HasPrefix(h, []byte{0x1a, 0x45, 0xdf, 0xa3}) }},
	{"mp4", func(h []byte) bool { return len(h) >= 8 && string(h[4:8]) == "ftyp" }},
	{"mp3", func(h []byte) bool { return bytes.HasPrefix(h, []byte("ID3")) }},
	{"aac", func(h []byte) bool { return len(h) >= 2 && h[0] == 0xFF && h[1]&0xF6 == 0xF0 }},
	{"mp3", func(h []byte) bool { return len(h) >= 2 && h[0] == 0xFF && h[1]&0xE0 == 0xE0 }},
}

// SupportedContainers is what /speech/capabilities reports: the signature table's names.
func SupportedContainers() []string {
	return []string{"wav", "flac", "ogg", "webm", "mp4", "mp3", "aac"}
}

// audioDemuxers maps the demuxers a file may be read with (ffprobe's format_name) to the name
// FFmpeg takes after -f. None of them follows a reference out of the file.
var audioDemuxers = map[string]string{
	"wav": "wav", "mp3": "mp3", "aac": "aac", "ogg": "ogg", "flac": "flac",
	"matroska,webm": "matroska", "mov,mp4,m4a,3gp,3g2,mj2": "mov",
}

// estimatedDuration: demuxers whose declared length can be a guess, so it refuses nothing.
var estimatedDuration = map[string]bool{"mp3": true, "aac": true}

func containerFamily(head []byte) string {
	for _, s := range signatures {
		if s.matches(head) {
			return s.name
		}
	}
	return ""
}

func unprocessable(code, message string) *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, code, message)
}

func tooLong(seconds, max float64, measured string) *apperr.Error {
	return unprocessable("audio_too_long",
		"Audio is longer than the maximum of "+strconv.FormatFloat(max, 'g', 6, 64)+" seconds.").
		With("max_seconds", max).With("duration_seconds", round(seconds, 3)).With("measured", measured)
}

// round is Python's round(x, digits): the correctly rounded decimal of the binary value.
func round(x float64, digits int) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', digits, 64), 64)
	return v
}

type probeResult struct {
	Format struct {
		Name     string `json:"format_name"`
		Duration string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		Type     string `json:"codec_type"`
		Codec    string `json:"codec_name"`
		Duration string `json:"duration"`
	} `json:"streams"`
}

// DecoderAvailable reports whether the FFmpeg programs the decode needs are there.
func DecoderAvailable(cfg *config.STTSettings) bool {
	for _, bin := range []string{cfg.FFmpegBinary, cfg.FFprobeBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			return false
		}
	}
	return true
}

// ReadAudio validates an uploaded file and decodes it to mono 16 kHz float32 samples, or
// returns the *apperr.Error that says why not. Bounded in time, output and - through the
// length cap - memory. A context error is returned as it is.
func ReadAudio(ctx context.Context, cfg *config.STTSettings, path string) ([]float32, error) {
	head := make([]byte, 64)
	f, err := os.Open(path)
	if err != nil {
		return nil, apperr.Internal()
	}
	n, _ := io.ReadFull(f, head)
	f.Close()
	family := containerFamily(head[:n])
	if family == "" {
		return nil, unprocessable("invalid_upload", "Audio is not a recognisable audio file.").
			With("supported_containers", SupportedContainers())
	}
	if !DecoderAvailable(cfg) {
		return nil, engineUnavailable("decoder_not_installed")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, apperr.Internal()
	}
	// "file:" and the whitelist: a local file may only ever read local files.
	input := "file:" + abs
	unreadable := unprocessable("audio_decode_failed", "The audio could not be read.").With("container", family)

	res, err := process.Run(ctx, process.Spec{
		Path: cfg.FFprobeBinary,
		Args: []string{"-v", "error", "-protocol_whitelist", "file", "-of", "json",
			"-show_entries", "format=format_name,duration:stream=codec_type,codec_name,duration", input},
		Timeout: cfg.DecodeTimeout, MaxOutput: 1 << 20, Dir: os.TempDir(),
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, unreadable
	}
	var probe probeResult
	if res.ExitCode != 0 || json.Unmarshal(res.Stdout, &probe) != nil {
		return nil, unreadable
	}
	demuxer, ok := audioDemuxers[probe.Format.Name]
	if !ok {
		return nil, unprocessable("audio_decode_failed", "The file is not an audio container.").
			With("supported_containers", SupportedContainers())
	}
	stream := -1
	for i, s := range probe.Streams {
		if s.Type == "audio" {
			stream = i
			break
		}
	}
	if stream < 0 {
		return nil, unprocessable("no_audio_stream", "The file contains no audio stream.")
	}
	if c := probe.Streams[stream].Codec; c == "" || c == "none" || c == "unknown" {
		return nil, unprocessable("audio_decode_failed", "The audio uses a codec this server cannot decode.").
			With("container", family).With("reason", "codec_not_supported")
	}
	// The cheap refusal. Metadata is only trusted to say no early, never to say yes.
	declared, err := strconv.ParseFloat(probe.Streams[stream].Duration, 64)
	if err != nil {
		declared, err = strconv.ParseFloat(probe.Format.Duration, 64)
	}
	if err == nil && declared > cfg.MaxAudioSecond && !estimatedDuration[probe.Format.Name] {
		return nil, tooLong(declared, cfg.MaxAudioSecond, "metadata")
	}

	samples, err := decodeMono16k(ctx, cfg.FFmpegBinary, demuxer, input, cfg.MaxAudioSecond, cfg.DecodeTimeout)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, process.ErrOutputLimit):
		return nil, tooLong(cfg.MaxAudioSecond+1, cfg.MaxAudioSecond, "decoded")
	default:
		return nil, unprocessable("audio_decode_failed", "The file contains no decodable audio.")
	}
	if float64(len(samples)) > cfg.MaxAudioSecond*SampleRate {
		// "At least this long": decoding stopped at the cap.
		return nil, tooLong(float64(len(samples))/SampleRate, cfg.MaxAudioSecond, "decoded")
	}
	return samples, nil
}

// The FFmpeg line decoding was compared with the baseline on (its PyAV carries FFmpeg 8): 9.1
// trims the padding at the end of AAC/m4a files that the baseline keeps, which is enough to
// change a word. 8.1.4 is also the floor for CVE-2026-8461 and CVE-2026-145314 on that line.
var verifiedFFmpeg = [3]int{8, 1, 4}

var ffmpegVersionRE = regexp.MustCompile(`^ff(?:mpeg|probe) version n?(\d+)\.(\d+)(?:\.(\d+))?`)

// decoderNote says what is wrong with a "-version" banner, or "".
func decoderNote(banner string) string {
	m := ffmpegVersionRE.FindStringSubmatch(banner)
	if m == nil {
		return "its version could not be read"
	}
	var v [3]int
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	if v[0] != verifiedFFmpeg[0] || v[1] != verifiedFFmpeg[1] {
		return fmt.Sprintf("version %d.%d is not the 8.1 line parity was verified with", v[0], v[1])
	}
	if v[2] < verifiedFFmpeg[2] {
		return fmt.Sprintf("version 8.1.%d predates security fixes in 8.1.4", v[2])
	}
	return ""
}

// CheckDecoder reports, for the startup log, why the configured FFmpeg programs are not the
// verified ones. "" when they are, and when they are missing (Ready reports that).
func CheckDecoder(ctx context.Context, cfg *config.STTSettings) string {
	if !DecoderAvailable(cfg) {
		return ""
	}
	for _, bin := range []string{cfg.FFmpegBinary, cfg.FFprobeBinary} {
		res, err := process.Run(ctx, process.Spec{Path: bin, Args: []string{"-version"}, Timeout: 10 * time.Second, MaxOutput: 64 << 10})
		if err != nil {
			return bin + ": its version could not be read"
		}
		if note := decoderNote(string(res.Stdout)); note != "" {
			return bin + ": " + note
		}
	}
	return ""
}
