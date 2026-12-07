package fields

// Port of app/services/ocr/fields/service.py (the matching stage) and of the answer built by
// app/api/routes/ocr_fields.py. The upload, the gates and the HTTP refusals are in httpapi.

import (
	"bytes"
	"context"
	"strings"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/ocr"
	"github.com/esas/supports-go/internal/pyjson"
)

// Looker looks again at the pages of the document that was read (*ocr.Session).
type Looker interface {
	Reread(ctx context.Context, page int, box ocr.BoxOut, languages []string, scale float64) (string, error)
	Glyphs(ctx context.Context, page int, box ocr.BoxOut, text string) ([]ocr.Evidence, error)
}

// NewEngine is the engine as the configuration describes it.
func NewEngine(settings config.OCRSettings, scorer SemanticScorer) *Engine {
	return &Engine{
		Scorer: scorer, MaxTexts: settings.SemanticMaxTexts, AllowSemanticOnly: settings.SemanticAcceptAlone,
		MaxArrayItems: settings.SchemaMaxArrayItems, MaxRereads: settings.VerifyMaxRereads,
		VerifyBelow: settings.VerifyConfidence, VerifyScope: settings.VerifyScope,
		GlyphMode: settings.GlyphCheck, MaxVerifyScale: settings.VerifyMaxScale,
	}
}

// Match reads the document against the schema, looking at the page again where it has to.
func Match(ctx context.Context, settings config.OCRSettings, scorer SemanticScorer, doc *DocumentModel,
	schema *SchemaSpec, options Options, session Looker, languages []string) (*Outcome, error) {
	opts := RunOpts{
		Languages: languages,
		Glyphs: func(page int, box Box, text string) ([]ocr.Evidence, error) {
			return session.Glyphs(ctx, page, ocr.BoxOut(box), text)
		},
	}
	if settings.VerifyRetry {
		opts.Reread = func(page int, box Box, languages []string, scale float64) (string, error) {
			return session.Reread(ctx, page, ocr.BoxOut(box), languages, scale)
		}
	}
	return NewEngine(settings, scorer).Run(ctx, doc, schema, options, opts)
}

// SemanticState says what the local model did for this request.
func SemanticState(settings config.OCRSettings, scorer SemanticScorer, options Options, outcome *Outcome) SemanticMeta {
	meta := SemanticMeta{Requested: options.Semantic, Status: "used"}
	switch {
	case options.Semantic == "off":
		meta.Status = "off"
	case scorer == nil:
		meta.Status, meta.Reason = "unavailable", strPtr(SemanticUnavailableReason(settings))
	default:
		meta.Model = strPtr(scorer.Name())
		if outcome.SemanticPartial {
			meta.Status, meta.Reason = "partial", strPtr("text_limit")
		}
	}
	return meta
}

// SemanticUnavailableReason is why there is no scorer.
func SemanticUnavailableReason(settings config.OCRSettings) string {
	if reason := SemanticProblem(settings); reason != "" {
		return reason
	}
	return "model_failed_to_load"
}

// Result is one request, matched.
type Result struct {
	Schema     *SchemaSpec
	Options    Options
	Document   *ocr.Document
	Languages  []string
	Outcome    *Outcome
	Characters int
	Semantic   SemanticMeta

	OCRMS, MatchMS, TotalMS int
}

// requestedFields counts what the caller named: each scalar, and each array as one; objects only
// hold them.
func requestedFields(spec *FieldSpec) int {
	total := 0
	for _, child := range spec.Children {
		if child.Type == "object" {
			total += requestedFields(child)
		} else {
			total++
		}
	}
	return total
}

// presentable writes a typed value as the baseline's serialiser writes it.
type presentable struct{ value any }

func (p presentable) MarshalJSON() ([]byte, error) {
	value := p.value
	switch v := value.(type) {
	case Date:
		value = v.ISOFormat()
	case *Date:
		value = v.ISOFormat()
	case DateTime:
		value = v.ISOFormat()
	case *DateTime:
		value = v.ISOFormat()
	case *Decimal:
		value = v.String()
	}
	var out bytes.Buffer
	if err := encodeJSON(&out, value); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func fieldOut(result *FieldResult, level string) FieldResultOut {
	out := FieldResultOut{Status: FieldStatus(result.Status), ReviewRequired: result.ReviewRequired()}
	if result.Reason != nil && *result.Reason != "" {
		out.Reason = result.Reason
	}
	if level == "minimal" {
		return out
	}
	out.Page, out.SourceText = result.Page, result.SourceText
	if result.MatchScore != nil {
		score := Float(*result.MatchScore)
		out.MatchScore = &score
	}
	out.OCRConfidence, out.Confidence = NewNullableFloat(result.OCRConfidence), NewNullableFloat(nil)
	out.Normalization, out.SourceFields = result.Steps, result.SourceFields
	if result.ReferenceDate != nil {
		out.ReferenceDate = strPtr(result.ReferenceDate.Format("2006-01-02"))
	}
	if level != "detailed" {
		return out
	}
	if result.Basis != nil && *result.Basis != "" {
		out.Basis = result.Basis
	}
	if result.Box != nil {
		out.BoundingBox = &FieldBox{Float(result.Box.X), Float(result.Box.Y), Float(result.Box.Width), Float(result.Box.Height)}
	}
	for _, ref := range result.Refs {
		out.EvidenceRefs = append(out.EvidenceRefs, RefOut(ref))
	}
	for _, c := range result.Candidates {
		out.Candidates = append(out.Candidates, CandidateOut{Page: c.Page, SourceText: c.SourceText,
			MatchScore: Float(c.MatchScore), Value: presentable{c.Value}, Reason: c.Reason})
	}
	return out
}

// Present is the body of a processed request.
func Present(r Result, requestID string) FieldsResponse {
	notes := []string{}
	if r.Semantic.Status == "partial" {
		notes = append(notes, "semantic_ranking_covered_only_part_of_the_document_text")
	}
	complete := len(notes) == 0

	var all []FieldResult
	results := FieldResultMap{Items: map[string]FieldResultOut{}}
	extracted, derived := 0, 0
	for _, result := range r.Outcome.Results {
		all = append(all, *result)
		results.Order = append(results.Order, result.Path)
		results.Items[result.Path] = fieldOut(result, r.Options.Evidence)
		if strings.Contains(result.Path, "[") {
			continue // a field of a row is not one the schema level counts
		}
		switch result.Status {
		case Extracted:
			extracted++
		case Derived:
			derived++
		}
	}
	status := OverallStatus(all, OverallStatusOpts{CoverageComplete: &complete})

	methods := map[string]int{}
	for _, page := range r.Document.Pages {
		methods[page.Method]++
	}
	requested := requestedFields(r.Schema.Root)

	return FieldsResponse{
		Success: true, RequestID: requestID, Data: DataObject{r.Outcome.Data},
		Meta: FieldsMeta{
			SchemaVersion: SchemaVersion, Status: ExtractionStatus(status),
			RequestedFields: requested, ExtractedFields: extracted, DerivedFields: derived,
			UnresolvedFields: requested - extracted - derived, ReviewRequired: status != StatusCompleted,
			FieldResults: results,
			Document: DocumentMeta{
				FileType: r.Document.FileType, TotalPages: r.Document.TotalPages, ProcessedPages: len(r.Document.Pages),
				PageFrom: r.Document.PageFrom, PageTo: r.Document.PageTo, Languages: r.Languages,
				Engine: r.Document.Engine, EngineVersion: r.Document.EngineVersion, Methods: methods,
			},
			Semantic: r.Semantic,
			Coverage: CoverageMeta{Complete: complete, Characters: r.Characters, Notes: notes},
			Verification: VerificationMeta{
				Rereads: r.Outcome.Verification["rereads"], Verified: r.Outcome.Verification["verified"],
				Disagreed: r.Outcome.Verification["disagreed"], Inconclusive: r.Outcome.Verification["inconclusive"],
			},
			Timings:          TimingMeta{OCRMS: r.OCRMS, MatchMS: r.MatchMS, TotalMS: r.TotalMS},
			ProcessingTimeMS: r.TotalMS,
		},
	}
}

// EncodeResponse serialises the answer once, so that the limit is on what leaves. Text is written
// as it is: <, > and & are not escaped.
func EncodeResponse(response FieldsResponse) ([]byte, error) {
	return pyjson.Marshal(response)
}
