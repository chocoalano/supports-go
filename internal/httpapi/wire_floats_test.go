package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/ocr"
)

// A number the baseline declares as a float must reach the client as one: a typed client
// (Dart `as double`, for one) refuses `1` where it was promised `1.0`.
func TestFloatsOnTheWireAreWrittenAsFloats(t *testing.T) {
	rec := do(newTestServer(t, base, "speech"), "GET", "/api/v1/speech/capabilities", "secret")
	for _, want := range []string{`"max_audio_seconds":300.0`, `"timeout_seconds":90.0`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("speech capabilities lack %s: %s", want, rec.Body)
		}
	}

	rec = httptest.NewRecorder()
	writeJSON(rec, 200, face.ImageThresholds{MatchThreshold: 1, TopKReferences: 3})
	for _, want := range []string{`"match_threshold":1.0`, `"top_k_references":3`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("face thresholds lack %s: %s", want, rec.Body)
		}
	}
}

func TestRawOCRBoxesAreWrittenAsFloats(t *testing.T) {
	one := 1.0
	doc := &ocr.Document{Pages: []ocr.PageOut{{Page: 1, Status: "completed", Confidence: &one}}}
	body, err := ocrPayload("r", doc, ocr.Params{Detail: "page"}, 0)
	if err != nil || !strings.Contains(string(body), `"confidence":1.0`) {
		t.Errorf("OCR page confidence is not a float: %s %v", body, err)
	}
}
