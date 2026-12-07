//go:build opencv

package ocr

import (
	"math"
	"testing"
)

func TestDeskewMatchesTheBaselinePixelForPixel(t *testing.T) {
	for name, want := range manifest(t).Skew {
		gray, err := decodePNG(golden(t, "page_"+name+".png"), 1e9)
		if err != nil {
			t.Fatal(err)
		}
		level, inverse, err := deskew(prepare(gray))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if level.W != want.Width || level.H != want.Height || sum(level.Pix) != want.LevelSHA256 {
			t.Errorf("%s: straightened page differs (%dx%d, baseline %dx%d, angle %v)", name, level.W, level.H, want.Width, want.Height, want.Angle)
		}
		if (inverse == nil) != (want.Inverse == nil) {
			t.Errorf("%s: inverse %v, baseline %v", name, inverse, want.Inverse)
			continue
		}
		if inverse != nil {
			for i, v := range want.Inverse {
				if math.Abs(inverse[i]-v) > 1e-9 {
					t.Errorf("%s: inverse[%d] = %v, baseline %v", name, i, inverse[i], v)
				}
			}
		}
	}
}
