package speech

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/esas/supports-go/internal/process"
)

// SampleRate is the rate every upload is resampled to and engines are handed (Whisper's own).
const SampleRate = 16000

var ErrAudioDecode = errors.New("speech: audio could not be decoded")

// DecodeMono16k decodes any container FFmpeg opens into mono, 16 kHz float32 in -1..1.
//
// B-02 decision: FFmpeg runs as a child process instead of PyAV in-process. Same libswresample
// does the resampling (the baseline uses av.AudioResampler to s16/mono/16k, then /32768), so the
// samples match (see decode_test.go against the Python baseline), and a hung or crashing decoder
// is killable and cannot share an address space with another FFmpeg build.
//
// maxSeconds bounds the output: more than that is cut by FFmpeg (-t) and reported by the caller
// when len(samples) passes the cap, so a bomb cannot allocate unbounded memory. As in the
// baseline, a file that breaks part-way is heard up to where it broke.
func DecodeMono16k(ctx context.Context, ffmpeg, path string, maxSeconds float64, timeout time.Duration) ([]float32, error) {
	return decodeMono16k(ctx, ffmpeg, "", path, maxSeconds, timeout)
}

// decodeMono16k is DecodeMono16k with the demuxer already decided ("" lets FFmpeg probe).
func decodeMono16k(ctx context.Context, ffmpeg, demuxer, input string, maxSeconds float64, timeout time.Duration) ([]float32, error) {
	capSamples := int64(math.Ceil(maxSeconds*SampleRate)) + 2*SampleRate // slack to detect overflow
	args := []string{"-nostdin", "-v", "error", "-protocol_whitelist", "file,pipe", "-threads", "1"}
	if demuxer != "" {
		args = append(args, "-f", demuxer)
	}
	args = append(args, "-i", input,
		"-vn", "-sn", "-dn", "-map", "0:a:0",
		"-t", fmt.Sprintf("%.3f", maxSeconds+1),
		"-ac", "1", "-ar", fmt.Sprint(SampleRate), "-f", "s16le", "-")
	res, err := process.Run(ctx, process.Spec{
		Path:      ffmpeg,
		Args:      args,
		Timeout:   timeout,
		MaxOutput: capSamples * 2,
	})
	if err != nil {
		if errors.Is(err, process.ErrOutputLimit) {
			return nil, err
		}
		return nil, fmt.Errorf("%w", ErrAudioDecode)
	}
	if len(res.Stdout) < 2 {
		return nil, ErrAudioDecode
	}
	n := len(res.Stdout) / 2
	out := make([]float32, n)
	for i := range out {
		out[i] = float32(int16(binary.LittleEndian.Uint16(res.Stdout[2*i:]))) / 32768
	}
	return out, nil
}
