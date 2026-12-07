package face

import (
	"context"
	"testing"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/liveness"
)

// A scripted engine: LOGIC TEST ONLY. It proves the pipeline's wiring (refusals, per-reference
// write-back, closest-face choice, image lifecycle). It proves nothing about OpenCV scores; that is
// the job of the differential tests against the Python baseline on real pictures.
type fakeImg struct{ closed *int }

func (f fakeImg) Width() int  { return 100 }
func (f fakeImg) Height() int { return 100 }
func (f fakeImg) Close()      { *f.closed++ }

type fakeEngine struct {
	closed int
	faces  map[byte][]Face // keyed by the first payload byte
}

func (e *fakeEngine) Name() string { return "fake" }
func (e *fakeEngine) Loaded() bool { return true }
func (e *fakeEngine) Load() error  { return nil }
func (e *fakeEngine) Decode(p []byte, _ int) (Image, bool) {
	return &fakeDecoded{fakeImg{&e.closed}, p[len(p)-1]}, true
}
func (e *fakeEngine) Detect(i Image) ([]Face, error)    { return e.faces[i.(*fakeDecoded).key], nil }
func (e *fakeEngine) EncodeJPEG(Image, int, int) string { return "" }
func (e *fakeEngine) Close()                            {}

type fakeDecoded struct {
	fakeImg
	key byte
}

func unit(i int) []float32 {
	v := make([]float32, 128)
	v[i] = 1
	return v
}

func png(key byte) []byte { // smallest header the media sniffer accepts, size 10x10
	b := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0, 0, 0, 10, 0, 0, 0, 10, 8, 2, 0, 0, 0)
	return append(b, key) // the engine reads the picture "content" from the last byte
}

func newService(t *testing.T, e Engine) *Service {
	t.Helper()
	cfg, err := config.LoadFrom(func(string) (string, bool) { return "", false }, "face")
	if err != nil {
		t.Fatal(err)
	}
	return &Service{Engine: e, Cfg: cfg}
}

func refs(n int) []ReferenceUpload {
	var out []ReferenceUpload
	for i := 0; i < n; i++ {
		out = append(out, ReferenceUpload{Index: i, Payload: png(byte(i))})
	}
	return out
}

func TestTooFewUsableReferencesIsDistinctError(t *testing.T) {
	eng := &fakeEngine{faces: map[byte][]Face{}}
	s := newService(t, eng)
	_, err := s.VerifyImage(context.Background(), refs(5), png(0), Overrides{}, false)
	e, ok := apperr.As(err)
	if !ok || e.Code != "reference_faces_unusable" || e.Status != 422 || e.Details["accepted"] != 0 || e.Details["required"] != 5 {
		t.Fatalf("got %v", err)
	}
}

// Every Image obtained from the engine is closed, however the call ends.
func TestImagesAreClosedOnEveryPath(t *testing.T) {
	eng := &fakeEngine{faces: map[byte][]Face{}}
	s := newService(t, eng)
	_, _ = s.VerifyImage(context.Background(), refs(5), png(0), Overrides{}, false)
	if eng.closed != 5 {
		t.Fatalf("closed %d of 5 reference images", eng.closed)
	}
}

func TestStillMatchesAndWritesBackPerReference(t *testing.T) {
	eng := &fakeEngine{faces: map[byte][]Face{}}
	person := Face{Embedding: unit(0), BBox: [4]int{0, 0, 80, 80}, DetScore: 0.9, Keypoints: liveness.Keypoints{}}
	for i := 0; i < 5; i++ {
		eng.faces[byte(i)] = []Face{person}
	}
	s := newService(t, eng)
	// every reference is the same unit vector, the capture decodes under key 0 too: similarity 1
	resp, err := s.VerifyImage(context.Background(), refs(5), png(0), Overrides{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Passed || resp.Decision != Match || resp.Score != 1 || resp.Capture.MatchedReferences != 5 || resp.Reference.Accepted != 5 {
		t.Fatalf("%+v", resp)
	}
	for _, im := range resp.Reference.Images {
		if im.CaptureSimilarity == nil || *im.CaptureSimilarity != 1 || im.SimilarityToGroup == nil {
			t.Fatalf("per-reference write-back missing: %+v", im)
		}
	}
}

func TestBystanderDoesNotSinkTheScore(t *testing.T) {
	eng := &fakeEngine{faces: map[byte][]Face{}}
	person := Face{Embedding: unit(0), BBox: [4]int{0, 0, 50, 50}, DetScore: 0.9}
	bystander := Face{Embedding: unit(7), BBox: [4]int{0, 0, 90, 90}, DetScore: 0.99}
	for i := 0; i < 5; i++ {
		eng.faces[byte(i)] = []Face{person}
	}
	eng.faces[9] = []Face{bystander, person} // the bystander is the larger face
	s := newService(t, eng)
	resp, err := s.VerifyImage(context.Background(), refs(5), png(9), Overrides{}, false)
	if err != nil || !resp.Passed || resp.Capture.FacesFound != 2 || resp.Capture.BBox.Width != 50 {
		t.Fatalf("the face closest to a reference must be scored, not the largest: %v %+v", err, resp)
	}
}

func TestCancelledContextStopsBeforeWork(t *testing.T) {
	eng := &fakeEngine{faces: map[byte][]Face{}}
	s := newService(t, eng)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.VerifyImage(ctx, refs(5), png(0), Overrides{}, false); err != context.Canceled {
		t.Fatalf("got %v", err)
	}
}
