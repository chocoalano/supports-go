package fields

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/esas/supports-go/internal/config"
)

type limitsJSON struct {
	MaxBytes              int `json:"max_bytes"`
	MaxFields             int `json:"max_fields"`
	MaxDepth              int `json:"max_depth"`
	MaxArrayItems         int `json:"max_array_items"`
	MaxDeriveDependencies int `json:"max_derive_dependencies"`
	MaxNameLength         int `json:"max_name_length"`
	MaxDescriptionLength  int `json:"max_description_length"`
	MaxAliases            int `json:"max_aliases"`
}

func (l limitsJSON) toLimits() Limits {
	return Limits{
		MaxBytes:              l.MaxBytes,
		MaxFields:             l.MaxFields,
		MaxDepth:              l.MaxDepth,
		MaxArrayItems:         l.MaxArrayItems,
		MaxDeriveDependencies: l.MaxDeriveDependencies,
		MaxNameLength:         l.MaxNameLength,
		MaxDescriptionLength:  l.MaxDescriptionLength,
		MaxAliases:            l.MaxAliases,
	}
}

type deriveJSON struct {
	Operation string   `json:"operation"`
	Sources   []string `json:"sources"`
	AsOf      *string  `json:"as_of"`
}

type fieldJSON struct {
	Name            string       `json:"name"`
	Path            string       `json:"path"`
	Type            string       `json:"type"`
	Description     *string      `json:"description"`
	Aliases         []string     `json:"aliases"`
	Required        bool         `json:"required"`
	Format          *string      `json:"format"`
	Enum            []string     `json:"enum"`
	Pattern         *string      `json:"pattern"`
	PatternMinWidth *int         `json:"pattern_min_width"`
	Minimum         *string      `json:"minimum"`
	Maximum         *string      `json:"maximum"`
	MinLength       *int         `json:"min_length"`
	MaxLength       *int         `json:"max_length"`
	Derive          *deriveJSON  `json:"derive"`
	Children        []*fieldJSON `json:"children"`
	Item            *fieldJSON   `json:"item"`
}

type errorJSON struct {
	Code       string         `json:"code"`
	StatusCode int            `json:"status_code"`
	Message    string         `json:"message"`
	Details    map[string]any `json:"details"`
}

type schemaCaseJSON struct {
	Name       string     `json:"name"`
	Raw        string     `json:"raw"`
	Limits     limitsJSON `json:"limits"`
	OK         bool       `json:"ok"`
	FieldCount int        `json:"field_count"`
	Root       *fieldJSON `json:"root"`
	WalkPaths  []string   `json:"walk_paths"`
	Error      *errorJSON `json:"error"`
}

type optionsOutJSON struct {
	Evidence      string  `json:"evidence"`
	Semantic      string  `json:"semantic"`
	DateOrder     *string `json:"date_order"`
	NumberStyle   *string `json:"number_style"`
	ReferenceDate *string `json:"reference_date"`
}

type optionCaseJSON struct {
	Name    string          `json:"name"`
	Raw     *string         `json:"raw"`
	OK      bool            `json:"ok"`
	Options *optionsOutJSON `json:"options"`
	Error   *errorJSON      `json:"error"`
}

type refDateCaseJSON struct {
	Name       string     `json:"name"`
	RawSchema  string     `json:"raw_schema"`
	RawOptions *string    `json:"raw_options"`
	OK         bool       `json:"ok"`
	Error      *errorJSON `json:"error"`
}

type schemaFixture struct {
	SchemaCases         []schemaCaseJSON  `json:"schema_cases"`
	OptionCases         []optionCaseJSON  `json:"option_cases"`
	ReferenceDateCases  []refDateCaseJSON `json:"reference_date_cases"`
	CapabilitiesDefault map[string]any    `json:"capabilities_default"`
}

func loadSchemaFixture(t *testing.T) schemaFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "schema_cases.json"))
	if err != nil {
		t.Fatalf("read schema_cases.json: %v", err)
	}
	var fix schemaFixture
	if err := json.Unmarshal(raw, &fix); err != nil {
		t.Fatalf("unmarshal schema_cases.json: %v", err)
	}
	return fix
}

func fieldToJSON(f *FieldSpec) *fieldJSON {
	if f == nil {
		return nil
	}
	out := &fieldJSON{
		Name:        f.Name,
		Path:        f.Path,
		Type:        f.Type,
		Description: f.Description,
		Aliases:     f.Aliases,
		Required:    f.Required,
		Format:      f.Format,
		Enum:        f.Enum,
		Pattern:     f.Pattern,
		MinLength:   f.MinLength,
		MaxLength:   f.MaxLength,
		Children:    make([]*fieldJSON, 0, len(f.Children)),
		Item:        fieldToJSON(f.Item),
	}
	if out.Aliases == nil {
		out.Aliases = []string{}
	}
	if f.Matcher != nil {
		mw := f.Matcher.MinWidth
		out.PatternMinWidth = &mw
	}
	if f.Minimum != nil {
		s := f.Minimum.String()
		out.Minimum = &s
	}
	if f.Maximum != nil {
		s := f.Maximum.String()
		out.Maximum = &s
	}
	if f.Derive != nil {
		dj := &deriveJSON{
			Operation: f.Derive.Operation,
			Sources:   f.Derive.Sources,
		}
		if f.Derive.AsOf != nil {
			s := f.Derive.AsOf.ISOFormat()
			dj.AsOf = &s
		}
		out.Derive = dj
	}
	for _, c := range f.Children {
		out.Children = append(out.Children, fieldToJSON(c))
	}
	return out
}

func TestSchemaDifferential(t *testing.T) {
	fix := loadSchemaFixture(t)
	for _, tc := range fix.SchemaCases {
		t.Run(tc.Name, func(t *testing.T) {
			spec, err := ParseSchema(tc.Raw, tc.Limits.toLimits())
			if tc.OK {
				if err != nil {
					t.Fatalf("ParseSchema failed: %v (want ok)", err)
				}
				if spec.FieldCount != tc.FieldCount {
					t.Errorf("FieldCount = %d, want %d", spec.FieldCount, tc.FieldCount)
				}
				gotRoot := fieldToJSON(spec.Root)
				if !reflect.DeepEqual(gotRoot, tc.Root) {
					gb, _ := json.MarshalIndent(gotRoot, "", "  ")
					wb, _ := json.MarshalIndent(tc.Root, "", "  ")
					t.Errorf("Root mismatch:\ngot:\n%s\nwant:\n%s", gb, wb)
				}
				walked := spec.Walk()
				gotWalk := make([]string, len(walked))
				for i, f := range walked {
					gotWalk[i] = f.Path
				}
				if !reflect.DeepEqual(gotWalk, tc.WalkPaths) {
					t.Errorf("Walk() = %v, want %v", gotWalk, tc.WalkPaths)
				}
				return
			}

			if err == nil {
				t.Fatalf("ParseSchema succeeded, want error %+v", tc.Error)
			}
			ise, ok := err.(*InvalidSchemaError)
			if !ok {
				t.Fatalf("expected *InvalidSchemaError, got %T: %v", err, err)
			}
			if ise.Code != tc.Error.Code {
				t.Errorf("Code = %q, want %q", ise.Code, tc.Error.Code)
			}
			if ise.StatusCode != tc.Error.StatusCode {
				t.Errorf("StatusCode = %d, want %d", ise.StatusCode, tc.Error.StatusCode)
			}
			if ise.Message != tc.Error.Message {
				t.Errorf("Message = %q, want %q", ise.Message, tc.Error.Message)
			}
			if !reflect.DeepEqual(ise.Details, tc.Error.Details) {
				t.Errorf("Details = %#v, want %#v", ise.Details, tc.Error.Details)
			}
			// Verify AppError conversion preserves code, status, message, details.
			ae := ise.ToAppError()
			if ae.Code != tc.Error.Code || ae.Status != tc.Error.StatusCode || ae.Message != tc.Error.Message || !reflect.DeepEqual(ae.Details, tc.Error.Details) {
				t.Errorf("ToAppError() mismatch: %+v vs %+v", ae, tc.Error)
			}
		})
	}
}

func TestOptionsDifferential(t *testing.T) {
	fix := loadSchemaFixture(t)
	for _, tc := range fix.OptionCases {
		t.Run(tc.Name, func(t *testing.T) {
			raw := ""
			if tc.Raw != nil {
				raw = *tc.Raw
			}
			opt, err := ParseOptions(raw)
			if tc.OK {
				if err != nil {
					t.Fatalf("ParseOptions(%q) failed: %v", raw, err)
				}
				got := &optionsOutJSON{
					Evidence:    opt.Evidence,
					Semantic:    opt.Semantic,
					DateOrder:   opt.DateOrder,
					NumberStyle: opt.NumberStyle,
				}
				if opt.ReferenceDate != nil {
					s := opt.ReferenceDate.ISOFormat()
					got.ReferenceDate = &s
				}
				if !reflect.DeepEqual(got, tc.Options) {
					t.Errorf("Options mismatch:\ngot:  %+v\nwant: %+v", got, tc.Options)
				}
				return
			}

			if err == nil {
				t.Fatalf("ParseOptions(%q) succeeded, want error %+v", raw, tc.Error)
			}
			ioe, ok := err.(*InvalidOptionsError)
			if !ok {
				t.Fatalf("expected *InvalidOptionsError, got %T: %v", err, err)
			}
			if ioe.Code != tc.Error.Code || ioe.StatusCode != tc.Error.StatusCode || ioe.Message != tc.Error.Message {
				t.Errorf("error header mismatch: got (%q,%d,%q) want (%q,%d,%q)",
					ioe.Code, ioe.StatusCode, ioe.Message, tc.Error.Code, tc.Error.StatusCode, tc.Error.Message)
			}
			if !reflect.DeepEqual(ioe.Details, tc.Error.Details) {
				t.Errorf("Details = %#v, want %#v", ioe.Details, tc.Error.Details)
			}
			ae := ioe.ToAppError()
			if ae.Code != tc.Error.Code || ae.Status != tc.Error.StatusCode || !reflect.DeepEqual(ae.Details, tc.Error.Details) {
				t.Errorf("ToAppError() mismatch: %+v vs %+v", ae, tc.Error)
			}
		})
	}
}

func TestRequireReferenceDatesDifferential(t *testing.T) {
	fix := loadSchemaFixture(t)
	cfg, err := config.LoadFrom(func(string) (string, bool) { return "", false }, "ocr")
	if err != nil {
		t.Fatalf("config.LoadFrom: %v", err)
	}
	limits := LimitsFromSettings(cfg.OCR)

	for _, tc := range fix.ReferenceDateCases {
		t.Run(tc.Name, func(t *testing.T) {
			spec, err := ParseSchema(tc.RawSchema, limits)
			if err != nil {
				t.Fatalf("ParseSchema: %v", err)
			}
			optRaw := ""
			if tc.RawOptions != nil {
				optRaw = *tc.RawOptions
			}
			opt, err := ParseOptions(optRaw)
			if err != nil {
				t.Fatalf("ParseOptions: %v", err)
			}
			rerr := RequireReferenceDates(spec.Root, opt)
			if tc.OK {
				if rerr != nil {
					t.Fatalf("RequireReferenceDates failed: %v", rerr)
				}
				return
			}
			if rerr == nil {
				t.Fatalf("RequireReferenceDates succeeded, want %+v", tc.Error)
			}
			ise, ok := rerr.(*InvalidSchemaError)
			if !ok {
				t.Fatalf("expected *InvalidSchemaError, got %T", rerr)
			}
			if ise.Code != tc.Error.Code || ise.Message != tc.Error.Message || !reflect.DeepEqual(ise.Details, tc.Error.Details) {
				t.Errorf("mismatch: got (%q,%q,%#v) want (%q,%q,%#v)",
					ise.Code, ise.Message, ise.Details, tc.Error.Code, tc.Error.Message, tc.Error.Details)
			}
		})
	}
}

func TestCapabilitiesParity(t *testing.T) {
	fix := loadSchemaFixture(t)
	cfg, err := config.LoadFrom(func(string) (string, bool) { return "", false }, "ocr")
	if err != nil {
		t.Fatalf("config.LoadFrom: %v", err)
	}
	reason := "disabled"
	cap := BuildCapabilities(cfg.OCR, SemanticMeta{
		Requested: "auto",
		Status:    "unavailable",
		Reason:    &reason,
	})
	raw, err := json.Marshal(cap)
	if err != nil {
		t.Fatalf("marshal capabilities: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal capabilities: %v", err)
	}
	if !reflect.DeepEqual(got, fix.CapabilitiesDefault) {
		gb, _ := json.MarshalIndent(got, "", "  ")
		wb, _ := json.MarshalIndent(fix.CapabilitiesDefault, "", "  ")
		t.Errorf("Capabilities mismatch:\ngot:\n%s\nwant:\n%s", gb, wb)
	}
}

func TestSchemaBytesInvalidUTF8AndDeepNesting(t *testing.T) {
	cfg, err := config.LoadFrom(func(string) (string, bool) { return "", false }, "ocr")
	if err != nil {
		t.Fatalf("config.LoadFrom: %v", err)
	}
	limits := LimitsFromSettings(cfg.OCR)

	// Invalid UTF-8 bytes -> not_json
	_, err = ParseSchemaBytes([]byte{0xff, 0xfe, '{', '}'}, limits)
	ise, ok := err.(*InvalidSchemaError)
	if !ok || ise.Reason != "not_json" {
		t.Fatalf("invalid UTF-8: got %v, want not_json", err)
	}

	// 5000-level deep nesting never panics or stack-overflows.
	deepArr := `{"a":` + strings.Repeat("[", 5000) + "1" + strings.Repeat("]", 5000) + "}"
	deepObj := strings.Repeat(`{"a":`, 5000) + "1" + strings.Repeat("}", 5000)
	for _, raw := range []string{deepArr, deepObj} {
		_, err := ParseSchema(raw, limits)
		ise, ok := err.(*InvalidSchemaError)
		if !ok || ise.Reason == "" {
			t.Fatalf("deep nesting: got %v, want InvalidSchemaError", err)
		}
	}
}

func TestDecimalCmpHugeExponents(t *testing.T) {
	a, err := ParseDecimal("1e999999999")
	if err != nil {
		t.Fatalf("ParseDecimal a: %v", err)
	}
	b, err := ParseDecimal("2e999999999")
	if err != nil {
		t.Fatalf("ParseDecimal b: %v", err)
	}
	z, _ := ParseDecimal("0")
	neg, _ := ParseDecimal("-1e999999999")
	if a.Cmp(b) != -1 || b.Cmp(a) != 1 || a.Cmp(a) != 0 {
		t.Fatalf("huge positive cmp failed")
	}
	if neg.Cmp(z) != -1 || z.Cmp(a) != -1 || neg.Cmp(a) != -1 {
		t.Fatalf("huge sign cmp failed")
	}
}

func TestFieldSpecEnsureMatcherAndSemanticError(t *testing.T) {
	pat := `\d{16}`
	fs := &FieldSpec{Name: "nik", Path: "nik", Type: "string", Pattern: &pat}
	if err := fs.EnsureMatcher(); err != nil {
		t.Fatalf("EnsureMatcher: %v", err)
	}
	if fs.Matcher == nil || fs.Matcher.MinWidth != 16 {
		t.Fatalf("unexpected matcher: %+v", fs.Matcher)
	}
	ok, err := fs.Matcher.Fullmatch("0012345678901234")
	if err != nil || !ok {
		t.Fatalf("expected match, got (%v, %v)", ok, err)
	}

	se := NewSemanticUnavailableError("The local semantic model is not available on this server.", "disabled")
	ae := se.ToAppError()
	if ae.Status != 503 || ae.Code != "ocr_semantic_unavailable" || ae.Details["reason"] != "disabled" {
		t.Fatalf("unexpected semantic AppError: %+v", ae)
	}
}

func TestFieldResultOutJSONEvidenceLevels(t *testing.T) {
	reason := "no_matching_label"
	// Minimal: omits ocr_confidence and confidence completely.
	minOut := FieldResultOut{
		Status:         "not_found",
		ReviewRequired: true,
		Reason:         &reason,
	}
	rawMin, err := json.Marshal(minOut)
	if err != nil {
		t.Fatalf("marshal minimal: %v", err)
	}
	var minMap map[string]any
	_ = json.Unmarshal(rawMin, &minMap)
	if _, has := minMap["ocr_confidence"]; has {
		t.Errorf("minimal must omit ocr_confidence: %s", rawMin)
	}
	if _, has := minMap["confidence"]; has {
		t.Errorf("minimal must omit confidence: %s", rawMin)
	}

	// Standard: includes ocr_confidence: null and confidence: null.
	stdOut := FieldResultOut{
		Status:         "not_found",
		ReviewRequired: true,
		Reason:         &reason,
		OCRConfidence:  NewNullableFloat(nil),
		Confidence:     NewNullableFloat(nil),
	}
	rawStd, err := json.Marshal(stdOut)
	if err != nil {
		t.Fatalf("marshal standard: %v", err)
	}
	var stdMap map[string]any
	_ = json.Unmarshal(rawStd, &stdMap)
	if val, has := stdMap["ocr_confidence"]; !has || val != nil {
		t.Errorf("standard must include ocr_confidence=null: %s", rawStd)
	}
	if val, has := stdMap["confidence"]; !has || val != nil {
		t.Errorf("standard must include confidence=null: %s", rawStd)
	}

	// Detailed: includes bounding_box, evidence_refs, candidates, and non-null ocr_confidence.
	conf := 0.95
	src := "ANDI"
	detOut := FieldResultOut{
		Status:         "extracted",
		ReviewRequired: false,
		SourceText:     &src,
		OCRConfidence:  NewNullableFloat(&conf),
		Confidence:     NewNullableFloat(nil),
		BoundingBox:    &FieldBox{X: 0.1, Y: 0.2, Width: 0.3, Height: 0.05},
		EvidenceRefs:   []RefOut{{Page: 1, Line: 0, Start: 0, End: 4}},
		Candidates:     []CandidateOut{{Page: 1, SourceText: "ANDI", MatchScore: 1.0, Value: "ANDI"}},
	}
	rawDet, err := json.Marshal(detOut)
	if err != nil {
		t.Fatalf("marshal detailed: %v", err)
	}
	var detMap map[string]any
	_ = json.Unmarshal(rawDet, &detMap)
	if detMap["ocr_confidence"] != 0.95 {
		t.Errorf("detailed ocr_confidence mismatch: %s", rawDet)
	}
	if _, has := detMap["bounding_box"]; !has {
		t.Errorf("detailed missing bounding_box: %s", rawDet)
	}
	if _, has := detMap["evidence_refs"]; !has {
		t.Errorf("detailed missing evidence_refs: %s", rawDet)
	}
	if _, has := detMap["candidates"]; !has {
		t.Errorf("detailed missing candidates: %s", rawDet)
	}
}
