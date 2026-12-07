// Port of app/services/ocr/types.py and layout.py: words become lines, lines become a page - the
// same way for engine output and for a text layer.
package ocr

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// BoxOut is a rectangle as fractions of the page, origin at the top left, 0.0 to 1.0.
type BoxOut struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type WordOut struct {
	Index       int      `json:"index"`
	Text        string   `json:"text"`
	Confidence  *float64 `json:"confidence" oa:"required"`
	BoundingBox *BoxOut  `json:"bounding_box" oa:"required"`
}

type LineOut struct {
	Index       int       `json:"index"`
	Text        string    `json:"text"`
	Confidence  *float64  `json:"confidence" oa:"required"`
	BoundingBox *BoxOut   `json:"bounding_box" oa:"required"`
	Words       []WordOut `json:"words,omitempty" oa:"optional,nullable"`
}

type PageOut struct {
	Page            int       `json:"page"`
	Method          string    `json:"method" oa:"enum=native|ocr|hybrid"`
	Status          string    `json:"status" oa:"enum=completed|no_text"`
	Text            string    `json:"text"`
	Confidence      *float64  `json:"confidence" oa:"required"`
	Lines           []LineOut `json:"lines"`
	Warnings        []string  `json:"warnings"`
	RotationApplied int       `json:"rotation_applied"`
}

// Document is what one request read: every line carries its words, whatever detail was asked.
type Document struct {
	Pages         []PageOut
	FileType      string
	TotalPages    int
	PageFrom      int
	PageTo        int
	Engine        string
	EngineVersion string
	// RenderedPixels is what reading it used of the request's rendering budget.
	RenderedPixels int64
}

// round is Python's round(v, places): correct rounding of the exact binary value.
func round(v float64, places int) float64 {
	out, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', places, 64), 64)
	return out
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// clampedBox is inside the page and rounded, or nil when it is not a rectangle at all.
func clampedBox(x, y, width, height float64) *BoxOut {
	if !finite(x) || !finite(y) || !finite(width) || !finite(height) {
		return nil
	}
	clamp := func(v float64) float64 { return math.Min(math.Max(v, 0), 1) }
	x0, y0 := clamp(x), clamp(y)
	x1, y1 := clamp(x+width), clamp(y+height)
	if x1 <= x0 || y1 <= y0 {
		return nil
	}
	return &BoxOut{X: round(x0, 6), Y: round(y0, 6), Width: round(x1-x0, 6), Height: round(y1-y0, 6)}
}

// merge is the union of the boxes there are, nil when there is none.
func merge(boxes []*BoxOut) *BoxOut {
	var out *BoxOut
	for _, b := range boxes {
		switch {
		case b == nil:
		case out == nil:
			copied := *b
			out = &copied
		default:
			x0, y0 := math.Min(out.X, b.X), math.Min(out.Y, b.Y)
			x1, y1 := math.Max(out.X+out.Width, b.X+b.Width), math.Max(out.Y+out.Height, b.Y+b.Height)
			*out = BoxOut{X: round(x0, 6), Y: round(y0, 6), Width: round(x1-x0, 6), Height: round(y1-y0, 6)}
		}
	}
	return out
}

// meanConfidence is the plain mean of the figures there are; none at all is nil. The sum is
// compensated (Neumaier), as Python's sum of floats is from 3.12.
func meanConfidence(values []*float64) *float64 {
	var total, lost float64
	n := 0
	for _, p := range values {
		if p == nil || !finite(*p) {
			continue
		}
		v := *p
		t := total + v
		if math.Abs(total) >= math.Abs(v) {
			lost += (total - t) + v
		} else {
			lost += (v - t) + total
		}
		total = t
		n++
	}
	if n == 0 {
		return nil
	}
	out := round((total+lost)/float64(n), 4)
	return &out
}

// linesFromRaw groups the engine's words into lines in its reading order, boxes as fractions of
// the page it read.
func linesFromRaw(raw []Word, pageW, pageH int) []LineOut {
	lines := []LineOut{}
	for first := 0; first < len(raw); {
		last := first + 1
		for last < len(raw) && raw[last].Block == raw[first].Block && raw[last].Para == raw[first].Para && raw[last].Line == raw[first].Line {
			last++
		}
		var words []WordOut
		for position, w := range raw[first:last] {
			var box *BoxOut
			if pageW > 0 && pageH > 0 {
				box = clampedBox(float64(w.Left)/float64(pageW), float64(w.Top)/float64(pageH), float64(w.W)/float64(pageW), float64(w.H)/float64(pageH))
			}
			words = append(words, WordOut{Index: position, Text: w.Text, Confidence: w.Confidence, BoundingBox: box})
		}
		lines = append(lines, lineOf(len(lines), words))
		first = last
	}
	return lines
}

func lineOf(index int, words []WordOut) LineOut {
	texts := make([]string, len(words))
	figures := make([]*float64, len(words))
	boxes := make([]*BoxOut, len(words))
	for i, w := range words {
		texts[i], figures[i], boxes[i] = w.Text, w.Confidence, w.BoundingBox
	}
	return LineOut{Index: index, Text: strings.Join(texts, " "), Confidence: meanConfidence(figures), BoundingBox: merge(boxes), Words: words}
}

// renumber puts lines top to bottom, then left to right, unboxed ones last.
func renumber(lines []LineOut) []LineOut {
	key := func(l LineOut) (float64, float64) {
		if l.BoundingBox == nil {
			return math.Inf(1), 0
		}
		return l.BoundingBox.Y, l.BoundingBox.X
	}
	sort.SliceStable(lines, func(i, j int) bool {
		yi, xi := key(lines[i])
		yj, xj := key(lines[j])
		return yi < yj || (yi == yj && xi < xj)
	})
	for i := range lines {
		lines[i].Index = i
	}
	return lines
}

// alnumCount is the number of letters and digits (str.isalnum).
func alnumCount(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			n++
		}
	}
	return n
}

// readingQuality is the engine's confidence over its words, weighted by their length. Words of
// fewer than two letters or digits weigh nothing; an empty page scores 0.
func readingQuality(lines []LineOut) float64 {
	var weight, total float64
	for _, l := range lines {
		for _, w := range l.Words {
			if size := alnumCount(w.Text); size >= 2 && w.Confidence != nil {
				weight += float64(size)
				total += float64(float64(size) * *w.Confidence)
			}
		}
	}
	if weight == 0 {
		return 0
	}
	return total / weight
}

func newPage(number int, method string, lines []LineOut, warnings []string, rotation int) PageOut {
	texts := make([]string, len(lines))
	var figures []*float64
	for i, l := range lines {
		texts[i] = l.Text
		for _, w := range l.Words {
			figures = append(figures, w.Confidence)
		}
	}
	text := strings.Join(texts, "\n")
	status := "no_text"
	if strings.TrimSpace(text) != "" {
		status = "completed"
	}
	if warnings == nil {
		warnings = []string{}
	}
	if lines == nil {
		lines = []LineOut{}
	}
	return PageOut{Page: number, Method: method, Status: status, Text: text, Confidence: meanConfidence(figures),
		Lines: lines, Warnings: warnings, RotationApplied: rotation}
}
