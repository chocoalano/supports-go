package ocr

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/esas/supports-go/internal/apperr"
)

// The goldens are the baseline's own output: scripts/gen_ocr_goldens.py.
type goldens struct {
	Colour map[string]struct{ Width, Height int } `json:"colour"`
	Skew   map[string]struct {
		Angle          float64   `json:"angle"`
		Width          int       `json:"width"`
		Height         int       `json:"height"`
		PreparedSHA256 string    `json:"prepared_sha256"`
		LevelSHA256    string    `json:"level_sha256"`
		Inverse        []float64 `json:"inverse"`
	} `json:"skew"`
}

func golden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "imaging", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func manifest(t *testing.T) (m goldens) {
	t.Helper()
	if err := json.Unmarshal(golden(t, "manifest.json"), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestDecodePNGMakesTheBaselinesGray(t *testing.T) {
	for name, want := range manifest(t).Colour {
		got, err := decodePNG(golden(t, name+".png"), 10_000)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got.W != want.Width || got.H != want.Height || !bytes.Equal(got.Pix, golden(t, name+".gray")) {
			t.Errorf("%s: gray differs from the baseline's", name)
		}
	}
}

func TestDecodePNGRefusals(t *testing.T) {
	_, err := decodePNG(golden(t, "page_blank.png"), 1000)
	e, ok := apperr.As(err)
	if !ok || e.Status != 413 || e.Message != "The image is 300 x 200 pixels; the maximum is 1000 pixels." ||
		e.Details["limit"] != "image_pixels" || e.Details["width"] != 300 || e.Details["height"] != 200 {
		t.Fatalf("pixel limit: %+v", err)
	}
	whole := golden(t, "page_level.png")
	for name, data := range map[string][]byte{"truncated": whole[:len(whole)/2], "signature only": whole[:8]} {
		_, err := decodePNG(data, 1e9)
		if e, ok := apperr.As(err); !ok || e.Code != "document_decode_failed" || e.Message != "The PNG could not be read." {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPrepareStretchesAsTheBaselineDoes(t *testing.T) {
	for name, want := range manifest(t).Skew {
		gray, err := decodePNG(golden(t, "page_"+name+".png"), 1e9)
		if err != nil {
			t.Fatal(err)
		}
		if got := sum(prepare(gray).Pix); got != want.PreparedSHA256 {
			t.Errorf("%s: prepared pixels differ", name)
		}
	}
}
