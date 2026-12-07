package httpapi

// Port of app/api/routes/ocr.py, app/api/admission.py and OcrExtractForm. The reading itself is
// internal/ocr. The order of the refusals is the baseline's: admission (declared size, full
// queue), the form, the key and its rate, OCR disabled, the fields, the parameters, the declared
// type and the languages, the upload, the document.

import (
	"context"
	"errors"
	"io"
	"math"
	"math/big"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/esas/supports-go/internal/admission"
	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/ocr"
	"github.com/esas/supports-go/internal/pyjson"
)

const ocrSchemaVersion = "1.0"

type ocrResponse struct {
	Success   bool          `json:"success"`
	RequestID string        `json:"request_id"`
	Data      []ocr.PageOut `json:"data"`
	Meta      ocrMeta       `json:"meta"`
}

func (ocrResponse) OpenAPIName() string { return "OcrResponse" }

type ocrMeta struct {
	SchemaVersion    string   `json:"schema_version"`
	FileType         string   `json:"file_type" oa:"enum=png|pdf"`
	TotalPages       int      `json:"total_pages"`
	ProcessedPages   int      `json:"processed_pages"`
	PageFrom         int      `json:"page_from"`
	PageTo           int      `json:"page_to"`
	Languages        []string `json:"languages"`
	Detail           string   `json:"detail" oa:"enum=page|line|word"`
	Mode             string   `json:"mode" oa:"enum=auto|native|ocr"`
	ProcessingTimeMS int      `json:"processing_time_ms"`
	Engine           string   `json:"engine"`
	EngineVersion    string   `json:"engine_version"`
	Status           string   `json:"status" oa:"enum=completed|no_text"`
}

func (ocrMeta) OpenAPIName() string { return "MetaOut" }

// ocrReader is what the extract route needs of the engine (*ocr.Tesseract).
type ocrReader interface {
	Parameters(languages, detail, mode string, from, to *big.Int) (ocr.Params, error)
	Accepts(ctx context.Context, contentType string, params ocr.Params) error
	Identify(head []byte, params ocr.Params) (string, error)
	Read(ctx context.Context, path, kind string, params ocr.Params) (*ocr.Document, error)
	NewSession(path, kind string, doc *ocr.Document) *ocr.Session
}

func ocrDisabled() *apperr.Error {
	return apperr.New(http.StatusServiceUnavailable, "ocr_disabled", "OCR is disabled on this service.")
}

func ocrRequestTooLarge(limit int64) *apperr.Error {
	return apperr.New(http.StatusRequestEntityTooLarge, "payload_too_large", "The request is larger than this service accepts.").
		With("limit", "request_bytes").With("max", limit)
}

func ocrQueueFull(wait time.Duration) *apperr.Error {
	seconds := max(1, int(math.Ceil(wait.Seconds())))
	return apperr.New(http.StatusServiceUnavailable, "busy", "The OCR queue is full; try again shortly.").
		With("retry_after_seconds", seconds).WithRetryAfter(seconds)
}

// ocrAdmission is decided from the request's head, before any of its body is taken in.
func (s *server) ocrAdmission(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.Settings.OCR.Enabled {
			next(w, r) // the route says why not, in its own words
			return
		}
		limit := s.Settings.OCR.MaxRequestBytes()
		var refusal *apperr.Error
		if r.ContentLength > limit {
			refusal = ocrRequestTooLarge(limit)
		} else if s.ocrGate.Full() {
			refusal = ocrQueueFull(s.Settings.OCR.Gate.QueueTimeout)
		}
		if refusal != nil {
			w.Header().Set("Connection", "close")
			writeError(w, refusal)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit) // a body that does not say how long it is
		next(w, r)
	}
}

var (
	ocrIntegerRE = regexp.MustCompile(`^[+-]?[0-9]+(_[0-9]+)*(\.0+)?$`)
	ocrFields    = map[string]bool{"file": true, "languages": true, "detail": true, "mode": true, "page_from": true, "page_to": true}
)

type ocrExtractForm struct {
	file                    *upload
	languages, detail, mode string
	from, to                *big.Int
}

// formCheck collects a closed form's refusals, in the shapes the baseline writes them.
type formCheck struct {
	f       *form
	invalid []fieldError
}

// echo is the baseline echoing its file object where a file stands for text; the name is enough.
func (c *formCheck) echo(name string) any {
	if v, ok := c.f.Fields[name]; ok {
		return v
	}
	if filename, ok := c.f.Strays[name]; ok {
		return map[string]any{"filename": filename}
	}
	if files := c.f.Files[name]; len(files) > 0 {
		return map[string]any{"filename": last(files).Filename}
	}
	return nil
}

func (c *formCheck) add(kind, name, msg string, input any, ctx map[string]any) {
	c.invalid = append(c.invalid, fieldError{Type: kind, Loc: []any{"body", name}, Msg: msg, Input: input, Ctx: ctx})
}

// missing says a required field was not sent; the baseline echoes the whole form with it.
func (c *formCheck) missing(name string, defaults map[string]any) {
	sent := map[string]any{}
	for key, v := range defaults {
		sent[key] = v
	}
	for _, key := range c.f.Order {
		sent[key] = c.echo(key)
	}
	for key, v := range c.f.Fields {
		sent[key] = v
	}
	c.add("missing", name, "Field required", sent, nil)
}

// file is the uploaded file of a required "file" field.
func (c *formCheck) file(defaults map[string]any) (*upload, error) {
	var text *string // "file" sent as text
	if files := c.f.Files["file"]; len(files) > 0 {
		u := last(files)
		if !u.NotFile {
			return u, nil
		}
		if u.TooLarge || u.Size > maxFieldBytes {
			return nil, &detailError{Status: http.StatusBadRequest, Msg: "Part exceeded maximum size of 1024KB."}
		}
		b, err := os.ReadFile(u.Path)
		if err != nil {
			return nil, apperr.Internal()
		}
		v := string(b)
		text = &v
	} else if v, ok := c.f.Fields["file"]; ok { // urlencoded
		text = &v
	}
	if text != nil {
		c.add("value_error", "file", "Value error, Expected UploadFile, received: <class 'str'>", *text, map[string]any{"error": map[string]any{}})
	} else {
		c.missing("file", defaults)
	}
	return nil, nil
}

// text is an optional string field, "" when it was not sent.
func (c *formCheck) text(name string) string {
	if _, isFile := c.f.Strays[name]; isFile {
		c.add("string_type", name, "Input should be a valid string", c.echo(name), nil)
		return ""
	}
	return c.f.Fields[name]
}

// page is an optional integer field of at least 1.
func (c *formCheck) page(name string) *big.Int {
	if _, isFile := c.f.Strays[name]; isFile {
		c.add("int_type", name, "Input should be a valid integer", c.echo(name), nil)
		return nil
	}
	raw, sent := c.f.Fields[name]
	if !sent {
		return nil
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 4300 {
		c.add("int_parsing_size", name, "Unable to parse input string as an integer, exceeded maximum size", raw, nil)
		return nil
	}
	if !ocrIntegerRE.MatchString(trimmed) {
		c.add("int_parsing", name, "Input should be a valid integer, unable to parse string as an integer", raw, nil)
		return nil
	}
	digits, _, _ := strings.Cut(strings.ReplaceAll(trimmed, "_", ""), ".")
	n, ok := new(big.Int).SetString(strings.TrimPrefix(digits, "+"), 10)
	if !ok || n.Sign() <= 0 {
		c.add("greater_than_equal", name, "Input should be greater than or equal to 1", raw, map[string]any{"ge": 1})
		return nil
	}
	return n
}

// extras is what should not be there, in the order it was sent.
func (c *formCheck) extras(allowed map[string]bool) {
	for _, name := range c.f.Order {
		if !allowed[name] {
			c.add("extra_forbidden", name, "Extra inputs are not permitted", c.echo(name), nil)
		}
	}
}

// parseOCRForm is OcrExtractForm (extra="forbid"): errors in field order, then the extras.
func parseOCRForm(f *form) (out ocrExtractForm, invalid []fieldError, err error) {
	out.detail, out.mode = "line", "auto"
	c := &formCheck{f: f}
	if out.file, err = c.file(map[string]any{"detail": "line", "mode": "auto"}); err != nil {
		return out, nil, err
	}
	out.languages = c.text("languages")
	literal := func(name string, value *string, expected string, allowed ...string) {
		_, isFile := f.Strays[name]
		raw, sent := f.Fields[name]
		if !isFile && !sent {
			return
		}
		for _, a := range allowed {
			if sent && raw == a {
				*value = raw
				return
			}
		}
		c.add("literal_error", name, "Input should be "+expected, c.echo(name), map[string]any{"expected": expected})
	}
	literal("detail", &out.detail, "'page', 'line' or 'word'", "page", "line", "word")
	literal("mode", &out.mode, "'auto', 'native' or 'ocr'", "auto", "native", "ocr")
	out.from = c.page("page_from")
	out.to = c.page("page_to")
	c.extras(ocrFields)
	return out, c.invalid, nil
}

func (s *server) extractOCR(w http.ResponseWriter, r *http.Request) {
	if err := s.readDocument(w, r); err != nil {
		var invalid validationError
		if errors.As(err, &invalid) {
			writeValidation(w, invalid)
			return
		}
		writeError(w, err)
	}
}

type validationError []fieldError

func (validationError) Error() string { return "invalid form" }

// readDocument answers the request, or returns the refusal to be written.
func (s *server) readDocument(w http.ResponseWriter, r *http.Request) error {
	if !s.Settings.OCR.Enabled {
		return ocrDisabled()
	}
	engine, ok := s.OCR.(ocrReader)
	if !ok {
		return apperr.New(http.StatusServiceUnavailable, "ocr_engine_unavailable", "The OCR engine is not installed on this server.").
			With("reason", ocr.ReasonNotInstalled)
	}

	// The upload goes into the request's own private directory: removed with the request, and
	// swept at the next boot if the process dies first. When the directory cannot be made, that
	// is said where the baseline says it, after the parameters.
	workdir, workdirErr := ocr.PrivateDir(s.Settings.OCR.TempDir, "")
	if workdirErr == nil {
		defer os.RemoveAll(workdir)
	}
	f, err := parseForm(r, nil, map[string]int64{"file": s.Settings.OCR.MaxUploadBytes}, workdir)
	if err != nil {
		if e, ok := apperr.As(err); ok && e.Code == "payload_too_large" {
			return ocrRequestTooLarge(s.Settings.OCR.MaxRequestBytes())
		}
		return err
	}
	defer f.cleanup()
	started := time.Now()

	fields, invalid, err := parseOCRForm(f)
	if err != nil {
		return err
	}
	if len(invalid) > 0 {
		return validationError(invalid)
	}
	params, err := engine.Parameters(fields.languages, fields.detail, fields.mode, fields.from, fields.to)
	if err != nil {
		return err
	}
	kind, err := s.checkDocument(r.Context(), engine, fields.file, params, workdirErr)
	if err != nil {
		return err
	}
	release, err := acquireOCR(r.Context(), s.ocrGate, s.Settings.OCR.Gate.QueueTimeout)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := ocr.WithDeadline(r.Context(), s.Settings.OCR.Deadline)
	defer cancel()
	doc, err := engine.Read(ctx, fields.file.Path, kind, params)
	release() // the slot is for the work, not for a slow reader
	if err != nil {
		return err
	}

	payload, err := ocrPayload(RequestID(r.Context()), doc, params, int(time.Since(started).Milliseconds()))
	if err != nil {
		return err
	}
	if max := s.Settings.OCR.MaxResponseBytes; int64(len(payload)) > max {
		return apperr.New(http.StatusRequestEntityTooLarge, "payload_too_large",
			"The extracted text is larger than this service returns; read fewer pages at a time with page_from and page_to.").
			With("limit", "response_bytes").With("max", max)
	}
	w.Header().Set("Content-Type", "application/json")
	send(w, http.StatusOK, payload)
	return nil
}

// checkDocument refuses what can be refused before the document is read, and names its kind.
func (s *server) checkDocument(ctx context.Context, engine ocrReader, file *upload, params ocr.Params, workdirErr error) (string, error) {
	if err := engine.Accepts(ctx, file.ContentType, params); err != nil {
		return "", err
	}
	if workdirErr != nil {
		return "", apperr.New(http.StatusServiceUnavailable, "ocr_engine_unavailable", "The OCR working directory cannot be used on this server.").
			With("reason", ocr.ReasonTempDir)
	}
	limit := s.Settings.OCR.MaxUploadBytes
	if file.TooLarge {
		return "", apperr.New(http.StatusRequestEntityTooLarge, "payload_too_large", "The upload exceeds the maximum of "+big.NewInt(limit).String()+" bytes.").
			With("limit", "upload_bytes").With("max", limit)
	}
	if file.Size == 0 {
		return "", apperr.New(http.StatusUnprocessableEntity, "invalid_upload", "The upload is empty.")
	}
	head, err := readHead(file.Path, 1024)
	if err != nil {
		return "", err
	}
	return engine.Identify(head, params)
}

// acquireOCR takes a slot of an OCR gate, refusing in OCR's own words when the queue is full.
func acquireOCR(ctx context.Context, gate *admission.Gate, wait time.Duration) (func(), error) {
	if gate.Full() {
		return nil, ocrQueueFull(wait)
	}
	return gate.Acquire(ctx)
}

func readHead(path string, n int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, n))
}

// ocrPayload is the answer, serialised once so that the limit is on the bytes that leave. Text
// is written as it is and floats stay floats, as the baseline's serialiser writes them.
func ocrPayload(requestID string, doc *ocr.Document, params ocr.Params, millis int) ([]byte, error) {
	status := "no_text"
	pages := make([]ocr.PageOut, len(doc.Pages))
	for i, page := range doc.Pages {
		if page.Status == "completed" {
			status = "completed"
		}
		lines := []ocr.LineOut{}
		if params.Detail != "page" {
			lines = append(lines, page.Lines...)
			if params.Detail == "line" {
				for j := range lines {
					lines[j].Words = nil // absent, not an empty list
				}
			}
		}
		page.Lines = lines
		pages[i] = page
	}
	response := ocrResponse{Success: true, RequestID: requestID, Data: pages, Meta: ocrMeta{
		SchemaVersion: ocrSchemaVersion, FileType: doc.FileType, TotalPages: doc.TotalPages, ProcessedPages: len(pages),
		PageFrom: doc.PageFrom, PageTo: doc.PageTo, Languages: params.Languages, Detail: params.Detail, Mode: params.Mode,
		ProcessingTimeMS: millis, Engine: doc.Engine, EngineVersion: doc.EngineVersion, Status: status,
	}}
	out, err := pyjson.Marshal(response)
	if err != nil {
		return nil, apperr.Internal()
	}
	return out, nil
}
