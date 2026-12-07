//go:build opencv

package opencv

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"gocv.io/x/gocv"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
)

// Sampler is app/services/video.py::OpenCVFrameSampler: sequential decoding (seeking is unreliable
// for browser VP8/VP9 WebM), a bounded evenly spread set of frames, and the limits the baseline
// enforces before and while decoding.
type Sampler struct{ cfg *config.FaceSettings }

func NewSampler(cfg *config.FaceSettings) *Sampler { return &Sampler{cfg: cfg} }

func openCapture(path string) (*gocv.VideoCapture, error) { return gocv.VideoCaptureFile(path) }

const openFailed = "The video could not be opened. Supported containers: mp4, webm, mov, mkv, avi."

func (s *Sampler) Sample(ctx context.Context, path string, maxFrames int) (*face.SampledVideo, error) {
	head := make([]byte, face.ContainerHeadBytes)
	if f, err := os.Open(path); err == nil {
		n, _ := io.ReadFull(f, head)
		head = head[:n]
		f.Close()
	} else {
		head = nil
	}
	if face.ContainerOf(head) == "" {
		return nil, face.VideoDecode(openFailed).With("reason", "unrecognised_container")
	}
	cap, err := openCapture(path)
	if err != nil || !cap.IsOpened() {
		if err == nil {
			cap.Close()
		}
		return nil, face.VideoDecode(openFailed)
	}
	defer cap.Close()

	if err := s.enforceFrameSize(int(cap.Get(gocv.VideoCaptureFrameWidth)), int(cap.Get(gocv.VideoCaptureFrameHeight))); err != nil {
		return nil, err
	}
	fps := cap.Get(gocv.VideoCaptureFPS)
	total := int(cap.Get(gocv.VideoCaptureFrameCount))
	var fpsP *float64
	if fps > 0 && fps < 240 {
		fpsP = &fps
	}
	if total <= 0 || fpsP == nil {
		total = 0 // a rate that is not believed leaves a count that cannot be either
	}
	var duration *float64
	if fpsP != nil && total > 0 {
		d := float64(total) / *fpsP
		duration = &d
	}
	if err := s.enforceDuration(duration); err != nil {
		return nil, err
	}

	target := maxFrames
	if target <= 0 {
		target = s.cfg.MaxSampledFrames
	}
	target = max(1, target)
	decodable := 0
	if total > 0 {
		decodable = min(total, s.cfg.MaxDecodedFrames)
	}
	fpsVal := 0.0
	if fpsP != nil {
		fpsVal = *fpsP
	}
	stride := face.InitialStride(decodable, fpsVal, target)

	kept, truncated, framesRead, secondsRead, err := s.decode(ctx, cap, stride, target)
	if err != nil {
		for _, k := range kept {
			k.Image.Close()
		}
		return nil, err
	}
	if len(kept) == 0 {
		return nil, face.VideoDecode("No frames could be decoded from the video.")
	}
	idx := face.EvenlySpaced(len(kept), target)
	keepSet := map[int]bool{}
	for _, i := range idx {
		keepSet[i] = true
	}
	var frames []face.SampledFrame
	for i, k := range kept { // frames dropped by the spreading are released now
		if keepSet[i] {
			frames = append(frames, k)
		} else {
			k.Image.Close()
		}
	}
	// EvenlySpaced may repeat an index only when n<=target (never), so frames match idx order.
	if duration == nil {
		var d float64
		if fpsP != nil {
			d = float64(kept[len(kept)-1].Index+1) / *fpsP
		} else if secondsRead != nil {
			d = *secondsRead
		}
		if d > 0 {
			duration = &d
		}
		if err := s.enforceDuration(duration); err != nil {
			for _, f := range frames {
				f.Image.Close()
			}
			return nil, err
		}
	}
	var totalP *int
	switch {
	case total > 0:
		totalP = &total
	case framesRead > 0:
		totalP = &framesRead
	}
	if duration != nil {
		d := math.RoundToEven(*duration*1000) / 1000
		duration = &d
	}
	return &face.SampledVideo{Frames: frames, FPS: fpsP, Total: totalP, Duration: duration, Truncated: truncated}, nil
}

func (s *Sampler) enforceDuration(d *float64) error {
	if s.cfg.MaxVideoSeconds <= 0 || d == nil || *d <= s.cfg.MaxVideoSeconds {
		return nil
	}
	return face.VideoDecode(fmt.Sprintf("The video is %.1fs long, the maximum is %.0fs.", *d, s.cfg.MaxVideoSeconds)).
		With("duration_seconds", math.RoundToEven(*d*100)/100)
}

func (s *Sampler) enforceFrameSize(w, h int) error {
	limit := s.cfg.FrameMaxPixels
	if limit <= 0 || h <= 0 || int64(w) <= limit/int64(h) {
		return nil
	}
	return face.PayloadTooLarge(fmt.Sprintf("The video's frames are %d x %d pixels; the maximum is %d pixels.", w, h, limit)).
		With("width", w).With("height", h).With("max_pixels", limit)
}

func (s *Sampler) decode(ctx context.Context, cap *gocv.VideoCapture, stride, target int) (kept []face.SampledFrame, truncated bool, read int, seconds *float64, err error) {
	var giveUp time.Time
	if s.cfg.DecodeBudget > 0 {
		giveUp = time.Now().Add(s.cfg.DecodeBudget)
	}
	frame := gocv.NewMat()
	defer frame.Close()
	index := 0
	for index < s.cfg.MaxDecodedFrames {
		// One read is one native call and cannot be interrupted, but a clip is up to
		// max_decoded_frames of them: between two is where an abandoned or too-slow clip is put down.
		if e := ctx.Err(); e != nil {
			return kept, false, index, seconds, e
		}
		if !giveUp.IsZero() && time.Now().After(giveUp) {
			return kept, false, index, seconds, face.ProcessingTimeout(fmt.Sprintf("The video was not read within %gs.", s.cfg.DecodeBudget.Seconds())).
				With("stage", "video_decode").With("budget_seconds", s.cfg.DecodeBudget.Seconds())
		}
		if !cap.Read(&frame) {
			break
		}
		if !frame.Empty() {
			if e := s.enforceFrameSize(frame.Cols(), frame.Rows()); e != nil {
				return kept, false, index, seconds, e
			}
		}
		ts := cap.Get(gocv.VideoCapturePosMsec)
		if ts > 0 {
			v := ts / 1000.0
			seconds = &v
		}
		if index%stride == 0 && !frame.Empty() {
			var tsP *float64
			if ts != 0 {
				v := math.RoundToEven(ts/1000.0*1000) / 1000
				tsP = &v
			}
			kept = append(kept, face.SampledFrame{Index: index, Timestamp: tsP,
				Image: NewImage(Downscale(frame.Clone(), s.cfg.FrameMaxSide))})
			if len(kept) > target*2 {
				var half []face.SampledFrame
				for i, k := range kept {
					if i%2 == 0 {
						half = append(half, k)
					} else {
						k.Image.Close()
					}
				}
				kept, stride = half, stride*2
			}
		}
		index++
	}
	if index >= s.cfg.MaxDecodedFrames {
		truncated = cap.Read(&frame) // one more read says whether it was cut off or read whole
	}
	return kept, truncated, index, seconds, nil
}
