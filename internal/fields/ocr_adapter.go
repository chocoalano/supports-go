package fields

import (
	"math"
	"sort"
	"strings"

	"github.com/esas/supports-go/internal/ocr"
)

// Adapter layer bridging internal/ocr outputs (ocr.Document / ocr.PageOut) into fields.Page / Word / Line / Box and DocumentModel,
// following app/services/ocr/layout.py semantics.

// MeanConfidence returns the mean of finite non-nil confidences rounded to 4 places,
// or nil when no finite value is present. Port of app/services/ocr/layout.py:mean_confidence.
func MeanConfidence(values []*float64) *float64 {
	var present []float64
	for _, v := range values {
		if v != nil && isFinite(*v) {
			present = append(present, *v)
		}
	}
	if len(present) == 0 {
		return nil
	}
	out := pyRound(pySum(present)/float64(len(present)), 4)
	return &out
}

// LinesFromRawWords groups consecutive RawWords sharing the same (block, paragraph, line)
// tuple into reading-order Lines with clamped 6-decimal normalized boxes.
// Port of app/services/ocr/layout.py:lines_from_raw.
func LinesFromRawWords(raw []RawWord, pageW, pageH int, withWords bool) []Line {
	if len(raw) == 0 {
		return []Line{}
	}
	var lines []Line
	i := 0
	for i < len(raw) {
		grp := raw[i].Group
		j := i + 1
		for j < len(raw) && raw[j].Group == grp {
			j++
		}
		members := raw[i:j]
		words := make([]Word, len(members))
		texts := make([]string, len(members))
		confs := make([]*float64, len(members))
		boxes := make([]*Box, len(members))
		for pos, rw := range members {
			var conf *float64
			if rw.Confidence != nil && isFinite(*rw.Confidence) {
				c := *rw.Confidence
				conf = &c
			}
			box := BoxFromPixels(float64(rw.Left), float64(rw.Top), float64(rw.Width), float64(rw.Height), pageW, pageH)
			words[pos] = Word{
				Index:      pos,
				Text:       rw.Text,
				Confidence: conf,
				Box:        box,
			}
			texts[pos] = rw.Text
			confs[pos] = conf
			boxes[pos] = box
		}
		var lineWords []Word
		if withWords {
			lineWords = words
		} else {
			lineWords = []Word{}
		}
		lines = append(lines, Line{
			Index:      len(lines),
			Text:       strings.Join(texts, " "),
			Confidence: MeanConfidence(confs),
			Box:        unionBoxes(boxes),
			Words:      lineWords,
		})
		i = j
	}
	return lines
}

// RenumberLines orders lines top-to-bottom then left-to-right (unboxed lines last)
// and assigns sequential Index values. Port of app/services/ocr/layout.py:renumber.
func RenumberLines(lines []Line) []Line {
	ordered := make([]Line, len(lines))
	copy(ordered, lines)
	sort.SliceStable(ordered, func(i, j int) bool {
		yi, xi := math.Inf(1), 0.0
		if ordered[i].Box != nil {
			yi, xi = ordered[i].Box.Y, ordered[i].Box.X
		}
		yj, xj := math.Inf(1), 0.0
		if ordered[j].Box != nil {
			yj, xj = ordered[j].Box.Y, ordered[j].Box.X
		}
		if yi != yj {
			return yi < yj
		}
		return xi < xj
	})
	for pos := range ordered {
		ordered[pos].Index = pos
	}
	return ordered
}

// NativeLinesFromText builds unboxed Lines (and Words when withWords is true) from
// plain native PDF text, matching Python's pdf.py behavior when boxes are unavailable.
func NativeLinesFromText(text string, withWords bool) []Line {
	if text == "" {
		return []Line{}
	}
	var lines []Line
	for _, rawLine := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		rawLine = strings.ReplaceAll(rawLine, "\r", "")
		tokens := pyFields(rawLine)
		if len(tokens) == 0 {
			continue
		}
		var words []Word
		if withWords {
			words = make([]Word, len(tokens))
			for i, tok := range tokens {
				words[i] = Word{
					Index:      i,
					Text:       tok,
					Confidence: nil,
					Box:        nil,
				}
			}
		} else {
			words = []Word{}
		}
		lines = append(lines, Line{
			Index:      len(lines),
			Text:       strings.Join(tokens, " "),
			Confidence: nil,
			Box:        nil,
			Words:      words,
		})
	}
	return lines
}

// PageFromOCRPageOut adapts an existing ocr.PageOut (from (*ocr.Tesseract).Read)
// into a fields.Page. Boxes are clamped/rounded to 6 places, confidences rounded to 4,
// and unboxed native lines without WordOut entries are tokenized into unboxed Words so
// DocumentModel still builds line segments for inline labels.
func PageFromOCRPageOut(p ocr.PageOut) Page {
	lines := make([]Line, 0, len(p.Lines))
	for _, lo := range p.Lines {
		words := make([]Word, 0, len(lo.Words))
		if len(lo.Words) > 0 {
			for _, wo := range lo.Words {
				words = append(words, Word{
					Index:      wo.Index,
					Text:       wo.Text,
					Confidence: roundConfPtr(wo.Confidence),
					Box:        boxFromOCRBoxOut(wo.BoundingBox),
				})
			}
		} else if lo.Text != "" {
			// Native PDF pages (or line-detail pages) may omit WordOut; tokenize so
			// DocumentModel.from_pages still emits a single unboxed Segment per line.
			for i, tok := range pyFields(lo.Text) {
				words = append(words, Word{
					Index:      i,
					Text:       tok,
					Confidence: nil,
					Box:        nil,
				})
			}
		}
		box := boxFromOCRBoxOut(lo.BoundingBox)
		if box == nil && len(words) > 0 {
			wboxes := make([]*Box, len(words))
			for i, w := range words {
				wboxes[i] = w.Box
			}
			box = unionBoxes(wboxes)
		}
		lines = append(lines, Line{
			Index:      lo.Index,
			Text:       lo.Text,
			Confidence: roundConfPtr(lo.Confidence),
			Box:        box,
			Words:      words,
		})
	}
	// If PageOut came from detail="page" with Text only and empty Lines, fallback to native lines.
	if len(lines) == 0 && pyStrip(p.Text) != "" {
		lines = NativeLinesFromText(p.Text, true)
	}
	warnings := make([]string, len(p.Warnings))
	copy(warnings, p.Warnings)
	return Page{
		Page:            p.Page,
		Method:          p.Method,
		Status:          p.Status,
		Text:            p.Text,
		Confidence:      roundConfPtr(p.Confidence),
		Lines:           lines,
		Warnings:        warnings,
		RotationApplied: p.RotationApplied,
	}
}

// PagesFromOCRDocument converts an *ocr.Document into []fields.Page.
func PagesFromOCRDocument(doc *ocr.Document) []Page {
	if doc == nil {
		return nil
	}
	pages := make([]Page, len(doc.Pages))
	for i, p := range doc.Pages {
		pages[i] = PageFromOCRPageOut(p)
	}
	return pages
}

// DocumentModelFromOCRDocument converts an *ocr.Document into a *DocumentModel.
func DocumentModelFromOCRDocument(doc *ocr.Document) *DocumentModel {
	return DocumentModelFromPages(PagesFromOCRDocument(doc))
}

func boxFromOCRBoxOut(b *ocr.BoxOut) *Box {
	if b == nil {
		return nil
	}
	return BoxClamped(b.X, b.Y, b.Width, b.Height)
}

func roundConfPtr(v *float64) *float64 {
	if v == nil || !isFinite(*v) {
		return nil
	}
	r := pyRound(*v, 4)
	return &r
}

func unionBoxes(boxes []*Box) *Box {
	var merged *Box
	for _, b := range boxes {
		if b == nil {
			continue
		}
		if merged == nil {
			cp := *b
			merged = &cp
		} else {
			u := merged.Union(*b)
			merged = &u
		}
	}
	return merged
}
