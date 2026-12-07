package fields

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Port of app/services/ocr/fields/document.py.

const (
	// ColumnGapChars is the minimum gap (in median character widths) treated as a column break.
	ColumnGapChars    = 2.5
	MaxLabelWords     = 6
	MaxLabelChars     = 60
	MaxBareRivalWords = 4

	SlopeMinWords       = 3
	SlopeMinSpan        = 0.25
	SlopeMinLines       = 2
	SlopeNoise          = 0.004
	SlopeMax            = 0.1
	SlopeStep           = 0.002
	SlopeMinCells       = 8
	SlopeMaxCells       = 1500
	SlopeMinSavingShare = 0.08

	BelowPitches    = 2.5
	BlockMinLines   = 2
	GridMinColumns  = 3
	MaxCaptionWords = 4
	WrapPitches     = 1.8
	WrapHeights     = 2.4

	rowOverlap = 0.5
)

var (
	// dashLabelRE matches a dash with Python whitespace on each side, at the first such dash.
	// Port of: re.compile(r"(?P<left>.+?)\s+[-\u2013\u2014]{1,2}\s+(?P<right>\S.*)", re.S)
	dashLabelRE = regexp.MustCompile(
		`(?s)^(?P<left>.+?)` + pySpaceClass + `+[-\x{2013}\x{2014}]{1,2}` + pySpaceClass + `+(?P<right>[^\t\n\x0b\f\r\x1c-\x1f \x85\p{Z}].*)\z`,
	)
	// trailingLeadersRE matches 3+ dot/middle-dot/ellipsis leaders at the end of a stripped label.
	// Port of: re.compile(r"\s*[.\u00b7\u2026]{3,}\s*$")
	trailingLeadersRE = regexp.MustCompile(pySpaceClass + `*[.\x{00b7}\x{2026}]{3,}` + pySpaceClass + `*\z`)
)

// Ref points to a rune (code-point) span [Start, End) of a DocLine's text.
// Port of app/services/ocr/fields/document.py:Ref.
type Ref struct {
	Page  int `json:"page"`
	Line  int `json:"line"`
	Start int `json:"start"`
	End   int `json:"end"`
}

// DocWord is a word on a DocLine with its rune offsets [Start, End) into DocLine.Text.
// Port of app/services/ocr/fields/document.py:DocWord.
type DocWord struct {
	Text       string
	Box        *Box
	Confidence *float64
	Start      int
	End        int
}

// Segment is a contiguous horizontal run of words within a line (split at column gaps).
// Port of app/services/ocr/fields/document.py:Segment.
type Segment struct {
	Page  int
	Line  int
	Index int
	Words []DocWord
	Start int
	End   int
	Text  string
	Box   *Box
	Row   int
}

// Ref returns the evidence reference covering the full segment.
func (s Segment) Ref() Ref {
	return Ref{Page: s.Page, Line: s.Line, Start: s.Start, End: s.End}
}

// DocLine is one engine/native line in the document model.
// Port of app/services/ocr/fields/document.py:DocLine.
type DocLine struct {
	Page       int
	Index      int
	Text       string
	Box        *Box
	Words      []DocWord
	Segments   []*Segment
	Confidence *float64
}

// Row is a visual horizontal row of segments at the same deskewed height.
// Port of app/services/ocr/fields/document.py:Row.
type Row struct {
	Page     int
	Index    int
	Segments []*Segment
	Top      float64
	Bottom   float64
}

// Center returns the vertical midpoint of the row.
func (r Row) Center() float64 {
	return (r.Top + r.Bottom) / 2.0
}

// Label is a candidate field label detected on a segment.
// Kind is one of "colon", "colon_only", or "bare".
// Port of app/services/ocr/fields/document.py:Label.
type Label struct {
	Text    string
	Segment *Segment
	Inline  *Ref
	Kind    string
}

// LabelsOpts holds keyword-only options for DocumentModel.Labels.
type LabelsOpts struct {
	IncludeBare bool
}

// DocumentModel is the spatial intermediate representation of a document's pages:
// column segments, deskewed visual rows, labels, and grounded evidence refs.
// Port of app/services/ocr/fields/document.py:DocumentModel.
type DocumentModel struct {
	Lines   []*DocLine
	methods map[int]string
	byPage  map[int][]*DocLine
	rows    map[int][]*Row
	pitch   map[int]float64
	slopes  map[int]float64
}

// NewDocumentModel constructs a DocumentModel from pre-built lines and page methods.
func NewDocumentModel(lines []*DocLine, methods map[int]string) *DocumentModel {
	byPage := make(map[int][]*DocLine)
	for _, line := range lines {
		byPage[line.Page] = append(byPage[line.Page], line)
	}
	mCopy := make(map[int]string, len(methods))
	for k, v := range methods {
		mCopy[k] = v
	}
	return &DocumentModel{
		Lines:   lines,
		methods: mCopy,
		byPage:  byPage,
		rows:    make(map[int][]*Row),
		pitch:   make(map[int]float64),
		slopes:  make(map[int]float64),
	}
}

// DocumentModelFromPages builds a DocumentModel from OCR/native pages.
// Port of app/services/ocr/fields/document.py:DocumentModel.from_pages.
func DocumentModelFromPages(pages []Page) *DocumentModel {
	var lines []*DocLine
	methods := make(map[int]string, len(pages))
	for _, page := range pages {
		methods[page.Page] = page.Method
		for _, line := range page.Lines {
			words := make([]DocWord, 0, len(line.Words))
			cursor := 0
			for _, w := range line.Words {
				rlen := utf8.RuneCountInString(w.Text)
				var boxCopy *Box
				if w.Box != nil {
					b := *w.Box
					boxCopy = &b
				}
				var confCopy *float64
				if w.Confidence != nil {
					c := *w.Confidence
					confCopy = &c
				}
				words = append(words, DocWord{
					Text:       w.Text,
					Box:        boxCopy,
					Confidence: confCopy,
					Start:      cursor,
					End:        cursor + rlen,
				})
				cursor += rlen + 1
			}
			text := line.Text
			if len(words) > 0 {
				parts := make([]string, len(words))
				for i, w := range words {
					parts[i] = w.Text
				}
				text = strings.Join(parts, " ")
			}
			var lineBox *Box
			if line.Box != nil {
				b := *line.Box
				lineBox = &b
			}
			var lineConf *float64
			if line.Confidence != nil {
				c := *line.Confidence
				lineConf = &c
			}
			docLine := &DocLine{
				Page:       page.Page,
				Index:      line.Index,
				Text:       text,
				Box:        lineBox,
				Words:      words,
				Confidence: lineConf,
			}
			docLine.Segments = buildSegments(docLine)
			lines = append(lines, docLine)
		}
	}
	return NewDocumentModel(lines, methods)
}

// CharacterCount returns the total number of Unicode code points across all lines.
func (d *DocumentModel) CharacterCount() int {
	total := 0
	for _, line := range d.Lines {
		total += utf8.RuneCountInString(line.Text)
	}
	return total
}

// PageNumbers returns the sorted page numbers that contain at least one line.
func (d *DocumentModel) PageNumbers() []int {
	nums := make([]int, 0, len(d.byPage))
	for p := range d.byPage {
		nums = append(nums, p)
	}
	sort.Ints(nums)
	return nums
}

// Method returns the extraction method for page, defaulting to "ocr".
func (d *DocumentModel) Method(page int) string {
	if m, ok := d.methods[page]; ok {
		return m
	}
	return "ocr"
}

// Line returns the DocLine matching (page, index), or nil if absent.
func (d *DocumentModel) Line(page, index int) *DocLine {
	for _, candidate := range d.byPage[page] {
		if candidate.Index == index {
			return candidate
		}
	}
	return nil
}

// Rows returns the visual rows on page, computing and caching them on first access.
func (d *DocumentModel) Rows(page int) []*Row {
	if rows, ok := d.rows[page]; ok {
		return rows
	}
	rows := d.buildRows(page)
	d.rows[page] = rows
	return rows
}

// Pitch returns the median vertical spacing between consecutive rows on page (default 0.03).
func (d *DocumentModel) Pitch(page int) float64 {
	d.Rows(page)
	if p, ok := d.pitch[page]; ok {
		return p
	}
	return 0.03
}

// LevelOf returns the deskewed vertical midpoint of box on page.
func (d *DocumentModel) LevelOf(page int, box Box) float64 {
	// float64() keeps arm64 from fusing the product, which Python never does.
	return box.Y + box.Height/2.0 - float64(d.Slope(page)*(box.X+box.Width/2.0-0.5))
}

// TextHeight returns the median row height on page (default 0.02 when no rows exist).
func (d *DocumentModel) TextHeight(page int) float64 {
	rows := d.Rows(page)
	if len(rows) == 0 {
		return 0.02
	}
	heights := make([]float64, len(rows))
	for i, r := range rows {
		heights[i] = r.Bottom - r.Top
	}
	return pyMedian(heights)
}

// Slope estimates the page's scan tilt (rise/run in page fractions), cached per page.
func (d *DocumentModel) Slope(page int) float64 {
	if s, ok := d.slopes[page]; ok {
		return s
	}
	var found []float64
	for _, line := range d.byPage[page] {
		type pt struct{ x, y float64 }
		var points []pt
		for _, w := range line.Words {
			if w.Box != nil {
				points = append(points, pt{
					x: w.Box.X + w.Box.Width/2.0,
					y: w.Box.Y + w.Box.Height/2.0,
				})
			}
		}
		if len(points) < SlopeMinWords {
			continue
		}
		minX, maxX := points[0].x, points[0].x
		xs, ys := make([]float64, 0, len(points)), make([]float64, 0, len(points))
		for _, p := range points {
			if p.x < minX {
				minX = p.x
			}
			if p.x > maxX {
				maxX = p.x
			}
			xs, ys = append(xs, p.x), append(ys, p.y)
		}
		if maxX-minX < SlopeMinSpan {
			continue
		}
		n := float64(len(points))
		meanX, meanY := pySum(xs)/n, pySum(ys)/n
		squares, crosses := make([]float64, len(points)), make([]float64, len(points))
		for i, p := range points {
			dx := p.x - meanX
			// float64() keeps arm64 from fusing the product into a later addition.
			squares[i], crosses[i] = float64(dx*dx), float64(dx*(p.y-meanY))
		}
		found = append(found, pySum(crosses)/pySum(squares))
	}

	var slope float64
	if len(found) >= SlopeMinLines {
		med := pyMedian(found)
		if math.Abs(med) < SlopeNoise {
			slope = 0.0
		} else {
			slope = max(-SlopeMax, min(SlopeMax, med))
		}
	} else {
		var segs []*Segment
		for _, line := range d.byPage[page] {
			for _, s := range line.Segments {
				if s.Box != nil {
					segs = append(segs, s)
				}
			}
		}
		slope = fitSlope(segs)
	}
	d.slopes[page] = slope
	return slope
}

func (d *DocumentModel) buildRows(page int) []*Row {
	var segments []*Segment
	for _, line := range d.byPage[page] {
		for _, s := range line.Segments {
			if s.Box != nil {
				segments = append(segments, s)
			}
		}
	}
	rows := groupRows(segments, d.Slope(page), page)
	for _, row := range rows {
		sort.SliceStable(row.Segments, func(i, j int) bool {
			return row.Segments[i].Box.X < row.Segments[j].Box.X
		})
		for _, seg := range row.Segments {
			seg.Row = row.Index
		}
	}
	if len(rows) > 1 {
		gaps := make([]float64, len(rows)-1)
		for i := 0; i < len(rows)-1; i++ {
			gaps[i] = rows[i+1].Center() - rows[i].Center()
		}
		d.pitch[page] = pyMedian(gaps)
	}
	return rows
}

// TextOf resolves a Ref back to its exact substring in the document, or ("", false) if invalid.
func (d *DocumentModel) TextOf(ref Ref) (string, bool) {
	line := d.Line(ref.Page, ref.Line)
	if line == nil {
		return "", false
	}
	runes := []rune(line.Text)
	if ref.Start < 0 || ref.Start >= ref.End || ref.End > len(runes) {
		return "", false
	}
	return string(runes[ref.Start:ref.End]), true
}

// BoxOf returns the union bounding box of words touched by ref, or nil if invalid or unboxed.
func (d *DocumentModel) BoxOf(ref Ref) *Box {
	line := d.Line(ref.Page, ref.Line)
	if line == nil {
		return nil
	}
	if _, ok := d.TextOf(ref); !ok {
		return nil
	}
	var merged *Box
	for _, w := range line.Words {
		if w.Box != nil && w.Start < ref.End && w.End > ref.Start {
			if merged == nil {
				b := *w.Box
				merged = &b
			} else {
				u := merged.Union(*w.Box)
				merged = &u
			}
		}
	}
	return merged
}

// ConfidenceOf returns the mean word confidence (rounded to 4 places) over words touched by ref.
func (d *DocumentModel) ConfidenceOf(ref Ref) *float64 {
	line := d.Line(ref.Page, ref.Line)
	if line == nil {
		return nil
	}
	var figures []float64
	for _, w := range line.Words {
		if w.Confidence != nil && w.Start < ref.End && w.End > ref.Start {
			figures = append(figures, *w.Confidence)
		}
	}
	if len(figures) == 0 {
		return nil
	}
	v := pyRound(pySum(figures)/float64(len(figures)), 4)
	return &v
}

// Labels returns all colon/mark labels (and bare plausible labels when IncludeBare is true).
func (d *DocumentModel) Labels(opts ...LabelsOpts) []Label {
	includeBare := false
	if len(opts) > 0 {
		includeBare = opts[0].IncludeBare
	}
	var found []Label
	for _, line := range d.Lines {
		for _, seg := range line.Segments {
			if lbl := labelOf(seg); lbl != nil {
				found = append(found, *lbl)
			} else if includeBare {
				cleaned := cleanLabel(seg.Text)
				if plausibleLabel(cleaned) {
					found = append(found, Label{
						Text:    cleaned,
						Segment: seg,
						Inline:  nil,
						Kind:    "bare",
					})
				}
			}
		}
	}
	return found
}

// DashLabels finds `Label - value` segments where the left side satisfies namesAField.
func (d *DocumentModel) DashLabels(namesAField func(string) bool) []Label {
	var found []Label
	for _, line := range d.Lines {
		for _, seg := range line.Segments {
			m := dashLabelRE.FindStringSubmatchIndex(seg.Text)
			if m == nil {
				continue
			}
			leftRaw := seg.Text[m[2]:m[3]]
			left := cleanLabel(leftRaw)
			if !plausibleLabel(left) || hasAnyDigit(left) || !namesAField(left) {
				continue
			}
			rightRuneStart := utf8.RuneCountInString(seg.Text[:m[4]])
			inline := &Ref{
				Page:  seg.Page,
				Line:  seg.Line,
				Start: seg.Start + rightRuneStart,
				End:   seg.End,
			}
			found = append(found, Label{
				Text:    left,
				Segment: seg,
				Inline:  inline,
				Kind:    "colon",
			})
		}
	}
	return found
}

// StandsAsLabel reports whether label acts as a real field label (not a sentence or value).
func (d *DocumentModel) StandsAsLabel(label Label) bool {
	if label.Kind != "bare" {
		return true
	}
	seg := label.Segment
	if len(pyFields(label.Text)) > MaxBareRivalWords || hasAnyDigit(label.Text) {
		return false
	}
	rows := d.Rows(seg.Page)
	if seg.Row < 0 || rows[seg.Row].Segments[0] != seg {
		return false
	}
	return len(d.ValuesRight(label)) > 0 || len(d.ValuesBelow(label)) > 0
}

// LabelsIn returns the colon label that segment represents, or nil.
func (d *DocumentModel) LabelsIn(segment *Segment) *Label {
	return labelOf(segment)
}

// SegmentAt returns the segment containing ref.Start on (ref.Page, ref.Line), or nil.
func (d *DocumentModel) SegmentAt(ref Ref) *Segment {
	line := d.Line(ref.Page, ref.Line)
	if line == nil {
		return nil
	}
	for _, seg := range line.Segments {
		if seg.Start <= ref.Start && ref.Start < seg.End {
			return seg
		}
	}
	return nil
}

// MinConfidenceOf returns the minimum word confidence over words touched by ref, or nil.
func (d *DocumentModel) MinConfidenceOf(ref Ref) *float64 {
	line := d.Line(ref.Page, ref.Line)
	if line == nil {
		return nil
	}
	var best float64
	found := false
	for _, w := range line.Words {
		if w.Confidence != nil && w.Start < ref.End && w.End > ref.Start {
			if !found || *w.Confidence < best {
				best = *w.Confidence
				found = true
			}
		}
	}
	if !found {
		return nil
	}
	return &best
}

// ContinuationAfter returns wrapped continuation lines directly below ref in the same column.
// maxLines defaults to 3 when omitted.
func (d *DocumentModel) ContinuationAfter(ref Ref, isLabel func(string) bool, maxLines ...int) []Ref {
	limit := 3
	if len(maxLines) > 0 {
		limit = maxLines[0]
	}
	seg := d.SegmentAt(ref)
	box := d.BoxOf(ref)
	if seg == nil || seg.Row < 0 || box == nil {
		return nil
	}
	rows := d.Rows(seg.Page)
	pitch := d.Pitch(seg.Page)
	var out []Ref
	current := seg.Row
	last := rows[seg.Row].Center()
	for i := 0; i < limit; i++ {
		if current+1 >= len(rows) {
			break
		}
		row := rows[current+1]
		first := row.Segments[0]
		reach := min(WrapPitches*pitch, WrapHeights*d.TextHeight(seg.Page))
		if row.Center()-last > reach || math.Abs(first.Box.X-box.X) > 0.03 {
			break
		}
		if labelOf(first) != nil || isLabel(first.Text) {
			break
		}
		out = append(out, first.Ref())
		current++
		last = row.Center()
	}
	return out
}

// HeadingsAbove returns short phrases above label in its column, nearest first.
// maxRows defaults to 15 when omitted.
func (d *DocumentModel) HeadingsAbove(label Label, maxRows ...int) []string {
	limit := 15
	if len(maxRows) > 0 {
		limit = maxRows[0]
	}
	seg := label.Segment
	rows := d.Rows(seg.Page)
	if seg.Row < 0 || seg.Box == nil {
		return nil
	}
	x0, x1 := seg.Box.X, seg.Box.X+seg.Box.Width
	var found []string
	stop := max(-1, seg.Row-1-limit)
	for idx := seg.Row - 1; idx > stop; idx-- {
		for _, other := range rows[idx].Segments {
			o0, o1 := other.Box.X, other.Box.X+other.Box.Width
			inColumn := min(x1, o1)-max(x0, o0) > 0 || math.Abs(o0-x0) <= 0.06
			if inColumn && plausibleLabel(other.Text) {
				found = append(found, strings.Trim(other.Text, " :：="))
			}
		}
	}
	return found
}

// ValuesRight returns segments to the right of label on its visual row, up to the next label.
func (d *DocumentModel) ValuesRight(label Label) []Ref {
	seg := label.Segment
	if seg.Row < 0 {
		d.Rows(seg.Page)
	}
	var row *Row
	if seg.Row >= 0 {
		row = d.Rows(seg.Page)[seg.Row]
	}
	if row == nil {
		return nil
	}
	if label.Kind == "bare" && (d.captionsAGrid(row) || d.headsABlock(label)) {
		return nil
	}
	var out []Ref
	for _, other := range row.Segments {
		if other.Box.X <= seg.Box.X || other == seg {
			continue
		}
		if labelOf(other) != nil {
			break
		}
		if val := valueRef(other); val != nil {
			out = append(out, *val)
		}
	}
	return out
}

func (d *DocumentModel) under(seg *Segment) []*Segment {
	rows := d.Rows(seg.Page)
	if seg.Row < 0 || seg.Row+1 >= len(rows) {
		return nil
	}
	here, below := rows[seg.Row], rows[seg.Row+1]
	if below.Center()-here.Center() > BelowPitches*d.Pitch(seg.Page) {
		return nil
	}
	x0, x1 := seg.Box.X, seg.Box.X+seg.Box.Width
	var out []*Segment
	for _, other := range below.Segments {
		overlap := min(x1, other.Box.X+other.Box.Width) - max(x0, other.Box.X)
		narrower := min(x1-x0, other.Box.Width)
		if overlap >= 0.3*narrower || math.Abs(other.Box.X-x0) <= 0.03 {
			out = append(out, other)
		}
	}
	return out
}

func (d *DocumentModel) captionsAGrid(row *Row) bool {
	if len(row.Segments) < GridMinColumns {
		return false
	}
	for _, s := range row.Segments {
		if !isCaption(s.Text) {
			return false
		}
	}
	distinct := make(map[*Segment]struct{})
	for _, s := range row.Segments {
		u := d.under(s)
		if len(u) == 0 {
			return false
		}
		for _, o := range u {
			distinct[o] = struct{}{}
		}
	}
	return len(distinct) >= len(row.Segments)
}

func (d *DocumentModel) headsABlock(label Label) bool {
	seg := label.Segment
	rows := d.Rows(seg.Page)
	if seg.Row < 0 {
		return false
	}
	for _, other := range rows[seg.Row].Segments {
		if other != seg && other.Box.X > seg.Box.X {
			trimmed := pyLstrip(other.Text)
			if trimmed != "" {
				first, _ := utf8.DecodeRuneInString(trimmed)
				if isSepMark(first) {
					return false
				}
			}
		}
	}
	count := 0
	current := seg
	for {
		belowSegs := d.under(current)
		var nextLabelled *Segment
		for _, other := range belowSegs {
			if labelOf(other) != nil {
				nextLabelled = other
				break
			}
		}
		if nextLabelled == nil {
			break
		}
		count++
		below := rows[current.Row+1]
		current = nextLabelled
		if current.Row != below.Index {
			break
		}
	}
	return count >= BlockMinLines
}

// ValuesBelow returns value refs in the next visual row sitting under label.
func (d *DocumentModel) ValuesBelow(label Label) []Ref {
	seg := label.Segment
	rows := d.Rows(seg.Page)
	if seg.Row < 0 || seg.Row+1 >= len(rows) {
		return nil
	}
	here, below := rows[seg.Row], rows[seg.Row+1]
	if below.Center()-here.Center() > BelowPitches*d.Pitch(seg.Page) {
		return nil
	}
	x0, x1 := seg.Box.X, seg.Box.X+seg.Box.Width
	var out []Ref
	for _, other := range below.Segments {
		o0, o1 := other.Box.X, other.Box.X+other.Box.Width
		overlap := min(x1, o1) - max(x0, o0)
		narrower := min(x1-x0, o1-o0)
		if overlap >= 0.3*narrower || math.Abs(o0-x0) <= 0.03 {
			if val := valueRef(other); val != nil {
				out = append(out, *val)
			}
		}
	}
	return out
}

// --- rows ------------------------------------------------------------------------------------

func groupRows(segments []*Segment, tilt float64, page int) []*Row {
	level := func(s *Segment) (float64, float64) {
		lift := float64(tilt * (s.Box.X + s.Box.Width/2.0 - 0.5))
		return s.Box.Y - lift, s.Box.Y + s.Box.Height - lift
	}
	ordered := make([]*Segment, len(segments))
	copy(ordered, segments)
	sort.SliceStable(ordered, func(i, j int) bool {
		ti, bi := level(ordered[i])
		tj, bj := level(ordered[j])
		ci, cj := (ti+bi)/2.0, (tj+bj)/2.0
		if ci != cj {
			return ci < cj
		}
		return ordered[i].Box.X < ordered[j].Box.X
	})

	var rows []*Row
	for _, seg := range ordered {
		top, bottom := level(seg)
		if len(rows) > 0 {
			row := rows[len(rows)-1]
			overlap := min(bottom, row.Bottom) - max(top, row.Top)
			if overlap >= rowOverlap*min(bottom-top, row.Bottom-row.Top) {
				row.Segments = append(row.Segments, seg)
				row.Top = min(row.Top, top)
				row.Bottom = max(row.Bottom, bottom)
				continue
			}
		}
		rows = append(rows, &Row{
			Page:     page,
			Index:    len(rows),
			Segments: []*Segment{seg},
			Top:      top,
			Bottom:   bottom,
		})
	}
	return rows
}

func fitSlope(segments []*Segment) float64 {
	if len(segments) < SlopeMinCells || len(segments) > SlopeMaxCells {
		return 0.0
	}
	steps := int(math.RoundToEven(SlopeMax / SlopeStep))
	height := func(step int) float64 {
		rows := groupRows(segments, float64(step)*SlopeStep, 0)
		heights := make([]float64, len(rows))
		for i, r := range rows {
			heights[i] = r.Bottom - r.Top
		}
		return pyRound(pySum(heights), 6)
	}

	straight := height(0)
	best, least := 0, straight
	// Exact tie-breaking order of Python's sorted(range(-steps, steps + 1), key=abs):
	// 0, -1, 1, -2, 2, ..., -steps, steps.
	for k := 1; k <= steps; k++ {
		for _, step := range [2]int{-k, k} {
			total := height(step)
			if total < least {
				best, least = step, total
			}
		}
	}
	if straight-least < SlopeMinSavingShare*straight {
		return 0.0
	}
	return float64(best) * SlopeStep
}

// --- building blocks -------------------------------------------------------------------------

func buildSegments(line *DocLine) []*Segment {
	words := line.Words
	if len(words) == 0 {
		return nil
	}
	boxedCount := 0
	for _, w := range words {
		if w.Box != nil && w.Text != "" {
			boxedCount++
		}
	}
	if boxedCount != len(words) {
		return []*Segment{makeSegment(line, 0, words)}
	}

	widths := make([]float64, 0, len(words))
	for _, w := range words {
		rlen := utf8.RuneCountInString(w.Text)
		if rlen > 0 {
			widths = append(widths, w.Box.Width/float64(rlen))
		}
	}
	charWidth := 0.01
	if len(widths) > 0 {
		charWidth = pyMedian(widths)
	}
	limit := ColumnGapChars * charWidth

	groups := [][]DocWord{{words[0]}}
	for i := 1; i < len(words); i++ {
		prev, cur := words[i-1], words[i]
		gap := cur.Box.X - (prev.Box.X + prev.Box.Width)
		if gap > limit {
			groups = append(groups, []DocWord{cur})
		} else {
			groups[len(groups)-1] = append(groups[len(groups)-1], cur)
		}
	}
	out := make([]*Segment, len(groups))
	for pos, grp := range groups {
		out[pos] = makeSegment(line, pos, grp)
	}
	return out
}

func makeSegment(line *DocLine, position int, words []DocWord) *Segment {
	var box *Box
	for _, w := range words {
		if w.Box != nil {
			if box == nil {
				b := *w.Box
				box = &b
			} else {
				u := box.Union(*w.Box)
				box = &u
			}
		}
	}
	start := words[0].Start
	end := words[len(words)-1].End
	runes := []rune(line.Text)
	segText := string(runes[start:end])
	return &Segment{
		Page:  line.Page,
		Line:  line.Index,
		Index: position,
		Words: words,
		Start: start,
		End:   end,
		Text:  segText,
		Box:   box,
		Row:   -1,
	}
}

func isLeaderChar(r rune) bool {
	return r == '.' || r == '\u00b7' || r == '\u2026'
}

func isSepMark(r rune) bool {
	return r == ':' || r == '\uff1a' || r == '='
}

func isDashChar(r rune) bool {
	return r == '-' || r == '\u2013' || r == '\u2014'
}

// valueOffset reproduces Python's _LEADING_SEPARATOR.match(text).end() as a rune offset.
// Exact regex:
//
//	\s*
//	(?:[.\u00b7\u2026]{3,}\s*)?
//	(?:[:\uff1a=]+(?:\s*[-\u2013\u2014]+(?=\s|$))?
//	  |[-\u2013\u2014]{1,2}(?=\s))?
//	\s*
func valueOffset(text string) int {
	runes := []rune(text)
	n := len(runes)
	i := 0

	// Leading \s*
	for i < n && pyIsSpace(runes[i]) {
		i++
	}

	// Optional (?:[.\u00b7\u2026]{3,}\s*)?
	if i < n && isLeaderChar(runes[i]) {
		j := i
		for j < n && isLeaderChar(runes[j]) {
			j++
		}
		if j-i >= 3 {
			i = j
			for i < n && pyIsSpace(runes[i]) {
				i++
			}
		}
	}

	// Optional separator mark or spaced dash
	if i < n && isSepMark(runes[i]) {
		for i < n && isSepMark(runes[i]) {
			i++
		}
		// Optional (?:\s*[-\u2013\u2014]+(?=\s|$))?
		j := i
		for j < n && pyIsSpace(runes[j]) {
			j++
		}
		if j < n && isDashChar(runes[j]) {
			k := j
			for k < n && isDashChar(runes[k]) {
				k++
			}
			if k == n || pyIsSpace(runes[k]) {
				i = k
			}
		}
	} else if i < n && isDashChar(runes[i]) {
		// [-\u2013\u2014]{1,2}(?=\s)
		j := i
		for j < n && isDashChar(runes[j]) {
			j++
		}
		d := j - i
		if (d == 1 || d == 2) && j < n && pyIsSpace(runes[j]) {
			i = j
		}
	}

	// Trailing \s*
	for i < n && pyIsSpace(runes[i]) {
		i++
	}
	return i
}

func cleanLabel(text string) string {
	stripped := pyStrip(text)
	cleaned := trailingLeadersRE.ReplaceAllString(stripped, "")
	return pyStrip(cleaned)
}

func valueRef(segment *Segment) *Ref {
	offset := valueOffset(segment.Text)
	runes := []rune(segment.Text)
	if pyStrip(string(runes[offset:])) == "" {
		return nil
	}
	return &Ref{
		Page:  segment.Page,
		Line:  segment.Line,
		Start: segment.Start + offset,
		End:   segment.End,
	}
}

func isCaption(text string) bool {
	words := pyFields(text)
	return len(words) > 0 &&
		len(words) <= MaxCaptionWords &&
		isPyAllUpper(text) &&
		hasLetter(text) &&
		!hasAnyDigit(text)
}

func plausibleLabel(text string) bool {
	text = pyStrip(text)
	words := pyFields(text)
	return len(words) > 0 &&
		len(words) <= MaxLabelWords &&
		utf8.RuneCountInString(text) <= MaxLabelChars &&
		hasLetter(text)
}

func labelOf(segment *Segment) *Label {
	runes := []rune(segment.Text)
	n := len(runes)
	for at := 0; at < n; at++ {
		if !isSepMark(runes[at]) {
			continue
		}
		if at > 0 && at < n-1 && pyIsDigit(runes[at-1]) && pyIsDigit(runes[at+1]) {
			continue
		}
		left := cleanLabel(string(runes[:at]))
		if !plausibleLabel(left) {
			return nil
		}
		rest := string(runes[at+1:])
		skip := valueOffset(rest)
		restRunes := runes[at+1:]
		if pyStrip(string(restRunes[skip:])) == "" {
			return &Label{
				Text:    left,
				Segment: segment,
				Inline:  nil,
				Kind:    "colon_only",
			}
		}
		offset := at + 1 + skip
		restRstrippedLen := utf8.RuneCountInString(pyRstrip(rest))
		inline := &Ref{
			Page:  segment.Page,
			Line:  segment.Line,
			Start: segment.Start + offset,
			End:   segment.Start + at + 1 + restRstrippedLen,
		}
		return &Label{
			Text:    left,
			Segment: segment,
			Inline:  inline,
			Kind:    "colon",
		}
	}
	return nil
}

// --- Python-exact Unicode and math helpers ---------------------------------------------------

func pyMedian(vals []float64) float64 {
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	n := len(cp)
	mid := n / 2
	if n%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2.0
}

// pyIsSpace matches Python's str.isspace() and re \s (all 29 Unicode whitespace code points).
func pyIsSpace(r rune) bool {
	if r <= 0x20 {
		switch r {
		case '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, ' ':
			return true
		}
		return false
	}
	if r == 0x85 || r == 0xa0 {
		return true
	}
	return unicode.Is(unicode.Z, r)
}

func pyStrip(s string) string {
	return strings.TrimFunc(s, pyIsSpace)
}

func pyLstrip(s string) string {
	return strings.TrimLeftFunc(s, pyIsSpace)
}

func pyRstrip(s string) string {
	return strings.TrimRightFunc(s, pyIsSpace)
}

func pyFields(s string) []string {
	return strings.FieldsFunc(s, pyIsSpace)
}

// pyIsDigit matches Python's str.isdigit() (Unicode Decimal_Number + Numeric_Type=Digit).
func pyIsDigit(r rune) bool {
	if r >= '0' && r <= '9' {
		return true
	}
	if r < 0x80 {
		return false
	}
	if unicode.IsDigit(r) {
		return true
	}
	for _, rng := range pyExtraDigitRanges {
		if r >= rng.lo && r <= rng.hi {
			return true
		}
	}
	return false
}

var pyExtraDigitRanges = []runeRange{
	{0x00b2, 0x00b3}, {0x00b9, 0x00b9}, {0x1369, 0x1371}, {0x19da, 0x19da},
	{0x2070, 0x2070}, {0x2074, 0x2079}, {0x2080, 0x2089}, {0x2460, 0x2468},
	{0x2474, 0x247c}, {0x2488, 0x2490}, {0x24ea, 0x24ea}, {0x24f5, 0x24fd},
	{0x24ff, 0x24ff}, {0x2776, 0x277e}, {0x2780, 0x2788}, {0x278a, 0x2792},
	{0x10a40, 0x10a43}, {0x10e60, 0x10e68}, {0x11052, 0x1105a}, {0x1f100, 0x1f10a},
}

func hasAnyDigit(s string) bool {
	for _, r := range s {
		if pyIsDigit(r) {
			return true
		}
	}
	return false
}

// hasLetter matches Python's re.compile(r"[^\W\d_]"): Unicode categories L*, Nl, No.
func hasLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.No, r) {
			return true
		}
	}
	return false
}

// isPyAllUpper matches Python's text == text.upper().
func isPyAllUpper(s string) bool {
	for _, r := range s {
		if unicode.ToUpper(r) != r || unicode.IsLower(r) || unicode.IsTitle(r) || r == 0x0345 {
			return false
		}
	}
	return true
}
