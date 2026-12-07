// Port of DocumentSession (app/services/ocr/service.py): the document as read, with the means to
// look at a place on it again. A second look is a different question to the engine than the first
// - one value, enlarged, in a frame of paper - and that is what makes two answers that agree into
// evidence. Nothing is kept beyond the request, and what it renders counts against the same pixel
// budget as the first reading.
package ocr

import (
	"context"
	"image"
	"math"
	"os"
	"strings"
	"time"
)

const (
	rereadTime            = 15 * time.Second
	rereadPagesKept       = 2
	calibrationWords      = 600
	calibrationConfidence = 0.80
	rereadPadX            = 0.005
	rereadPadY            = 0.5
	rereadBorder          = 12
	cropMargin            = 4
)

// Session looks again at pages of one document. It is used by one request and is not safe for
// concurrent use.
type Session struct {
	engine       *Tesseract
	path, kind   string
	doc          *Document
	upright      map[int]*grayImage
	kept         []int // pages in upright, oldest first
	calibrations map[int]*Calibration
	rendered     int64
}

// NewSession is for the document at path as Read returned it; path must still exist.
func (t *Tesseract) NewSession(path, kind string, doc *Document) *Session {
	return &Session{engine: t, path: path, kind: kind, doc: doc, rendered: doc.RenderedPixels,
		upright: map[int]*grayImage{}, calibrations: map[int]*Calibration{}}
}

// Reread is the text of box on page, read alone; "" when nothing could be read there.
func (s *Session) Reread(ctx context.Context, page int, box BoxOut, languages []string, scale float64) (string, error) {
	ctx, cancel := WithDeadline(ctx, rereadTime)
	defer cancel()
	gray, err := s.page(ctx, page)
	if gray == nil || err != nil {
		return "", err
	}
	crop, err := cropForReread(gray, box, scale)
	if crop == nil || err != nil {
		return "", err
	}
	words, err := s.engine.recognize(ctx, crop, languages, 7)
	if err != nil {
		return "", err
	}
	texts := make([]string, len(words))
	for i, w := range words {
		texts[i] = w.Text
	}
	return strings.TrimFunc(strings.Join(texts, " "), pySpace), nil
}

// Glyphs says what the shapes of the look-alike characters of text, one word standing at box,
// allow them to be. The yardstick is the page itself. Nil when the page cannot be looked at or
// the word cannot be measured mark for mark.
func (s *Session) Glyphs(ctx context.Context, page int, box BoxOut, text string) ([]Evidence, error) {
	ctx, cancel := WithDeadline(ctx, rereadTime)
	defer cancel()
	gray, err := s.page(ctx, page)
	if gray == nil || err != nil {
		return nil, err
	}
	crop := cropWord(gray, box)
	if crop == nil {
		return nil, nil
	}
	return Inspect(crop, text, &InspectOpts{Calibration: s.calibration(page, gray)}), nil
}

func (s *Session) asRead(number int) *PageOut {
	for i := range s.doc.Pages {
		if s.doc.Pages[i].Page == number {
			return &s.doc.Pages[i]
		}
	}
	return nil
}

func (s *Session) calibration(number int, gray *grayImage) *Calibration {
	if found, ok := s.calibrations[number]; ok {
		return found
	}
	calibration := NewCalibration()
	seen := 0
	if page := s.asRead(number); page != nil {
		for _, line := range page.Lines {
			for _, word := range line.Words {
				if seen++; seen > calibrationWords {
					break
				}
				// A text layer has no shapes; a doubtful reading teaches nothing.
				if word.Confidence == nil || *word.Confidence < calibrationConfidence || word.BoundingBox == nil {
					continue
				}
				if crop := cropWord(gray, *word.BoundingBox); crop != nil {
					calibration.Add(crop, word.Text)
				}
			}
		}
	}
	s.calibrations[number] = calibration
	return calibration
}

// page is the upright picture of a page as it was read, or nil when it cannot be had again.
func (s *Session) page(ctx context.Context, number int) (*grayImage, error) {
	if gray, ok := s.upright[number]; ok {
		return gray, nil
	}
	page := s.asRead(number)
	if page == nil {
		return nil, nil
	}
	cfg := s.engine.cfg
	var gray *grayImage
	if s.kind == "png" {
		data, err := os.ReadFile(s.path)
		if err != nil {
			return nil, err
		}
		if gray, err = decodePNG(data, cfg.MaxImagePixels); err != nil {
			return nil, err
		}
	} else {
		pdf, err := openPDF(ctx, cfg, s.path)
		if err != nil {
			return nil, err
		}
		defer pdf.Close()
		info, err := pdf.info(number - 1)
		if err != nil {
			return nil, err
		}
		dpi, ok := s.engine.renderDPI(info)
		if !ok {
			return nil, nil
		}
		pixels := renderPixels(info, dpi)
		if !pixels.IsInt64() || pixels.Int64() > cfg.MaxCumPixels-s.rendered {
			return nil, nil
		}
		s.rendered += pixels.Int64()
		if gray, err = pdf.render(number-1, dpi, nil, cfg.MaxPagePixels); err != nil {
			return nil, err
		}
	}
	gray = rotateClockwise(prepare(gray), page.RotationApplied)
	if len(s.kept) >= rereadPagesKept {
		delete(s.upright, s.kept[0])
		s.kept = s.kept[1:]
	}
	s.upright[number] = gray
	s.kept = append(s.kept, number)
	return gray, nil
}

// cropWord is a word's own pixels with a few pixels of paper around them, nil when there are none.
func cropWord(gray *grayImage, box BoxOut) *image.Gray {
	x0 := max(0, int(box.X*float64(gray.W))-cropMargin)
	x1 := min(gray.W, int(math.RoundToEven((box.X+box.Width)*float64(gray.W)))+cropMargin)
	y0 := max(0, int(box.Y*float64(gray.H))-cropMargin)
	y1 := min(gray.H, int(math.RoundToEven((box.Y+box.Height)*float64(gray.H)))+cropMargin)
	if x1-x0 < 2 || y1-y0 < 2 {
		return nil
	}
	out := image.NewGray(image.Rect(0, 0, x1-x0, y1-y0))
	for y := y0; y < y1; y++ {
		copy(out.Pix[(y-y0)*out.Stride:], gray.Pix[y*gray.W+x0:y*gray.W+x1])
	}
	return out
}

// rereadRegion is the boxed part of an upright page with a margin around it, nil when empty.
func rereadRegion(gray *grayImage, box BoxOut) *grayImage {
	width, height := float64(gray.W), float64(gray.H)
	padY := float64(box.Height * rereadPadY)
	x0 := max(0, int(math.RoundToEven((box.X-rereadPadX)*width)))
	x1 := min(gray.W, int(math.RoundToEven((box.X+box.Width+rereadPadX)*width)))
	y0 := max(0, int(math.RoundToEven((box.Y-padY)*height)))
	y1 := min(gray.H, int(math.RoundToEven((box.Y+box.Height+padY)*height)))
	if x1-x0 < 2 || y1-y0 < 2 {
		return nil
	}
	piece := newGray(x1-x0, y1-y0)
	for y := y0; y < y1; y++ {
		copy(piece.Pix[(y-y0)*piece.W:], gray.Pix[y*gray.W+x0:y*gray.W+x1])
	}
	return piece
}
