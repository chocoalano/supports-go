package fields

import (
	"math"
	"strconv"
)

// Box is a rectangle as fractions of the page, origin at the top left, 0.0 to 1.0.
// Port of app/services/ocr/types.py:Box.
type Box struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// BoxFromPixels converts a pixel bounding box to page fractions clamped to [0, 1].
// Returns nil when pageW <= 0, pageH <= 0, or the clamped rectangle is empty/non-finite.
func BoxFromPixels(left, top, width, height float64, pageW, pageH int) *Box {
	if pageW <= 0 || pageH <= 0 {
		return nil
	}
	pw, ph := float64(pageW), float64(pageH)
	return BoxClamped(left/pw, top/ph, width/pw, height/ph)
}

// BoxClamped returns a box clamped inside [0, 1] and rounded to 6 decimal places,
// or nil when any coordinate is non-finite or the resulting rectangle has non-positive area.
func BoxClamped(x, y, width, height float64) *Box {
	if !isFinite(x) || !isFinite(y) || !isFinite(width) || !isFinite(height) {
		return nil
	}
	x0 := clamp01(x)
	y0 := clamp01(y)
	x1 := clamp01(x + width)
	y1 := clamp01(y + height)
	if x1 <= x0 || y1 <= y0 {
		return nil
	}
	return &Box{
		X:      pyRound(x0, 6),
		Y:      pyRound(y0, 6),
		Width:  pyRound(x1-x0, 6),
		Height: pyRound(y1-y0, 6),
	}
}

// Union returns the smallest box enclosing both b and other, rounded to 6 decimal places.
func (b Box) Union(other Box) Box {
	x0 := min(b.X, other.X)
	y0 := min(b.Y, other.Y)
	x1 := max(b.X+b.Width, other.X+other.Width)
	y1 := max(b.Y+b.Height, other.Y+other.Height)
	return Box{
		X:      pyRound(x0, 6),
		Y:      pyRound(y0, 6),
		Width:  pyRound(x1-x0, 6),
		Height: pyRound(y1-y0, 6),
	}
}

// RawWord is one word as the engine reported it, in pixels of the image it was given.
// Port of app/services/ocr/types.py:RawWord.
type RawWord struct {
	Text       string
	Confidence *float64
	Left       int
	Top        int
	Width      int
	Height     int
	Group      [3]int // (block, paragraph, line)
}

// Word is one word on a line with normalized bounding box and optional confidence.
// Port of app/services/ocr/types.py:Word.
type Word struct {
	Index      int
	Text       string
	Confidence *float64
	Box        *Box
}

// Line is one reading-order line of words on a page.
// Port of app/services/ocr/types.py:Line.
type Line struct {
	Index      int
	Text       string
	Confidence *float64
	Box        *Box
	Words      []Word
}

// Page is one OCR or native PDF page.
// Port of app/services/ocr/types.py:Page.
type Page struct {
	Page            int
	Method          string // "native", "ocr", or "hybrid"
	Status          string // "completed" or "no_text"
	Text            string
	Confidence      *float64
	Lines           []Line
	Warnings        []string
	RotationApplied int
}

// RotationEstimate is the detected clockwise upright rotation and confidence.
// Port of app/services/ocr/types.py:RotationEstimate.
type RotationEstimate struct {
	Degrees    int
	Confidence float64
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func clamp01(v float64) float64 {
	if v < 0.0 {
		return 0.0
	}
	if v > 1.0 {
		return 1.0
	}
	return v
}

// pySum reproduces CPython 3.12's sum() of floats, which carries the rounding error of each
// addition along (Neumaier). A plain loop differs in the last bit, and so after round(_, 4).
func pySum(values []float64) float64 {
	total, lost := 0.0, 0.0
	for _, v := range values {
		next := total + v
		if math.Abs(total) >= math.Abs(v) {
			lost += (total - next) + v
		} else {
			lost += (v - next) + total
		}
		total = next
	}
	if lost != 0 && isFinite(lost) {
		return total + lost
	}
	return total
}

// pyRound reproduces Python's round(v, places): exact binary-to-decimal round-half-to-even.
func pyRound(v float64, places int) float64 {
	if !isFinite(v) {
		return v
	}
	f, err := strconv.ParseFloat(strconv.FormatFloat(v, 'f', places, 64), 64)
	if err != nil {
		return v
	}
	return f
}
