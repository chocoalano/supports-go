//go:build opencv

package ocr

import (
	"fmt"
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
			t.Errorf("%s: straightened page differs (%dx%d, baseline %dx%d, angle %v)%s", name, level.W, level.H, want.Width, want.Height, want.Angle, howFar(t, name, level))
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

// howFar says how a straightened page differs from the baseline's own pixels: a platform that
// differs cannot be diagnosed from two hashes. It decides nothing; the hash does.
func howFar(t *testing.T, name string, got *grayImage) string {
	want, err := decodePNG(golden(t, "level_"+name+".png"), 1e9)
	if err != nil || want.W != got.W || want.H != got.H {
		return ""
	}
	count, worst, paper := 0, 0, 0
	left, top, right, bottom := got.W, got.H, -1, -1
	for i, v := range got.Pix {
		d := int(v) - int(want.Pix[i])
		if d == 0 {
			continue
		}
		x, y := i%got.W, i/got.W
		left, top, right, bottom = min(left, x), min(top, y), max(right, x), max(bottom, y)
		count, worst = count+1, max(worst, d, -d)
		if want.Pix[i] == 255 {
			paper++
		}
	}
	return fmt.Sprintf(": %d of %d pixels, at most %d levels apart, %d of them on blank paper, within x %d-%d y %d-%d",
		count, len(got.Pix), worst, paper, left, right, top, bottom)
}
