// Port of app/services/ocr/pdf_isolated.py (the parent's side of the PDF worker) and of what
// pdf.py does with PDFium's answers. One worker per open document.
//
// A worker that dies or answers in something that is not the protocol is not believed: the
// document is one that could not be read, the worker is killed, and the service carries on. This
// contains a crash or a hang; it does not make PDFium safe.
package ocr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
	"unicode"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/process"
)

const (
	pdfWorkerName  = "fsa-pdfium-worker"
	pdfHeaderLimit = 1 << 20 // the JSON line that starts an answer; what can be large is framed
	pdfCloseGrace  = time.Second
	pdfSlack       = 1e-3 // how far outside 0..1 a rounded fraction of the page may be
)

// pdfWorkerCommand is the configured command, else the worker on PATH or beside this program.
func pdfWorkerCommand(cfg *config.OCRSettings) ([]string, error) {
	command := append([]string(nil), cfg.PDFWorkerCommand...)
	if len(command) == 0 {
		command = []string{pdfWorkerName}
		if _, err := exec.LookPath(pdfWorkerName); err != nil {
			if self, err := os.Executable(); err == nil {
				for _, beside := range []string{filepath.Join("native", pdfWorkerName), pdfWorkerName} {
					if candidate := filepath.Join(filepath.Dir(self), beside); executable(candidate) {
						command[0] = candidate
						break
					}
				}
			}
		}
	}
	path, err := exec.LookPath(command[0])
	if err != nil {
		return nil, err
	}
	if command[0], err = filepath.Abs(path); err != nil { // the child starts in another directory
		return nil, err
	}
	return command, nil
}

func executable(path string) bool {
	_, err := exec.LookPath(path)
	return err == nil
}

type pdfDocument struct {
	ctx      context.Context
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	out      *bufio.Reader
	maxFrame int64
	pages    int

	unwatch func() bool
	watched chan struct{} // closed when the watcher has killed the worker
	mu      sync.Mutex
	dead    bool
}

func openPDF(ctx context.Context, cfg *config.OCRSettings, path string) (*pdfDocument, error) {
	notStarted := unavailable("The PDF reader could not be started.", "pdf_reader_failed_to_start")
	command, err := pdfWorkerCommand(cfg)
	if err != nil {
		return nil, notStarted
	}
	cpu := cfg.PDFWorkerCPUSeconds
	if cpu == 0 {
		cpu = int(cfg.Deadline.Seconds()) + 30
	}
	args := append(command[1:], "--cpu-seconds", strconv.Itoa(cpu), "--memory-mb", strconv.Itoa(cfg.PDFWorkerMemoryMB))
	cmd := exec.Command(command[0], args...)
	cmd.Env = process.SafeEnv("LC_ALL=C") // none of our keys, secrets or settings
	cmd.Dir = filepath.Dir(path)          // the request's own private directory
	process.Isolate(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, notStarted
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, notStarted
	}
	if err := cmd.Start(); err != nil {
		return nil, notStarted
	}
	d := &pdfDocument{ctx: ctx, cmd: cmd, stdin: stdin, out: bufio.NewReaderSize(stdout, 64<<10),
		maxFrame: int64(cfg.PDFMaxFrameMB) << 20, watched: make(chan struct{})}
	d.unwatch = context.AfterFunc(ctx, func() { // time up or client gone: not asked nicely
		d.kill()
		close(d.watched)
	})

	var opened struct {
		Pages *int `json:"pages"`
	}
	if _, err := d.exchange("open", map[string]any{"path": path}, &opened, false, 0); err != nil {
		d.Close()
		return nil, err
	}
	if opened.Pages == nil || *opened.Pages < 0 {
		err := d.fail("pdf_worker_protocol")
		d.Close()
		return nil, err
	}
	d.pages = *opened.Pages
	return d, nil
}

func (d *pdfDocument) kill() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.dead {
		d.dead = true
		process.KillGroup(d.cmd)
	}
}

// Close ends the worker and collects it, however the request ended.
func (d *pdfDocument) Close() {
	if !d.unwatch() {
		<-d.watched
	}
	d.mu.Lock()
	dead := d.dead
	d.mu.Unlock()
	if !dead {
		_, _ = io.WriteString(d.stdin, `{"op":"close"}`+"\n")
	}
	_ = d.stdin.Close()
	waited := make(chan struct{})
	go func() { _ = d.cmd.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(pdfCloseGrace):
		d.kill()
		select {
		case <-waited:
		case <-time.After(process.KillWait):
		}
	}
}

// fail kills the worker and says the document could not be read - or, when it was the deadline
// or the client that ended the worker, says that instead.
func (d *pdfDocument) fail(reason string) error {
	d.kill()
	if err := checkpoint(d.ctx); err != nil {
		return err
	}
	return decodeFailed("The PDF could not be read.").With("reason", reason)
}

// exchange asks one question and reads its answer into result, returning the frame that follows
// it. framed says whether this question's answer may carry one.
func (d *pdfDocument) exchange(op string, fields map[string]any, result any, framed bool, page int) ([]byte, error) {
	d.mu.Lock()
	dead := d.dead
	d.mu.Unlock()
	if dead {
		return nil, d.fail("pdf_parser_failed")
	}
	request := map[string]any{"op": op}
	for k, v := range fields {
		request[k] = v
	}
	line, err := json.Marshal(request)
	if err != nil {
		return nil, d.fail("pdf_worker_protocol")
	}
	if _, err := d.stdin.Write(append(line, '\n')); err != nil {
		return nil, d.fail("pdf_parser_failed")
	}

	var header []byte
	for {
		part, err := d.out.ReadSlice('\n')
		header = append(header, part...)
		if len(header) > pdfHeaderLimit {
			return nil, d.fail("pdf_worker_protocol")
		}
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, d.fail("pdf_parser_failed")
		}
	}
	var head struct {
		OK     bool            `json:"ok"`
		Binary *int64          `json:"binary"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if json.Unmarshal(header, &head) != nil || head.Binary == nil || *head.Binary < 0 || (*head.Binary > d.maxFrame && !framed) {
		return nil, d.fail("pdf_worker_protocol")
	}
	if *head.Binary > d.maxFrame { // not read: the limit is on what this process will hold
		d.kill()
		return nil, tooLarge("A page of this PDF holds more text or pixels than this service takes from its PDF reader in one piece.", "pdf_frame_bytes").
			With("max", d.maxFrame).With("page", page)
	}
	frame := make([]byte, *head.Binary)
	if _, err := io.ReadFull(d.out, frame); err != nil {
		return nil, d.fail("pdf_parser_failed")
	}
	if !head.OK {
		switch head.Error {
		case "password":
			return nil, passwordProtected()
		case "unavailable":
			return nil, unavailable("The PDF reader is not installed on this server.", "pdf_reader_not_installed")
		case "decode":
			return nil, decodeFailed("The PDF could not be read.")
		}
		return nil, d.fail("pdf_parser_failed")
	}
	if len(head.Result) == 0 || head.Result[0] != '{' || json.Unmarshal(head.Result, result) != nil {
		return nil, d.fail("pdf_worker_protocol")
	}
	return frame, nil
}

type pageInfo struct {
	WidthPt, HeightPt float64 // the page as displayed, in PDF points
	ImageCoverage     float64 // the share of it pictures cover: a sum, so never too low
}

func (d *pdfDocument) info(index int) (pageInfo, error) {
	var raw struct {
		Width    *float64 `json:"width_pt"`
		Height   *float64 `json:"height_pt"`
		Coverage *float64 `json:"image_coverage"`
	}
	if _, err := d.exchange("info", map[string]any{"index": index}, &raw, false, index+1); err != nil {
		return pageInfo{}, err
	}
	if raw.Width == nil || raw.Height == nil || raw.Coverage == nil || *raw.Width < 0 || *raw.Height < 0 ||
		*raw.Coverage < 0 || *raw.Coverage > 1 {
		return pageInfo{}, d.fail("pdf_worker_protocol")
	}
	return pageInfo{*raw.Width, *raw.Height, *raw.Coverage}, nil
}

type nativePage struct {
	lines   []LineOut
	visible int // characters that are neither whitespace nor control codes
	boxed   bool
}

// textLayer is the frame of a "native" answer.
type textLayer struct {
	Units    []uint16     `json:"units"` // PDFium's text, in UTF-16
	Boxes    [][]*float64 `json:"boxes"` // left, bottom, right, top of each unit's character
	BBox     []float64    `json:"bbox"`
	Rotation int          `json:"rotation"`
}

func (d *pdfDocument) native(index int) (nativePage, error) {
	var head struct{}
	frame, err := d.exchange("native", map[string]any{"index": index}, &head, true, index+1)
	if err != nil {
		return nativePage{}, err
	}
	var layer textLayer
	if json.Unmarshal(frame, &layer) != nil || len(layer.BBox) != 4 || (layer.Boxes != nil && len(layer.Boxes) != len(layer.Units)) ||
		(layer.Rotation != 0 && layer.Rotation != 90 && layer.Rotation != 180 && layer.Rotation != 270) {
		return nativePage{}, d.fail("pdf_worker_protocol")
	}
	page, ok := assemble(layer)
	if !ok {
		return nativePage{}, d.fail("pdf_parser_failed")
	}
	return page, nil
}

// pySpace is str.isspace: unicode.IsSpace and the four information separators.
func pySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// displayed maps a rectangle in the page's own coordinates (origin bottom left, unrotated) to
// fractions of the page as shown.
func displayed(bbox []float64, rotation int, box []*float64) (*BoxOut, bool) {
	if len(box) != 4 || box[0] == nil || box[1] == nil || box[2] == nil || box[3] == nil {
		return nil, false
	}
	left, bottom, right, top := *box[0], *box[1], *box[2], *box[3]
	if right <= left || top <= bottom {
		return nil, true
	}
	x0, y1 := bbox[0], bbox[3]
	width, height := max(bbox[2]-bbox[0], 1e-9), max(bbox[3]-bbox[1], 1e-9)
	u0, u1 := (left-x0)/width, (right-x0)/width
	v0, v1 := (y1-top)/height, (y1-bottom)/height
	switch rotation {
	case 90:
		u0, u1, v0, v1 = 1-v1, 1-v0, u0, u1
	case 180:
		u0, u1, v0, v1 = 1-u1, 1-u0, 1-v1, 1-v0
	case 270:
		u0, u1, v0, v1 = v0, v1, 1-u1, 1-u0
	}
	return clampedBox(u0, v0, u1-u0, v1-v0), true
}

// assemble makes lines and words of a text layer. false: PDFium gave no box for a character
// that is shown, though it said the text and the characters correspond.
func assemble(layer textLayer) (nativePage, bool) {
	page := nativePage{lines: []LineOut{}, boxed: layer.Boxes != nil}
	var words []WordOut
	var text []rune
	var boxes []*BoxOut
	endWord := func() {
		if len(text) > 0 {
			words = append(words, WordOut{Index: len(words), Text: string(text), BoundingBox: merge(boxes)})
			text, boxes = nil, nil
		}
	}
	endLine := func() {
		endWord()
		if len(words) > 0 {
			page.lines = append(page.lines, lineOf(len(page.lines), words))
			words = nil
		}
	}

	units := layer.Units
	for at := 0; at < len(units); {
		first, r := at, rune(units[at])
		at++
		// A character outside the basic plane is two units; half a pair stays itself and is
		// dropped with the other things that are not text.
		if r >= 0xD800 && r <= 0xDBFF && at < len(units) && units[at] >= 0xDC00 && units[at] <= 0xDFFF {
			r = 0x10000 + (r-0xD800)<<10 + rune(units[at]) - 0xDC00
			at++
		}
		switch {
		case r == '\r' || r == '\n':
			endLine()
		case pySpace(r):
			endWord()
		case unicode.IsPrint(r):
			page.visible++
			var own []*BoxOut
			if page.boxed {
				for i := first; i < at; i++ {
					b, ok := displayed(layer.BBox, layer.Rotation, layer.Boxes[i])
					if !ok {
						return nativePage{}, false
					}
					own = append(own, b)
				}
			}
			text = append(text, r)
			boxes = append(boxes, merge(own))
		}
	}
	endLine()
	return page, true
}

// render is the displayed page as gray at dpi, with whiteOut painted over.
func (d *pdfDocument) render(index, dpi int, whiteOut []*BoxOut, maxPixels int64) (*grayImage, error) {
	boxes := [][4]float64{}
	for _, b := range whiteOut {
		boxes = append(boxes, [4]float64{b.X, b.Y, b.Width, b.Height})
	}
	var head struct {
		Shape []int `json:"shape"`
	}
	frame, err := d.exchange("render", map[string]any{"index": index, "dpi": dpi, "white_out": boxes, "max_pixels": maxPixels}, &head, true, index+1)
	if err != nil {
		return nil, err
	}
	if len(head.Shape) != 2 || head.Shape[0] < 0 || head.Shape[1] < 0 || head.Shape[0]*head.Shape[1] != len(frame) {
		return nil, d.fail("pdf_worker_protocol")
	}
	return &grayImage{W: head.Shape[1], H: head.Shape[0], Pix: frame}, nil
}
