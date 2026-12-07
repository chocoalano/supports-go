// Package face holds the Face pipeline (port of app/services/{verification,video,media}.py) behind
// a native boundary (ADR-0001). Everything here is pure Go; the OpenCV adapter lives in
// internal/face/opencv behind the `opencv` build tag. Providers never fall back to each other
// (embeddings and thresholds are not comparable) and never download models at request time.
package face

import (
	"context"

	"github.com/esas/supports-go/internal/liveness"
)

// Image is an opaque decoded picture owned by the engine (a native Mat). Close releases it; every
// Image the pipeline obtains is closed on every path out.
type Image interface {
	Width() int
	Height() int
	Close()
}

// Face is one detected, embedded face: a unit-length 128-d embedding, a box clamped to the image
// (x1, y1, x2, y2) and YuNet's five keypoints.
type Face struct {
	Embedding []float32
	BBox      [4]int
	DetScore  float64
	Keypoints liveness.Keypoints
}

func (f Face) Area() int {
	return max(0, f.BBox[2]-f.BBox[0]) * max(0, f.BBox[3]-f.BBox[1])
}

func (f Face) ShortestSide() int {
	return min(max(0, f.BBox[2]-f.BBox[0]), max(0, f.BBox[3]-f.BBox[1]))
}

// Engine is the native boundary. Implementations serialise calls into the native models the way the
// baseline does (one call at a time).
type Engine interface {
	Name() string
	Loaded() bool
	// Load loads both models or returns an *apperr.Error 503 `engine_unavailable` with
	// details.reason; a refusal is remembered for FailedLoadRecheck so a broken deployment does not
	// retry a load on every request.
	Load() error
	// Decode turns encoded bytes into a BGR image, downscaled so its longest side is at most maxSide.
	// ok=false means the bytes could not be decoded.
	Decode(payload []byte, maxSide int) (img Image, ok bool)
	// Detect returns every usable face, largest first.
	Detect(img Image) ([]Face, error)
	// EncodeJPEG returns the image as base64 JPEG, downscaled to maxSide; "" when it cannot be encoded.
	EncodeJPEG(img Image, maxSide, quality int) string
	// Close releases the native models.
	Close()
}

// SampledFrame is one frame kept by the sampler.
type SampledFrame struct {
	Index     int
	Timestamp *float64
	Image     Image
}

// SampledVideo mirrors app/services/video.py::SampledVideo.
type SampledVideo struct {
	Frames    []SampledFrame
	FPS       *float64
	Total     *int
	Duration  *float64
	Truncated bool
}

// Close releases every kept frame.
func (v *SampledVideo) Close() {
	for _, f := range v.Frames {
		f.Image.Close()
	}
	v.Frames = nil
}

// Sampler decodes a clip into a bounded, evenly spread set of frames. ctx is checked between frame
// reads (a native read cannot be interrupted).
type Sampler interface {
	Sample(ctx context.Context, path string, maxFrames int) (*SampledVideo, error)
}

// Unavailable is what a role without the native engine serves: Ready says why, Load always refuses.
type Unavailable struct{}

func (Unavailable) Name() string { return "yunet-2023mar+sface-2021dec" } // face_models.MODEL_ID
func (Unavailable) Loaded() bool { return false }
func (Unavailable) Load() error {
	return EngineUnavailable("The face engine is not available in this build.", "opencv_not_installed")
}
func (Unavailable) Decode([]byte, int) (Image, bool)  { return nil, false }
func (Unavailable) Detect(Image) ([]Face, error)      { return nil, ErrUnavailable }
func (Unavailable) EncodeJPEG(Image, int, int) string { return "" }
func (Unavailable) Close()                            {}
