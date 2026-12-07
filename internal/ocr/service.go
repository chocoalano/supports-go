// Port of app/services/ocr/service.py: one request in, one array of pages out.
//
// What decides how a PDF page is read, in mode=auto:
//
//   - it has a text layer of at least NativeMinChars visible characters: that text is the answer
//     (native) - a page number on a scan is a text layer, and the page is still a picture;
//   - ...and pictures cover a real share of it: the words of the text layer are painted out of a
//     render and the rest is read by the engine (hybrid), keeping only readable words;
//   - anything else is read as a picture (ocr).
//
// mode=native never reads a picture and mode=ocr never trusts a text layer.
package ocr

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"os"
	"strings"
	"unicode"

	"github.com/esas/supports-go/internal/apperr"
)

const (
	hybridImageCoverage = 0.15 // pictures covering this much of a page are looked into
	hybridMinConfidence = 0.60 // a word read from a picture on a text page must be this sure
	maxLanguages        = 4
	turnTrusted         = 0.80 // a turned page reading this well is not second-guessed
	turnMargin          = 0.03 // else the page as it was must read this much better to win
)

// acceptedTypes are the declared Content-Types not refused outright. Not a boundary - the
// signature and the decoder are - but a caller that says image/jpeg is told so at once.
var acceptedTypes = map[string]bool{"image/png": true, "application/pdf": true, "application/x-pdf": true, "application/octet-stream": true}

// Params are a request's parameters, checked. PageFrom and PageTo are nil when not sent.
type Params struct {
	Languages []string
	Detail    string
	Mode      string
	PageFrom  *big.Int
	PageTo    *big.Int
}

// Parameters checks everything that can be checked without the document. languages is the form
// field as sent ("" when it was not).
func (t *Tesseract) Parameters(languages, detail, mode string, from, to *big.Int) (Params, error) {
	if from != nil && to != nil && from.Cmp(to) > 0 {
		return Params{}, invalidRequest("page_from must not be greater than page_to.").
			With("field", "page_from").With("page_from", from).With("page_to", to)
	}
	var requested []string
	for _, item := range strings.Split(strings.ReplaceAll(languages, "+", ","), ",") {
		if item = strings.ToLower(strings.TrimFunc(item, pySpace)); item != "" {
			requested = append(requested, item)
		}
	}
	if len(requested) == 0 {
		requested = t.cfg.DefaultLangs
	}
	var codes []string
	seen := map[string]bool{}
	for _, c := range requested {
		if !seen[c] {
			seen[c] = true
			codes = append(codes, c)
		}
	}
	if len(codes) == 0 || len(codes) > maxLanguages {
		return Params{}, invalidRequest(fmt.Sprintf("languages must name between 1 and %d languages.", maxLanguages)).With("field", "languages")
	}
	allowed := map[string]bool{}
	for _, c := range t.cfg.AllowedLangs {
		allowed[c] = true
	}
	var outside []string
	for _, c := range codes {
		if !allowed[c] {
			if r := []rune(c); len(r) > 16 {
				c = string(r[:16])
			}
			outside = append(outside, c)
		}
	}
	if len(outside) > 0 {
		return Params{}, apperr.New(422, "language_not_supported", "That language is not supported by this service.").
			With("languages", outside).With("allowed", t.cfg.AllowedLangs)
	}
	return Params{Languages: codes, Detail: detail, Mode: mode, PageFrom: from, PageTo: to}, nil
}

// Accepts refuses, before the upload is looked at, a declared type or a language whose data is
// not installed.
func (t *Tesseract) Accepts(ctx context.Context, contentType string, params Params) error {
	declared, _, _ := strings.Cut(contentType, ";")
	if declared = strings.ToLower(strings.TrimFunc(declared, unicode.IsSpace)); declared != "" && !acceptedTypes[declared] {
		return unsupportedMedia()
	}
	installed, err := t.installed(ctx)
	if err != nil {
		return err
	}
	var missing []string
	for _, c := range params.Languages {
		if !installed[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return languageDataMissing().With("languages", missing)
	}
	return nil
}

// Identify says what the document is from its first bytes, and refuses parameters that do not
// apply to that kind.
func (t *Tesseract) Identify(head []byte, params Params) (string, error) {
	kind, err := sniff(head)
	if err != nil {
		return "", err
	}
	if kind == "png" {
		if params.Mode == "native" {
			return "", invalidRequest("mode=native applies to PDF only; a PNG has no text layer.").With("field", "mode")
		}
		one := big.NewInt(1)
		if (params.PageFrom != nil && params.PageFrom.Cmp(one) != 0) || (params.PageTo != nil && params.PageTo.Cmp(one) != 0) {
			return "", invalidRequest("A PNG is one page; page_from and page_to may only be 1.").With("field", "page_from")
		}
	}
	return kind, nil
}

// budget is what this request may still render and still send to the engine.
type budget struct {
	pixels, used      int64
	ocrPages, ocrUsed int
}

func (b *budget) allows(pixels *big.Int) bool {
	return pixels.IsInt64() && pixels.Int64() <= b.pixels-b.used
}

func (b *budget) spend(pixels *big.Int) {
	b.used += pixels.Int64()
	b.ocrUsed++
}

// Read reads the document at path (of the kind Identify named). ctx carries the deadline
// (WithDeadline) and the client's departure; every refusal is an *apperr.Error and there is no
// partial result.
func (t *Tesseract) Read(ctx context.Context, path, kind string, params Params) (*Document, error) {
	doc := &Document{FileType: kind, Engine: t.Name(), EngineVersion: t.Version(ctx)}
	if kind == "png" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		gray, err := decodePNG(data, t.cfg.MaxImagePixels)
		if err != nil {
			return nil, err
		}
		if err := checkpoint(ctx); err != nil {
			return nil, err
		}
		page, err := t.readPicture(ctx, 1, gray, params, nil)
		if err != nil {
			return nil, err
		}
		doc.Pages, doc.TotalPages, doc.PageFrom, doc.PageTo = []PageOut{page}, 1, 1, 1
		return doc, nil
	}

	pdf, err := openPDF(ctx, t.cfg, path)
	if err != nil {
		return nil, err
	}
	defer pdf.Close()

	total := big.NewInt(int64(pdf.pages))
	first, last := big.NewInt(1), total
	if params.PageFrom != nil {
		first = params.PageFrom
	}
	if params.PageTo != nil {
		last = params.PageTo
	}
	if first.Cmp(total) > 0 || last.Cmp(total) > 0 {
		return nil, invalidRequest(fmt.Sprintf("The document has %d pages.", pdf.pages)).With("field", "page_to").With("total_pages", pdf.pages)
	}
	from, to := int(first.Int64()), int(last.Int64())
	if count := to - from + 1; count > t.cfg.MaxPDFPages {
		return nil, tooLarge(fmt.Sprintf("Reading %d pages at once exceeds the maximum of %d; use page_from and page_to.", count, t.cfg.MaxPDFPages), "pdf_pages").
			With("max", t.cfg.MaxPDFPages)
	}
	spent := &budget{pixels: t.cfg.MaxCumPixels, ocrPages: t.cfg.MaxOCRPages}
	if params.Mode == "ocr" && to-from+1 > spent.ocrPages {
		// Every page goes to the engine, so this is known from the count: refused before a
		// second of it has been spent on a request that cannot be served.
		return nil, t.tooManyForTheEngine()
	}

	doc.TotalPages, doc.PageFrom, doc.PageTo, doc.Pages = pdf.pages, from, to, []PageOut{}
	for number := from; number <= to; number++ {
		if err := checkpoint(ctx); err != nil {
			return nil, err
		}
		page, err := t.readPDFPage(ctx, pdf, number, params, spent)
		if err != nil {
			return nil, err
		}
		doc.Pages = append(doc.Pages, page)
	}
	doc.RenderedPixels = spent.used
	return doc, nil
}

func (t *Tesseract) tooManyForTheEngine() error {
	return tooLarge(fmt.Sprintf("More than %d pages of this document would need the OCR engine; read fewer pages at a time with page_from and page_to.", t.cfg.MaxOCRPages), "ocr_pages").
		With("max", t.cfg.MaxOCRPages)
}

func (t *Tesseract) readPDFPage(ctx context.Context, pdf *pdfDocument, number int, params Params, spent *budget) (PageOut, error) {
	index := number - 1
	info, err := pdf.info(index)
	if err != nil {
		return PageOut{}, err
	}
	if params.Mode == "ocr" {
		return t.renderAndRead(ctx, pdf, number, info, params, spent, nil)
	}
	native, err := pdf.native(index)
	if err != nil {
		return PageOut{}, err
	}
	var warnings []string
	if len(native.lines) > 0 && !native.boxed {
		warnings = append(warnings, "Positions are unavailable for this page's text layer.")
	}
	asText := func() PageOut { return newPage(number, "native", native.lines, warnings, 0) }

	if params.Mode == "native" {
		if native.visible == 0 {
			warnings = append(warnings, "The page has no text layer; mode=native does not read pictures. Use mode=auto or mode=ocr.")
		}
		return asText(), nil
	}
	if native.visible < t.cfg.NativeMinChars {
		if native.visible > 0 {
			warnings = append(warnings, fmt.Sprintf("The text layer has only %d visible characters; the page was read as a picture.", native.visible))
		}
		return t.renderAndRead(ctx, pdf, number, info, params, spent, warnings)
	}
	if info.ImageCoverage >= hybridImageCoverage {
		if !native.boxed {
			// Nothing can be painted out, so the engine would read every line of text again.
			warnings = append(warnings, "Pictures on this page were not read: its text layer has no positions, so "+
				"the text could not be kept out of the picture and would be read twice.")
			return asText(), nil
		}
		extra, attempted, err := t.readPicturesOnTextPage(ctx, pdf, index, info, native.lines, params, spent)
		if err != nil {
			return PageOut{}, err
		}
		if !attempted {
			warnings = append(warnings, "Pictures on this page were not read: rendering it would exceed a size limit, "+
				"or this request has already used its pages for the OCR engine.")
		} else if len(extra) > 0 {
			return newPage(number, "hybrid", renumber(append(native.lines, extra...)), warnings, 0), nil
		}
	}
	return asText(), nil
}

func (t *Tesseract) renderAndRead(ctx context.Context, pdf *pdfDocument, number int, info pageInfo, params Params, spent *budget, warnings []string) (PageOut, error) {
	limit := t.cfg.MaxPagePixels
	dpi, ok := t.renderDPI(info)
	if !ok {
		return PageOut{}, tooLarge(fmt.Sprintf("Page %d would render at %s pixels at %d dpi, and at %d dpi, the lowest it is read at, still more than %d.",
			number, renderPixels(info, t.cfg.RenderDPI), t.cfg.RenderDPI, t.cfg.EffectiveMinRenderDPI(), limit), "rendered_pixels").
			With("page", number).With("max", limit)
	}
	pixels := renderPixels(info, dpi)
	if dpi < t.cfg.RenderDPI {
		warnings = append(warnings, fmt.Sprintf("Page %d was rendered at %d dpi instead of %d: at the full resolution it would exceed %d pixels.",
			number, dpi, t.cfg.RenderDPI, limit))
	}
	if !spent.allows(pixels) {
		return PageOut{}, tooLarge("The pages of this request would render more pixels than one request may.", "cumulative_rendered_pixels").
			With("max", t.cfg.MaxCumPixels)
	}
	if spent.ocrUsed >= spent.ocrPages {
		return PageOut{}, t.tooManyForTheEngine()
	}
	if err := checkpoint(ctx); err != nil {
		return PageOut{}, err
	}
	spent.spend(pixels)
	gray, err := pdf.render(number-1, dpi, nil, limit)
	if err != nil {
		return PageOut{}, err
	}
	return t.readPicture(ctx, number, gray, params, warnings)
}

// readPicturesOnTextPage returns the lines found in what the text layer does not cover;
// attempted is false when a limit did not allow looking.
func (t *Tesseract) readPicturesOnTextPage(ctx context.Context, pdf *pdfDocument, index int, info pageInfo, native []LineOut, params Params, spent *budget) ([]LineOut, bool, error) {
	dpi, ok := t.renderDPI(info)
	if !ok {
		return nil, false, nil
	}
	pixels := renderPixels(info, dpi)
	if !spent.allows(pixels) || spent.ocrUsed >= spent.ocrPages {
		return nil, false, nil
	}
	var covered []*BoxOut
	for _, line := range native {
		for _, w := range line.Words {
			if w.BoundingBox != nil {
				covered = append(covered, w.BoundingBox)
			}
		}
	}
	if err := checkpoint(ctx); err != nil {
		return nil, false, err
	}
	spent.spend(pixels)
	rendered, err := pdf.render(index, dpi, covered, t.cfg.MaxPagePixels)
	if err != nil {
		return nil, false, err
	}
	gray := prepare(rendered)
	raw, err := t.recognize(ctx, gray, params.Languages, 3)
	if err != nil {
		return nil, false, err
	}
	var kept []Word
	for _, w := range raw {
		if w.Confidence != nil && *w.Confidence >= hybridMinConfidence && alnumCount(w.Text) >= 2 {
			kept = append(kept, w)
		}
	}
	return linesFromRaw(kept, gray.W, gray.H), true, nil
}

func (t *Tesseract) readPicture(ctx context.Context, number int, gray *grayImage, params Params, warnings []string) (PageOut, error) {
	gray = prepare(gray)
	degrees := 0
	if t.cfg.AutoRotate {
		var err error
		if degrees, err = t.detectRotation(ctx, gray); err != nil {
			return PageOut{}, err
		}
	}
	turned := rotateClockwise(gray, degrees)
	lines, err := t.readUpright(ctx, turned, params)
	if err != nil {
		return PageOut{}, err
	}
	rotation := degrees
	// The orientation guess is weakest where the page has least to show it, and a wrong turn is
	// read as nonsense with full diligence: a turn whose reading is not good is checked against
	// the page as it was.
	if degrees != 0 && readingQuality(lines) < turnTrusted {
		asUploaded, err := t.readUpright(ctx, gray, params)
		if err != nil {
			return PageOut{}, err
		}
		if readingQuality(asUploaded) >= readingQuality(lines)+turnMargin {
			lines, rotation = asUploaded, 0
		}
	}
	return newPage(number, "ocr", lines, warnings, rotation), nil
}

func (t *Tesseract) readUpright(ctx context.Context, gray *grayImage, params Params) ([]LineOut, error) {
	if err := checkpoint(ctx); err != nil {
		return nil, err
	}
	level, inverse, err := deskew(gray)
	if err != nil {
		return nil, err
	}
	raw, err := t.recognize(ctx, level, params.Languages, 3)
	if err != nil {
		return nil, err
	}
	if inverse != nil { // read on the straightened page, answered on the page as it was
		raw = mapBack(raw, inverse, gray.W, gray.H)
	}
	return linesFromRaw(raw, gray.W, gray.H), nil
}

// renderPixels counts in big integers: a page may declare any size.
func renderPixels(info pageInfo, dpi int) *big.Int {
	scale := float64(dpi) / 72.0
	side := func(points float64) *big.Int {
		n, _ := big.NewFloat(math.Ceil(points * scale)).Int(nil)
		if n == nil { // the product overflowed to infinity
			n = new(big.Int).Lsh(big.NewInt(1), 1024)
		}
		return n
	}
	return new(big.Int).Mul(side(info.WidthPt), side(info.HeightPt))
}

// renderDPI is the configured resolution, or the highest lower one that keeps the page under the
// pixel limit; false when that is below the floor. A page read too coarsely is read wrong.
func (t *Tesseract) renderDPI(info pageInfo) (int, bool) {
	wanted, limit := t.cfg.RenderDPI, big.NewInt(t.cfg.MaxPagePixels)
	if renderPixels(info, wanted).Cmp(limit) <= 0 {
		return wanted, true
	}
	area := math.Max(info.WidthPt*info.HeightPt, 1.0)
	floor := t.cfg.EffectiveMinRenderDPI()
	dpi := min(wanted-1, int(math.Floor(math.Sqrt(float64(t.cfg.MaxPagePixels)/area)*72.0)))
	for dpi >= floor && renderPixels(info, dpi).Cmp(limit) > 0 {
		dpi--
	}
	return dpi, dpi >= floor
}
