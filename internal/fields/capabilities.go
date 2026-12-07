package fields

import (
	"bytes"
	"encoding/json"
	"sort"

	"github.com/esas/supports-go/internal/config"
)

// SchemaVersion is the wire contract version for /ocr/extract-fields and /ocr/extract-fields/capabilities.
const SchemaVersion = "1.0"

// FieldStatus is one of: extracted, derived, not_found, ambiguous, conflict, invalid, low_confidence.
type FieldStatus string

// ExtractionStatus is one of: completed, partial, no_match, review_required.
type ExtractionStatus string

// Float is a number the baseline declares as a float: 1.0 is written "1.0", never "1".
type Float float64

// MarshalJSON writes the number as Python writes a float.
func (f Float) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	if err := encodeJSON(&out, float64(f)); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// FieldBox is ocr.BoxOut as this answer writes it.
type FieldBox struct {
	X      Float `json:"x"`
	Y      Float `json:"y"`
	Width  Float `json:"width"`
	Height Float `json:"height"`
}

// OpenAPIName is the baseline's name for it.
func (FieldBox) OpenAPIName() string { return "BoxOut" }

// NullableFloat marshals as JSON null when Value is nil; a nil *NullableFloat with omitempty is omitted.
// This matches Pydantic's exclude_unset=True behavior for FieldResultOut.ocr_confidence and confidence
// (omitted under evidence=minimal, explicitly present and possibly null under standard/detailed).
type NullableFloat struct {
	Value *float64
}

// NewNullableFloat wraps an optional *float64 so it is always emitted in JSON (as a number or null).
func NewNullableFloat(v *float64) *NullableFloat {
	return &NullableFloat{Value: v}
}

// OpenAPILike says what the value is on the wire.
func (NullableFloat) OpenAPILike() any { return float64(0) }

func (n NullableFloat) MarshalJSON() ([]byte, error) {
	if n.Value == nil {
		return []byte("null"), nil
	}
	return Float(*n.Value).MarshalJSON()
}

func (n *NullableFloat) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		n.Value = nil
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

// RefOut mirrors app.schemas.ocr_fields.RefOut.
type RefOut struct {
	Page  int `json:"page"`
	Line  int `json:"line"`
	Start int `json:"start"`
	End   int `json:"end"`
}

// CandidateOut mirrors app.schemas.ocr_fields.CandidateOut.
type CandidateOut struct {
	Page       int     `json:"page"`
	SourceText string  `json:"source_text"`
	MatchScore Float   `json:"match_score"`
	Value      any     `json:"value" oa:"optional"`
	Reason     *string `json:"reason"`
}

// FieldResultOut mirrors app.schemas.ocr_fields.FieldResultOut (serialized with exclude_unset=True).
type FieldResultOut struct {
	Status         FieldStatus    `json:"status" oa:"enum=extracted|derived|not_found|ambiguous|conflict|invalid|low_confidence"`
	ReviewRequired bool           `json:"review_required"`
	Reason         *string        `json:"reason,omitempty"`
	Page           *int           `json:"page,omitempty"`
	SourceText     *string        `json:"source_text,omitempty"`
	OCRConfidence  *NullableFloat `json:"ocr_confidence,omitempty"`
	MatchScore     *Float         `json:"match_score,omitempty"`
	Confidence     *NullableFloat `json:"confidence,omitempty"`
	Normalization  []string       `json:"normalization,omitempty" oa:"nullable"`
	SourceFields   []string       `json:"source_fields,omitempty" oa:"nullable"`
	ReferenceDate  *string        `json:"reference_date,omitempty"`
	Basis          *string        `json:"basis,omitempty"`
	BoundingBox    *FieldBox      `json:"bounding_box,omitempty"`
	EvidenceRefs   []RefOut       `json:"evidence_refs,omitempty" oa:"nullable"`
	Candidates     []CandidateOut `json:"candidates,omitempty" oa:"nullable"`
}

// DocumentMeta mirrors app.schemas.ocr_fields.DocumentMeta.
type DocumentMeta struct {
	FileType       string         `json:"file_type" oa:"enum=png|pdf"`
	TotalPages     int            `json:"total_pages"`
	ProcessedPages int            `json:"processed_pages"`
	PageFrom       int            `json:"page_from"`
	PageTo         int            `json:"page_to"`
	Languages      []string       `json:"languages"`
	Engine         string         `json:"engine"`
	EngineVersion  string         `json:"engine_version"`
	Methods        map[string]int `json:"methods"`
}

// SemanticMeta mirrors app.schemas.ocr_fields.SemanticMeta.
type SemanticMeta struct {
	Requested string  `json:"requested" oa:"enum=auto|off|required"`
	Status    string  `json:"status" oa:"enum=used|partial|off|unavailable"`
	Model     *string `json:"model"`
	Reason    *string `json:"reason"`
}

// CoverageMeta mirrors app.schemas.ocr_fields.CoverageMeta.
type CoverageMeta struct {
	Complete   bool     `json:"complete"`
	Characters int      `json:"characters"`
	Notes      []string `json:"notes"`
}

// VerificationMeta mirrors app.schemas.ocr_fields.VerificationMeta.
type VerificationMeta struct {
	Rereads      int `json:"rereads"`
	Verified     int `json:"verified"`
	Disagreed    int `json:"disagreed"`
	Inconclusive int `json:"inconclusive"`
}

// TimingMeta mirrors app.schemas.ocr_fields.TimingMeta.
type TimingMeta struct {
	OCRMS   int `json:"ocr_ms"`
	MatchMS int `json:"match_ms"`
	TotalMS int `json:"total_ms"`
}

// FieldResultMap is field_results with its members in the order the fields were decided.
type FieldResultMap struct {
	Order []string
	Items map[string]FieldResultOut
}

// OpenAPILike says what the value is on the wire.
func (FieldResultMap) OpenAPILike() any { return map[string]FieldResultOut(nil) }

// MarshalJSON writes the members in order.
func (m FieldResultMap) MarshalJSON() ([]byte, error) {
	object := newObject()
	for _, path := range m.Order {
		object.set(path, m.Items[path])
	}
	return object.MarshalJSON()
}

// UnmarshalJSON reads the members; the order of an incoming object is not kept.
func (m *FieldResultMap) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &m.Items)
}

// DataObject is data: exactly the requested fields, in the requested order.
type DataObject struct{ *Object }

// OpenAPILike says what the value is on the wire.
func (DataObject) OpenAPILike() any { return map[string]any(nil) }

// FieldsMeta mirrors app.schemas.ocr_fields.FieldsMeta.
type FieldsMeta struct {
	SchemaVersion    string           `json:"schema_version"`
	Status           ExtractionStatus `json:"status" oa:"enum=completed|partial|no_match|review_required"`
	RequestedFields  int              `json:"requested_fields"`
	ExtractedFields  int              `json:"extracted_fields"`
	DerivedFields    int              `json:"derived_fields"`
	UnresolvedFields int              `json:"unresolved_fields"`
	ReviewRequired   bool             `json:"review_required"`
	FieldResults     FieldResultMap   `json:"field_results"`
	Document         DocumentMeta     `json:"document"`
	Semantic         SemanticMeta     `json:"semantic"`
	Coverage         CoverageMeta     `json:"coverage"`
	Verification     VerificationMeta `json:"verification"`
	Timings          TimingMeta       `json:"timings"`
	ProcessingTimeMS int              `json:"processing_time_ms"`
}

// FieldsResponse mirrors app.schemas.ocr_fields.FieldsResponse.
type FieldsResponse struct {
	Success   bool       `json:"success"`
	RequestID string     `json:"request_id"`
	Data      DataObject `json:"data"`
	Meta      FieldsMeta `json:"meta"`
}

// LimitValues are the configured ceilings: counts, and seconds.
type LimitValues map[string]any

// OpenAPIInline publishes the values as the baseline declares them.
func (LimitValues) OpenAPIInline() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": map[string]any{
		"anyOf": []any{map[string]any{"type": "integer"}, map[string]any{"type": "number"}},
	}}
}

// FieldsCapabilities mirrors app.schemas.ocr_fields.FieldsCapabilities for
// GET /ocr/extract-fields/capabilities.
type FieldsCapabilities struct {
	SchemaVersion    string       `json:"schema_version"`
	Types            []string     `json:"types"`
	Keywords         []string     `json:"keywords"`
	DeriveOperations []string     `json:"derive_operations"`
	Limits           LimitValues  `json:"limits"`
	Semantic         SemanticMeta `json:"semantic"`
}

// BuildCapabilities builds the GET /ocr/extract-fields/capabilities response payload from
// configuration and semantic scorer status, matching app/api/routes/ocr_fields.py.
func BuildCapabilities(settings config.OCRSettings, semantic SemanticMeta) FieldsCapabilities {
	types := make([]string, 0, len(TypeNames))
	for k := range TypeNames {
		types = append(types, k)
	}
	sort.Strings(types)

	keywords := make([]string, 0, len(DescriptorKeywords))
	for k := range DescriptorKeywords {
		keywords = append(keywords, k)
	}
	sort.Strings(keywords)

	ops := make([]string, 0, len(DeriveOperations))
	for k := range DeriveOperations {
		ops = append(ops, k)
	}
	sort.Strings(ops)

	return FieldsCapabilities{
		SchemaVersion:    SchemaVersion,
		Types:            types,
		Keywords:         keywords,
		DeriveOperations: ops,
		Limits: LimitValues{
			"schema_bytes":        settings.SchemaMaxBytes,
			"fields":              settings.SchemaMaxFields,
			"depth":               settings.SchemaMaxDepth,
			"array_items":         settings.SchemaMaxArrayItems,
			"derive_dependencies": settings.SchemaMaxDeriveDeps,
			"derive_depth":        MaxDeriveDepth,
			"document_characters": settings.ExtractMaxChars,
			"output_bytes":        settings.ExtractMaxOutput,
			"deadline_seconds":    Float(settings.ExtractDeadline.Seconds()),
		},
		Semantic: semantic,
	}
}
