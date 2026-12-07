package httpapi

// Port of app/api/routes/ocr_fields.py and the request side of
// app/services/ocr/fields/service.py. HTTP 200 means the request was processed, not that every
// field was found: that is said field by field in the answer.

import (
	"context"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"time"
	"unicode/utf8"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/fields"
	"github.com/esas/supports-go/internal/ocr"
)

var extractFieldsNames = map[string]bool{"file": true, "schema": true, "languages": true, "options": true, "page_from": true, "page_to": true}

type extractFieldsForm struct {
	file                       *upload
	schema, languages, options string
	from, to                   *big.Int
}

// parseFieldsForm is ExtractFieldsForm (extra="forbid"): errors in field order, then the extras.
func parseFieldsForm(f *form) (out extractFieldsForm, invalid []fieldError, err error) {
	c := &formCheck{f: f}
	if out.file, err = c.file(nil); err != nil {
		return out, nil, err
	}
	_, sent := f.Fields["schema"]
	_, stray := f.Strays["schema"]
	if sent || stray {
		out.schema = c.text("schema")
	} else {
		c.missing("schema", nil)
	}
	out.languages = c.text("languages")
	out.options = c.text("options")
	out.from = c.page("page_from")
	out.to = c.page("page_to")
	c.extras(extractFieldsNames)
	return out, c.invalid, nil
}

// refusal turns a schema or options refusal into the service's error envelope.
func refusal(err error) error {
	var code, message string
	var status int
	var details map[string]any
	var schemaErr *fields.InvalidSchemaError
	var optionsErr *fields.InvalidOptionsError
	switch {
	case errors.As(err, &schemaErr):
		code, status, message, details = schemaErr.Code, schemaErr.StatusCode, schemaErr.Message, schemaErr.Details
	case errors.As(err, &optionsErr):
		code, status, message, details = optionsErr.Code, optionsErr.StatusCode, optionsErr.Message, optionsErr.Details
	default:
		return err
	}
	out := apperr.New(status, code, message)
	for key, value := range details {
		out = out.With(key, value)
	}
	return out
}

// fieldsSummary is what the one log line says about a request: counts, never a value, a label
// or a schema.
type fieldsSummary struct {
	meta     *fields.FieldsMeta
	pages    int
	semantic string
	ocrMS    int
	matchMS  int
}

func (s *server) extractFields(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var summary fieldsSummary
	payload, err := s.readFields(w, r, &summary)

	status, outcome := http.StatusOK, "ok"
	if err != nil {
		var invalid validationError
		var detail *detailError
		switch e, known := apperr.As(err); {
		case errors.As(err, &invalid):
			status, outcome = http.StatusUnprocessableEntity, "invalid_request"
		case known:
			status, outcome = e.Status, e.Code
		case errors.As(err, &detail):
			status, outcome = detail.Status, "invalid_request"
		default:
			status, outcome = http.StatusInternalServerError, "internal_error"
		}
	}
	s.logFields(r.Context(), outcome, status, summary, time.Since(started))

	var invalid validationError
	switch {
	case errors.As(err, &invalid):
		writeValidation(w, invalid)
	case err != nil:
		writeError(w, err)
	default:
		w.Header().Set("Content-Type", "application/json")
		send(w, http.StatusOK, payload)
	}
}

func (s *server) logFields(ctx context.Context, outcome string, status int, summary fieldsSummary, took time.Duration) {
	level := slog.LevelInfo
	if status >= http.StatusInternalServerError {
		level = slog.LevelWarn
	}
	attrs := []slog.Attr{
		slog.String("request_id", RequestID(ctx)), slog.String("caller", Caller(ctx)),
		slog.String("outcome", outcome), slog.Int("status", status),
	}
	if m := summary.meta; m != nil {
		attrs = append(attrs, slog.String("result", string(m.Status)), slog.Int("requested", m.RequestedFields),
			slog.Int("extracted", m.ExtractedFields), slog.Int("derived", m.DerivedFields), slog.Int("unresolved", m.UnresolvedFields))
	}
	if summary.semantic != "" {
		attrs = append(attrs, slog.String("semantic", summary.semantic), slog.Int("pages_read", summary.pages),
			slog.Int("ocr_ms", summary.ocrMS), slog.Int("match_ms", summary.matchMS))
	}
	attrs = append(attrs, slog.Int64("total_ms", took.Milliseconds()))
	if s.Log != nil {
		s.Log.LogAttrs(ctx, level, "ocr.extract_fields", attrs...)
	}
}

// ocrEngine is the engine that can read documents, or why there is none.
func (s *server) ocrEngine() (ocrReader, error) {
	if !s.Settings.OCR.Enabled {
		return nil, ocrDisabled()
	}
	engine, ok := s.OCR.(ocrReader)
	if !ok {
		return nil, apperr.New(http.StatusServiceUnavailable, "ocr_engine_unavailable", "The OCR engine is not installed on this server.").
			With("reason", ocr.ReasonNotInstalled)
	}
	return engine, nil
}

// readFields is the body of a processed request, or the refusal to be written.
func (s *server) readFields(w http.ResponseWriter, r *http.Request, summary *fieldsSummary) ([]byte, error) {
	engine, err := s.ocrEngine()
	if err != nil {
		return nil, err
	}
	settings := s.Settings.OCR

	// The upload goes into the request's own private directory, and stays until the answer is
	// made: matching may have to look at a page again.
	workdir, workdirErr := ocr.PrivateDir(settings.TempDir, "")
	if workdirErr == nil {
		defer os.RemoveAll(workdir)
	}
	f, err := parseForm(r, nil, map[string]int64{"file": settings.MaxUploadBytes}, workdir)
	if err != nil {
		if e, ok := apperr.As(err); ok && e.Code == "payload_too_large" {
			return nil, ocrRequestTooLarge(settings.MaxRequestBytes())
		}
		return nil, err
	}
	defer f.cleanup()
	started := time.Now()

	sent, invalid, err := parseFieldsForm(f)
	if err != nil {
		return nil, err
	}
	if len(invalid) > 0 {
		return nil, validationError(invalid)
	}

	// Everything that can be refused without the document is refused before it is read.
	options, err := fields.ParseOptions(sent.options)
	if err != nil {
		return nil, refusal(err)
	}
	schema, err := fields.ParseSchema(sent.schema, fields.LimitsFromSettings(settings))
	if err != nil {
		return nil, refusal(err)
	}
	if err := fields.RequireReferenceDates(schema.Root, options); err != nil {
		return nil, refusal(err)
	}
	if options.Semantic == "required" && s.scorer == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ocr_semantic_unavailable", "The local semantic model is not available on this server.").
			With("reason", fields.SemanticUnavailableReason(settings))
	}
	params, err := engine.Parameters(sent.languages, "word", "auto", sent.from, sent.to)
	if err != nil {
		return nil, err
	}

	reading := time.Now()
	kind, err := s.checkDocument(r.Context(), engine, sent.file, params, workdirErr)
	if err != nil {
		return nil, err
	}
	releaseOCR, err := acquireOCR(r.Context(), s.ocrGate, settings.Gate.QueueTimeout)
	if err != nil {
		return nil, err
	}
	defer releaseOCR()
	readCtx, cancelRead := ocr.WithDeadline(r.Context(), settings.Deadline)
	defer cancelRead()
	read, err := engine.Read(readCtx, sent.file.Path, kind, params)
	if !settings.SingleSlot {
		releaseOCR() // matching has a gate of its own
	}
	if err != nil {
		return nil, err
	}
	summary.ocrMS, summary.pages = int(time.Since(reading).Milliseconds()), len(read.Pages)

	doc := fields.DocumentModelFromOCRDocument(read)
	characters := doc.CharacterCount()
	if characters > settings.ExtractMaxChars {
		return nil, apperr.New(http.StatusRequestEntityTooLarge, "payload_too_large",
			"The document has more text than this service matches against a schema in one request; read fewer pages at a time with page_from and page_to.").
			With("limit", "extract_chars").With("max", settings.ExtractMaxChars)
	}

	// Under one slot the request already holds it: asking again could wait for itself.
	if !settings.SingleSlot {
		release, err := acquireOCR(r.Context(), s.ocrFieldGate, settings.ExtractGate.QueueTimeout)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	matching := time.Now()
	matchCtx, cancelMatch := ocr.WithDeadline(r.Context(), settings.ExtractDeadline)
	defer cancelMatch()
	outcome, err := fields.Match(matchCtx, settings, s.scorer, doc, schema, options,
		engine.NewSession(sent.file.Path, kind, read), params.Languages)
	if err != nil {
		// What ran out was this stage's time, whatever the last look at the page said.
		if expired := ocr.Checkpoint(matchCtx); expired != nil {
			return nil, expired
		}
		return nil, err
	}
	matchMS := int(time.Since(matching).Milliseconds())

	semantic := fields.SemanticState(settings, s.scorer, options, outcome)
	response := fields.Present(fields.Result{
		Schema: schema, Options: options, Document: read, Languages: params.Languages, Outcome: outcome,
		Characters: characters, Semantic: semantic,
		OCRMS: summary.ocrMS, MatchMS: matchMS, TotalMS: int(time.Since(started).Milliseconds()),
	}, RequestID(r.Context()))
	summary.matchMS, summary.semantic = matchMS, semantic.Status

	payload, err := fields.EncodeResponse(response)
	if err != nil {
		return nil, apperr.Internal()
	}
	// The baseline measures the serialised answer in characters.
	if int64(utf8.RuneCount(payload)) > settings.ExtractMaxOutput {
		return nil, apperr.New(http.StatusRequestEntityTooLarge, "payload_too_large",
			"The extracted fields are larger than this service returns; ask for fewer fields or use `evidence: minimal`.").
			With("limit", "extract_output_bytes").With("max", settings.ExtractMaxOutput)
	}
	summary.meta = &response.Meta
	return payload, nil
}

func (s *server) fieldsCapabilities(w http.ResponseWriter, r *http.Request) {
	if _, err := s.ocrEngine(); err != nil {
		writeError(w, err)
		return
	}
	semantic := fields.SemanticMeta{Requested: "auto", Status: "unavailable"}
	if s.scorer == nil {
		reason := fields.SemanticUnavailableReason(s.Settings.OCR)
		semantic.Reason = &reason
	} else {
		name := s.scorer.Name()
		semantic.Status, semantic.Model = "used", &name
	}
	writeJSON(w, http.StatusOK, fields.BuildCapabilities(s.Settings.OCR, semantic))
}
