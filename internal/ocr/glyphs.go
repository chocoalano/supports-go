// Port of app/services/ocr/glyphs.py: glyph-shape re-reading and confusable-character
// disambiguation against page-local examples.
package ocr

import (
	"image"
	"math"
	"sort"
	"strings"
	"unicode"
)

const (
	// Confusable lists the look-alike characters inspected by shape.
	Confusable = "0OoIl1|"

	// OneMark lists characters that print as a single connected mark.
	// Characters with multiple disconnected marks (i, j, :, ;, !, ?, =, accented letters)
	// are excluded so words containing them are not measured.
	OneMark = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghklmnopqrstuvwxyz0123456789-/_#.,+()|"

	// InnerInkMinHeight and InnerInkMinArea gate when an interior mark counts as a zero's
	// slash or dot rather than a scan speck.
	InnerInkMinHeight = 0.12
	InnerInkMinArea   = 0.03

	// PlausibleHeightAtLeast and PlausibleWidthAtMost reject fragmented or fused marks.
	PlausibleHeightAtLeast = 0.7
	PlausibleWidthAtMost   = 1.4

	// MinMarkHeight is the minimum mark height (in pixels) before upscaling.
	MinMarkHeight = 24

	// Calibration comparison thresholds.
	MinExamples    = 3
	SameSize       = 0.2
	MinSeparation  = 0.08
	NearShare      = 0.35
	MaxSpreadShare = 0.5
)

var glyphMembers = map[byte]string{
	'0': "0",
	'O': "O",
	'1': "1",
	'L': "Il",
}

// IsConfusable reports whether r is in Confusable.
func IsConfusable(r rune) bool {
	return strings.ContainsRune(Confusable, r)
}

// IsOneMark reports whether r is in OneMark.
func IsOneMark(r rune) bool {
	return strings.ContainsRune(OneMark, r)
}

// Evidence records what the picture allows for one look-alike character the OCR engine read.
type Evidence struct {
	Index int
	Char  string
	// Allows holds the sorted unique characters consistent with the glyph shape,
	// or nil when the shape settles nothing.
	Allows []string
	Why    string
}

// Doubt records a look-alike character contradicted by the picture where multiple
// characters remain plausible.
type Doubt struct {
	Index  int
	Char   string
	Allows []string
}

// Replacement records a single-character correction where the picture contradicted the OCR read.
type Replacement struct {
	Index int
	Read  string
	To    string
}

// Resolution is the result of applying glyph Evidence to a read word.
type Resolution struct {
	Text     string
	Replaced []Replacement
	Doubts   []Doubt
}

// InspectOpts holds optional arguments for Inspect.
type InspectOpts struct {
	Calibration *Calibration
}

type glyphMark struct {
	x         int
	y         int
	w         int
	h         int
	area      int
	holes     int
	innerInk  bool
	asymmetry float64
}

func (m *glyphMark) isRound() bool {
	return m.holes >= 1 && float64(m.w)/float64(m.h) >= 0.4
}

func (m *glyphMark) isStroke() bool {
	return m.holes == 0 && float64(m.w)/float64(m.h) <= 0.6
}

type calibrationExample struct {
	h     int
	shape []float64
}

// Calibration collects the shapes of trusted look-alikes from a single page so an
// ambiguous mark on the same page can be compared against the page's own font.
type Calibration struct {
	examples map[rune][]calibrationExample
}

// NewCalibration creates an empty page Calibration.
func NewCalibration() *Calibration {
	return &Calibration{
		examples: make(map[rune][]calibrationExample),
	}
}

// Add keeps the look-alikes of text as printed in gray and returns how many were kept.
func (c *Calibration) Add(gray *image.Gray, text string) int {
	if c == nil {
		return 0
	}
	if c.examples == nil {
		c.examples = make(map[rune][]calibrationExample)
	}

	kinds := trustedKinds(text)
	if kinds == "" {
		return 0
	}

	runes := []rune(text)
	marks, ink, ok := extractMarks(gray)
	if !ok || len(marks) != len(runes) || !plausible(runes, marks) {
		return 0
	}

	kept := 0
	for i, ch := range runes {
		mark := marks[i]
		if !strings.ContainsRune(kinds, ch) {
			continue
		}
		isRoundKind := (ch == '0' || ch == 'O') && mark.isRound()
		isStrokeKind := (ch == '1' || ch == 'I' || ch == 'l') && mark.isStroke()
		if !isRoundKind && !isStrokeKind {
			continue
		}
		if mark.innerInk || mark.holes >= 2 {
			continue // a marked zero is recognised by its mark, not compared
		}
		c.examples[ch] = append(c.examples[ch], calibrationExample{
			h:     mark.h,
			shape: glyphShape(mark, ink),
		})
		kept++
	}
	return kept
}

func (c *Calibration) identify(mark *glyphMark, ink *grayBuf, classes string) []string {
	if c == nil || len(classes) != 2 {
		return nil
	}

	centres := make(map[byte][][]float64, 2)
	var spreads []float64

	for i := 0; i < len(classes); i++ {
		kind := classes[i]
		members := glyphMembers[kind]
		centres[kind] = make([][]float64, 0, len(members))
		for j := 0; j < len(members); j++ {
			member := rune(members[j])
			var near [][]float64
			for _, ex := range c.examples[member] {
				if float64(absInt(ex.h-mark.h)) <= SameSize*float64(mark.h) {
					near = append(near, ex.shape)
				}
			}
			if len(near) < MinExamples {
				return nil
			}
			centre := medianVectors(near)
			centres[kind] = append(centres[kind], centre)
			maxDist := 0.0
			for _, v := range near {
				if d := vecNormDiff(v, centre); d > maxDist {
					maxDist = d
				}
			}
			spreads = append(spreads, maxDist)
		}
	}

	first, second := classes[0], classes[1]
	apart := math.Inf(1)
	for _, a := range centres[first] {
		for _, b := range centres[second] {
			if d := vecNormDiff(a, b); d < apart {
				apart = d
			}
		}
	}
	maxSpread := 0.0
	for _, s := range spreads {
		if s > maxSpread {
			maxSpread = s
		}
	}
	if apart < MinSeparation || maxSpread > MaxSpreadShare*apart {
		return nil
	}

	shape := glyphShape(mark, ink)
	seen := make(map[string]struct{})
	for i := 0; i < len(classes); i++ {
		kind := classes[i]
		minDist := math.Inf(1)
		for _, centre := range centres[kind] {
			if d := vecNormDiff(shape, centre); d < minDist {
				minDist = d
			}
		}
		if minDist <= NearShare*apart {
			members := glyphMembers[kind]
			for j := 0; j < len(members); j++ {
				seen[members[j:j+1]] = struct{}{}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for ch := range seen {
		out = append(out, ch)
	}
	sort.Strings(out)
	return out
}

// Inspect returns one Evidence per look-alike character of text, or nil when the
// picture cannot reliably be aligned mark-for-mark with text.
func Inspect(gray *image.Gray, text string, opts *InspectOpts) []Evidence {
	runes := []rune(text)
	hasConfusable := false
	for _, ch := range runes {
		if IsConfusable(ch) {
			hasConfusable = true
		}
		if !IsOneMark(ch) {
			return nil
		}
	}
	if !hasConfusable {
		return nil
	}

	marks, ink, ok := extractMarks(gray)
	if !ok || len(marks) != len(runes) {
		return nil
	}
	if !plausible(runes, marks) {
		return nil
	}

	var cal *Calibration
	if opts != nil {
		cal = opts.Calibration
	}

	var found []Evidence
	for index, ch := range runes {
		if !IsConfusable(ch) {
			continue
		}
		mark := marks[index]
		var allows []string
		var why string
		switch {
		case mark.isRound():
			allows, why = inspectRound(mark, ink, cal)
		case mark.isStroke():
			allows, why = inspectStroke(mark, ink, cal)
		default:
			allows, why = nil, "neither_round_nor_a_stroke"
		}
		found = append(found, Evidence{
			Index:  index,
			Char:   string(ch),
			Allows: allows,
			Why:    why,
		})
	}
	return found
}

// Resolve applies glyph evidence to text: a contradicted character is replaced only when
// the picture allows exactly one character; when multiple characters are allowed and the
// read character is not among them, it is recorded as a Doubt.
func Resolve(text string, evidence []Evidence) Resolution {
	runes := []rune(text)
	chars := make([]string, len(runes))
	for i, r := range runes {
		chars[i] = string(r)
	}

	var replaced []Replacement
	var doubts []Doubt

	for _, item := range evidence {
		if item.Allows == nil {
			continue
		}
		if len(item.Allows) == 1 {
			only := item.Allows[0]
			if only != item.Char {
				if item.Index >= 0 && item.Index < len(chars) {
					chars[item.Index] = only
				}
				replaced = append(replaced, Replacement{
					Index: item.Index,
					Read:  item.Char,
					To:    only,
				})
			}
		} else if !containsStringSlice(item.Allows, item.Char) {
			allowsCopy := make([]string, len(item.Allows))
			copy(allowsCopy, item.Allows)
			sort.Strings(allowsCopy)
			doubts = append(doubts, Doubt{
				Index:  item.Index,
				Char:   item.Char,
				Allows: allowsCopy,
			})
		}
	}

	return Resolution{
		Text:     strings.Join(chars, ""),
		Replaced: replaced,
		Doubts:   doubts,
	}
}

// ToGray converts any image.Image into an 8-bit grayscale *image.Gray normalized to origin (0,0).
func ToGray(img image.Image) *image.Gray {
	if img == nil {
		return nil
	}
	if g, ok := img.(*image.Gray); ok && g.Rect.Min.X == 0 && g.Rect.Min.Y == 0 {
		return g
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			out.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return out
}

func trustedKinds(text string) string {
	runes := []rune(text)
	if len(runes) == 0 {
		return ""
	}
	digits := 0
	allNumChars := true
	for _, ch := range runes {
		if isPythonDigit(ch) {
			digits++
		} else if !strings.ContainsRune(".,/:-", ch) {
			allNumChars = false
		}
	}
	if digits >= 4 && isPythonDigit(runes[0]) && isPythonDigit(runes[len(runes)-1]) && allNumChars {
		return "01"
	}

	allAlpha := true
	for _, ch := range runes {
		if !unicode.IsLetter(ch) {
			allAlpha = false
			break
		}
	}
	if allAlpha && (len(runes) >= 4 || (len(runes) >= 3 && isPythonUpper(runes))) {
		return "OIl"
	}
	return ""
}

func inspectRound(mark *glyphMark, ink *grayBuf, cal *Calibration) ([]string, string) {
	if mark.innerInk || mark.holes >= 2 {
		return []string{"0"}, "marked_zero"
	}
	var found []string
	if cal != nil {
		found = cal.identify(mark, ink, "0O")
	}
	if len(found) > 0 {
		return found, "like_the_page_examples"
	}
	return nil, "not_shown_by_the_page"
}

func inspectStroke(mark *glyphMark, ink *grayBuf, cal *Calibration) ([]string, string) {
	var found []string
	if cal != nil {
		found = cal.identify(mark, ink, "1L")
	}
	if len(found) > 0 {
		return found, "like_the_page_examples"
	}
	return nil, "not_shown_by_the_page"
}

func glyphShape(mark *glyphMark, ink *grayBuf) []float64 {
	if mark.isRound() {
		return []float64{float64(mark.w) / float64(mark.h)}
	}
	measureStroke(ink, mark)
	return []float64{mark.asymmetry, float64(mark.w) / float64(mark.h)}
}

func measureStroke(ink *grayBuf, mark *glyphMark) {
	midStart := mark.h / 3
	midEnd := (2 * mark.h) / 3
	minCol, maxCol := -1, -1
	for x := 0; x < mark.w; x++ {
		for y := midStart; y < midEnd; y++ {
			if ink.at(mark.x+x, mark.y+y) > 0 {
				if minCol == -1 {
					minCol = x
				}
				maxCol = x
				break
			}
		}
	}
	var centre float64
	if minCol != -1 {
		centre = float64(minCol+maxCol) / 2.0
	} else {
		centre = float64(mark.w) / 2.0
	}

	topEnd := mark.h / 8
	if topEnd < 2 {
		topEnd = 2
	}
	if topEnd > mark.h {
		topEnd = mark.h
	}
	topMin, topMax := -1, -1
	for x := 0; x < mark.w; x++ {
		for y := 0; y < topEnd; y++ {
			if ink.at(mark.x+x, mark.y+y) > 0 {
				if topMin == -1 {
					topMin = x
				}
				topMax = x
				break
			}
		}
	}
	if topMin != -1 {
		mark.asymmetry = math.Abs((centre-float64(topMin))-(float64(topMax)-centre)) / float64(mark.h)
	} else {
		mark.asymmetry = 0.0
	}
}

func plausible(runes []rune, marks []*glyphMark) bool {
	var heights []float64
	var tall []*glyphMark
	for i, ch := range runes {
		if unicode.IsUpper(ch) || isPythonDigit(ch) {
			tall = append(tall, marks[i])
			heights = append(heights, float64(marks[i].h))
		}
	}
	typical, ok := medianFloat64(heights)
	if !ok || typical == 0 {
		return true
	}
	for _, m := range tall {
		if float64(m.h) < PlausibleHeightAtLeast*typical || float64(m.w) > PlausibleWidthAtMost*float64(m.h) {
			return false
		}
	}
	return true
}

// --- Image buffer & pixel-accurate OpenCV equivalents ------------------------------------------

type grayBuf struct {
	data []uint8
	w, h int
}

func grayBufFromImage(img *image.Gray) *grayBuf {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	data := make([]uint8, w*h)
	for y := 0; y < h; y++ {
		off := img.PixOffset(b.Min.X, b.Min.Y+y)
		copy(data[y*w:(y+1)*w], img.Pix[off:off+w])
	}
	return &grayBuf{data: data, w: w, h: h}
}

func (g *grayBuf) at(x, y int) uint8 {
	return g.data[y*g.w+x]
}

func extractMarks(img *image.Gray) ([]*glyphMark, *grayBuf, bool) {
	gray := grayBufFromImage(img)
	if gray == nil {
		return nil, nil, false
	}

	ink := thresholdInk(gray)
	first := connectedComponents8(ink)
	if len(first) > 0 {
		tallest := 0
		for _, c := range first {
			if c.h > tallest {
				tallest = c.h
			}
		}
		if tallest > 0 && tallest < MinMarkHeight {
			scale := float64(MinMarkHeight) * 1.5 / float64(tallest)
			gray = resizeBicubicOpenCV(gray, scale)
			ink = thresholdInk(gray)
		}
	}

	pieces := connectedComponents8(ink)
	if len(pieces) == 0 {
		return nil, nil, false
	}

	marks := make([]*glyphMark, len(pieces))
	for i, p := range pieces {
		marks[i] = &glyphMark{
			x:    p.x,
			y:    p.y,
			w:    p.w,
			h:    p.h,
			area: p.area,
		}
	}
	marks = mergeContained(marks)
	sort.SliceStable(marks, func(i, j int) bool {
		return marks[i].x < marks[j].x
	})
	for _, mark := range marks {
		mark.holes = countHoles(ink, mark)
	}
	return marks, ink, true
}

// thresholdInk reproduces cv2.threshold(gray, 0, 255, THRESH_BINARY_INV + THRESH_OTSU)
// followed by polarity normalization when ink.mean() > 127.
func thresholdInk(gray *grayBuf) *grayBuf {
	n := len(gray.data)
	var hist [256]int
	for _, v := range gray.data {
		hist[v]++
	}

	scale := 1.0 / float64(n)
	mu := 0.0
	for i := 0; i < 256; i++ {
		mu += float64(i) * float64(hist[i])
	}
	mu *= scale

	// Matches OpenCV getThreshVal_Otsu_8u (FLT_EPSILON = 2^-23).
	const fltEpsilon = 1.1920928955078125e-7
	mu1 := 0.0
	q1 := 0.0
	maxSigma := 0.0
	maxVal := 0

	for i := 0; i < 256; i++ {
		pI := float64(hist[i]) * scale
		mu1 *= q1
		q1 += pI
		q2 := 1.0 - q1
		if math.Min(q1, q2) < fltEpsilon || math.Max(q1, q2) > 1.0-fltEpsilon {
			continue
		}
		mu1 = (mu1 + float64(i)*pI) / q1
		mu2 := (mu - q1*mu1) / q2
		sigma := q1 * q2 * (mu1 - mu2) * (mu1 - mu2)
		if sigma > maxSigma {
			maxSigma = sigma
			maxVal = i
		}
	}

	thresh := uint8(maxVal)
	out := make([]uint8, n)
	sum := 0
	for i, v := range gray.data {
		if v <= thresh {
			out[i] = 255
			sum += 255
		}
	}
	if float64(sum)/float64(n) > 127.0 {
		for i, v := range out {
			out[i] = 255 - v
		}
	}
	return &grayBuf{data: out, w: gray.w, h: gray.h}
}

// resizeBicubicOpenCV reproduces cv2.resize(..., fx=scale, fy=scale, interpolation=INTER_CUBIC)
// using OpenCV's Catmull-Rom kernel (A = -0.75) and 11-bit fixed-point weights.
func resizeBicubicOpenCV(src *grayBuf, scale float64) *grayBuf {
	sw, sh := src.w, src.h
	dw := int(math.RoundToEven(float64(sw) * scale))
	dh := int(math.RoundToEven(float64(sh) * scale))
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}

	scaleX := float64(sw) / float64(dw)
	scaleY := float64(sh) / float64(dh)

	type tap struct {
		idx   [4]int
		coeff [4]int64
	}
	buildTaps := func(srcLen, dstLen int, step float64) []tap {
		taps := make([]tap, dstLen)
		for d := 0; d < dstLen; d++ {
			s := (float64(d)+0.5)*step - 0.5
			i := int(math.Floor(s))
			f := s - float64(i)
			c0, c1, c2, c3 := cubicCoeffsQ11(f)
			taps[d] = tap{
				idx: [4]int{
					clampInt(i-1, 0, srcLen-1),
					clampInt(i, 0, srcLen-1),
					clampInt(i+1, 0, srcLen-1),
					clampInt(i+2, 0, srcLen-1),
				},
				coeff: [4]int64{c0, c1, c2, c3},
			}
		}
		return taps
	}

	xTaps := buildTaps(sw, dw, scaleX)
	yTaps := buildTaps(sh, dh, scaleY)

	tmp := make([]int64, sh*dw)
	for y := 0; y < sh; y++ {
		srcRow := src.data[y*sw : (y+1)*sw]
		tmpRow := tmp[y*dw : (y+1)*dw]
		for dx, t := range xTaps {
			tmpRow[dx] = t.coeff[0]*int64(srcRow[t.idx[0]]) +
				t.coeff[1]*int64(srcRow[t.idx[1]]) +
				t.coeff[2]*int64(srcRow[t.idx[2]]) +
				t.coeff[3]*int64(srcRow[t.idx[3]])
		}
	}

	dst := make([]uint8, dh*dw)
	for dy, t := range yTaps {
		r0 := tmp[t.idx[0]*dw : (t.idx[0]+1)*dw]
		r1 := tmp[t.idx[1]*dw : (t.idx[1]+1)*dw]
		r2 := tmp[t.idx[2]*dw : (t.idx[2]+1)*dw]
		r3 := tmp[t.idx[3]*dw : (t.idx[3]+1)*dw]
		dstRow := dst[dy*dw : (dy+1)*dw]
		c0, c1, c2, c3 := t.coeff[0], t.coeff[1], t.coeff[2], t.coeff[3]
		for dx := 0; dx < dw; dx++ {
			v := (c0*r0[dx] + c1*r1[dx] + c2*r2[dx] + c3*r3[dx] + (1 << 21)) >> 22
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			dstRow[dx] = uint8(v)
		}
	}
	return &grayBuf{data: dst, w: dw, h: dh}
}

func cubicCoeffsQ11(x float64) (int64, int64, int64, int64) {
	const a = -0.75
	c0 := ((a*(x+1)-5*a)*(x+1)+8*a)*(x+1) - 4*a
	c1 := ((a+2)*x-(a+3))*x*x + 1
	c2 := ((a+2)*(1-x)-(a+3))*(1-x)*(1-x) + 1
	c3 := 1.0 - c0 - c1 - c2
	return int64(math.RoundToEven(c0 * 2048.0)),
		int64(math.RoundToEven(c1 * 2048.0)),
		int64(math.RoundToEven(c2 * 2048.0)),
		int64(math.RoundToEven(c3 * 2048.0))
}

type componentStat struct {
	x, y, w, h, area int
}

// connectedComponents8 finds 8-connected foreground (>0) components with area >= 6,
// ordered by first pixel encountered in row-major scan (matching OpenCV connectedComponentsWithStats).
func connectedComponents8(ink *grayBuf) []componentStat {
	w, h := ink.w, ink.h
	visited := make([]bool, w*h)
	queue := make([]int, 0, 256)
	var out []componentStat

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			start := y*w + x
			if ink.data[start] == 0 || visited[start] {
				continue
			}
			visited[start] = true
			queue = append(queue[:0], start)
			minX, maxX := x, x
			minY, maxY := y, y
			area := 0

			for head := 0; head < len(queue); head++ {
				cur := queue[head]
				cy := cur / w
				cx := cur - cy*w
				area++
				if cx < minX {
					minX = cx
				}
				if cx > maxX {
					maxX = cx
				}
				if cy < minY {
					minY = cy
				}
				if cy > maxY {
					maxY = cy
				}
				for dy := -1; dy <= 1; dy++ {
					ny := cy + dy
					if ny < 0 || ny >= h {
						continue
					}
					rowOff := ny * w
					for dx := -1; dx <= 1; dx++ {
						if dx == 0 && dy == 0 {
							continue
						}
						nx := cx + dx
						if nx < 0 || nx >= w {
							continue
						}
						ni := rowOff + nx
						if ink.data[ni] != 0 && !visited[ni] {
							visited[ni] = true
							queue = append(queue, ni)
						}
					}
				}
			}

			if area >= 6 {
				out = append(out, componentStat{
					x:    minX,
					y:    minY,
					w:    maxX - minX + 1,
					h:    maxY - minY + 1,
					area: area,
				})
			}
		}
	}
	return out
}

func mergeContained(marks []*glyphMark) []*glyphMark {
	kept := make([]*glyphMark, 0, len(marks))
	for _, mark := range marks {
		var parent *glyphMark
		for _, other := range marks {
			if other != mark &&
				other.x <= mark.x &&
				other.y <= mark.y &&
				other.x+other.w >= mark.x+mark.w &&
				other.y+other.h >= mark.y+mark.h &&
				other.w*other.h > mark.w*mark.h {
				parent = other
				break
			}
		}
		if parent == nil {
			kept = append(kept, mark)
		} else if float64(mark.h) >= InnerInkMinHeight*float64(parent.h) &&
			float64(mark.area) >= InnerInkMinArea*float64(parent.area) {
			parent.innerInk = true
		}
	}
	return kept
}

// countHoles counts interior 4-connected background components inside mark's bounding box
// padded with a 1-pixel zero border, matching cv2.findContours(..., RETR_CCOMP, ...) hole count.
func countHoles(ink *grayBuf, mark *glyphMark) int {
	pw := mark.w + 2
	ph := mark.h + 2
	piece := make([]uint8, pw*ph)
	for y := 0; y < mark.h; y++ {
		srcOff := (mark.y+y)*ink.w + mark.x
		dstOff := (y+1)*pw + 1
		copy(piece[dstOff:dstOff+mark.w], ink.data[srcOff:srcOff+mark.w])
	}

	visited := make([]bool, pw*ph)
	queue := make([]int, 0, 256)
	bgComponents := 0

	for i := 0; i < pw*ph; i++ {
		if piece[i] != 0 || visited[i] {
			continue
		}
		bgComponents++
		visited[i] = true
		queue = append(queue[:0], i)
		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			cy := cur / pw
			cx := cur - cy*pw
			if cx > 0 {
				ni := cur - 1
				if piece[ni] == 0 && !visited[ni] {
					visited[ni] = true
					queue = append(queue, ni)
				}
			}
			if cx+1 < pw {
				ni := cur + 1
				if piece[ni] == 0 && !visited[ni] {
					visited[ni] = true
					queue = append(queue, ni)
				}
			}
			if cy > 0 {
				ni := cur - pw
				if piece[ni] == 0 && !visited[ni] {
					visited[ni] = true
					queue = append(queue, ni)
				}
			}
			if cy+1 < ph {
				ni := cur + pw
				if piece[ni] == 0 && !visited[ni] {
					visited[ni] = true
					queue = append(queue, ni)
				}
			}
		}
	}
	if bgComponents <= 1 {
		return 0
	}
	return bgComponents - 1
}

// --- Math and Unicode helpers ------------------------------------------------------------------

func medianFloat64(values []float64) (float64, bool) {
	if len(values) == 0 {
		return 0, false
	}
	ordered := make([]float64, len(values))
	copy(ordered, values)
	sort.Float64s(ordered)
	mid := len(ordered) / 2
	if len(ordered)%2 == 1 {
		return ordered[mid], true
	}
	return (ordered[mid-1] + ordered[mid]) / 2.0, true
}

func medianVectors(rows [][]float64) []float64 {
	dim := len(rows[0])
	out := make([]float64, dim)
	col := make([]float64, len(rows))
	for d := 0; d < dim; d++ {
		for i, r := range rows {
			col[i] = r[d]
		}
		out[d], _ = medianFloat64(col)
	}
	return out
}

func vecNormDiff(a, b []float64) float64 {
	sum := 0.0
	for i := range a {
		d := a[i] - b[i]
		sum += d * d
	}
	return math.Sqrt(sum)
}

func isPythonDigit(r rune) bool {
	if unicode.IsDigit(r) {
		return true
	}
	// Python str.isdigit() also accepts Unicode superscript/subscript digits (Numeric_Type=Digit).
	switch r {
	case '²', '³', '¹', '⁰', '⁴', '⁵', '⁶', '⁷', '⁸', '⁹',
		'₀', '₁', '₂', '₃', '₄', '₅', '₆', '₇', '₈', '₉':
		return true
	}
	return false
}

func isPythonUpper(runes []rune) bool {
	hasCased := false
	for _, r := range runes {
		if unicode.IsUpper(r) {
			hasCased = true
		} else if unicode.IsLower(r) || unicode.IsTitle(r) {
			return false
		}
	}
	return hasCased
}

func containsStringSlice(ss []string, target string) bool {
	for _, s := range ss {
		if s == target {
			return true
		}
	}
	return false
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
