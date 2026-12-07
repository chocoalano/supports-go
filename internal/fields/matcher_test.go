package fields

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
)

type matcherCasesFile struct {
	Constants struct {
		Accept                float64 `json:"ACCEPT"`
		Floor                 float64 `json:"FLOOR"`
		SemanticBoost         float64 `json:"SEMANTIC_BOOST"`
		SemanticFloor         float64 `json:"SEMANTIC_FLOOR"`
		SemanticOnlyScore     float64 `json:"SEMANTIC_ONLY_SCORE"`
		GeneralisedScore      float64 `json:"GENERALISED_SCORE"`
		GeneralisedMinLexical float64 `json:"GENERALISED_MIN_LEXICAL"`
		SemanticOnlyMin       float64 `json:"SEMANTIC_ONLY_MIN"`
		SemanticMargin        float64 `json:"SEMANTIC_MARGIN"`
		RivalMargin           float64 `json:"RIVAL_MARGIN"`
		QualifiedScore        float64 `json:"QUALIFIED_SCORE"`
		MaxRemembered         int     `json:"MAX_REMEMBERED"`
		ModelFile             string  `json:"MODEL_FILE"`
		TokenizerFile         string  `json:"TOKENIZER_FILE"`
		ManifestFile          string  `json:"MANIFEST_FILE"`
		Prefix                string  `json:"PREFIX"`
		ModelName             string  `json:"MODEL_NAME"`
	} `json:"constants"`

	Phrases []struct {
		Spec struct {
			Name        string   `json:"name"`
			Path        string   `json:"path"`
			Type        string   `json:"type"`
			Description *string  `json:"description"`
			Aliases     []string `json:"aliases"`
		} `json:"spec"`
		BareTrue  []string `json:"bare_true"`
		BareFalse []string `json:"bare_false"`
	} `json:"phrases"`

	Lexical []struct {
		Name        string          `json:"name"`
		SchemaJSON  string          `json:"schema_json"`
		Pages       []pageJSON      `json:"pages"`
		ProbeTexts  []string        `json:"probe_texts"`
		NamesAField map[string]bool `json:"names_a_field"`
		Pairs       []struct {
			Path        string    `json:"path"`
			Text        string    `json:"text"`
			Lexical     float64   `json:"lexical"`
			Score       scoreJSON `json:"score"`
			Rival       bool      `json:"rival"`
			RivalsAtPar []string  `json:"rivals_at_par"`
		} `json:"pairs"`
		LabelChecks []struct {
			LabelIndex int     `json:"label_index"`
			LabelText  string  `json:"label_text"`
			Section    *string `json:"section"`
			PerLeaf    []struct {
				Path      string  `json:"path"`
				Qualified bool    `json:"qualified"`
				Context   float64 `json:"context"`
			} `json:"per_leaf"`
		} `json:"label_checks"`
	} `json:"lexical"`

	Semantic []struct {
		Name              string               `json:"name"`
		SchemaJSON        string               `json:"schema_json"`
		LabelTexts        []string             `json:"label_texts"`
		Competitors       []string             `json:"competitors"`
		MaxTexts          int                  `json:"max_texts"`
		AllowSemanticOnly bool                 `json:"allow_semantic_only"`
		Vectors           map[string][]float32 `json:"vectors"`
		ExpectedAsked     []int                `json:"expected_asked"`
		SemanticUsed      bool                 `json:"semantic_used"`
		SemanticPartial   bool                 `json:"semantic_partial"`
		ProbeTexts        []string             `json:"probe_texts"`
		Scores            []struct {
			Path        string    `json:"path"`
			Text        string    `json:"text"`
			Score       scoreJSON `json:"score"`
			Rival       bool      `json:"rival"`
			RivalsAtPar []string  `json:"rivals_at_par"`
		} `json:"scores"`
	} `json:"semantic"`

	SemanticEmbed []struct {
		Name             string                 `json:"name"`
		Texts            []string               `json:"texts"`
		BatchSize        int                    `json:"batch_size"`
		WithTokenTypeIDs bool                   `json:"with_token_type_ids"`
		ZeroOutput       bool                   `json:"zero_output"`
		SeenPrefixed     []string               `json:"seen_prefixed"`
		Calls            []map[string][][]int64 `json:"calls"`
		Vectors          [][]float32            `json:"vectors"`
	} `json:"semantic_embed"`

	SemanticAvailability []struct {
		Name        string            `json:"name"`
		Enabled     bool              `json:"enabled"`
		ModelDirSet bool              `json:"model_dir_set"`
		Files       map[string]string `json:"files"`
		Problem     *string           `json:"problem"`
		Verify      *string           `json:"verify"`
	} `json:"semantic_availability"`
}

type scoreJSON struct {
	Lexical  float64  `json:"lexical"`
	Semantic *float64 `json:"semantic"`
	Combined float64  `json:"combined"`
	Basis    string   `json:"basis"`
}

type pageJSON struct {
	Page            int        `json:"page"`
	Method          string     `json:"method"`
	Status          string     `json:"status"`
	Text            string     `json:"text"`
	Confidence      *float64   `json:"confidence"`
	Lines           []lineJSON `json:"lines"`
	Warnings        []string   `json:"warnings"`
	RotationApplied int        `json:"rotation_applied"`
}

type lineJSON struct {
	Index      int        `json:"index"`
	Text       string     `json:"text"`
	Confidence *float64   `json:"confidence"`
	Box        *Box       `json:"box"`
	Words      []wordJSON `json:"words"`
}

type wordJSON struct {
	Index      int      `json:"index"`
	Text       string   `json:"text"`
	Confidence *float64 `json:"confidence"`
	Box        *Box     `json:"box"`
}

func (p pageJSON) toPage() Page {
	lines := make([]Line, len(p.Lines))
	for i, l := range p.Lines {
		words := make([]Word, len(l.Words))
		for j, w := range l.Words {
			words[j] = Word{
				Index:      w.Index,
				Text:       w.Text,
				Confidence: w.Confidence,
				Box:        w.Box,
			}
		}
		lines[i] = Line{
			Index:      l.Index,
			Text:       l.Text,
			Confidence: l.Confidence,
			Box:        l.Box,
			Words:      words,
		}
	}
	return Page{
		Page:            p.Page,
		Method:          p.Method,
		Status:          p.Status,
		Text:            p.Text,
		Confidence:      p.Confidence,
		Lines:           lines,
		Warnings:        p.Warnings,
		RotationApplied: p.RotationApplied,
	}
}

func loadMatcherCases(t *testing.T) matcherCasesFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "matcher_cases.json"))
	if err != nil {
		t.Fatalf("read matcher_cases.json: %v", err)
	}
	var out matcherCasesFile
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal matcher_cases.json: %v", err)
	}
	return out
}

func defaultTestLimits(t *testing.T) Limits {
	t.Helper()
	s, err := config.LoadFrom(func(k string) (string, bool) {
		if k == "FSA_RUNTIME_ROLE" {
			return "ocr", true
		}
		return "", false
	}, "ocr")
	if err != nil {
		t.Fatalf("load default config: %v", err)
	}
	return LimitsFromSettings(s.OCR)
}

// collectFields mirrors engine.py:_collect for tests.
func collectFields(
	spec *FieldSpec,
	leaves *[]*FieldSpec,
	objects *[]*FieldSpec,
	parents map[string]*FieldSpec,
	tableFields *[]*FieldSpec,
) {
	for _, child := range spec.Children {
		parents[child.Path] = spec
		if child.IsScalar() {
			*leaves = append(*leaves, child)
		} else if child.Type == "object" {
			*objects = append(*objects, child)
			collectFields(child, leaves, objects, parents, tableFields)
		} else if child.Item != nil {
			*tableFields = append(*tableFields, child)
			for _, c := range child.Item.Children {
				if c.IsScalar() {
					*tableFields = append(*tableFields, c)
				}
			}
		}
	}
}

type tableScorer struct {
	name    string
	vectors map[string][]float32
	asked   []int
}

func (s *tableScorer) Name() string { return s.name }

func (s *tableScorer) Embed(texts []string) ([][]float32, error) {
	s.asked = append(s.asked, len(texts))
	out := make([][]float32, len(texts))
	for i, text := range texts {
		v, ok := s.vectors[text]
		if !ok {
			return nil, fmt.Errorf("missing stub vector for %q", text)
		}
		out[i] = v
	}
	return out, nil
}

func assertScoreEqual(t *testing.T, ctx string, got Score, want scoreJSON, tol float64) {
	t.Helper()
	if !approxEqual(got.Lexical, want.Lexical, 1e-12) {
		t.Errorf("%s: lexical=%.15g, want %.15g", ctx, got.Lexical, want.Lexical)
	}
	if (got.Semantic == nil) != (want.Semantic == nil) {
		t.Errorf("%s: semantic=%v, want %v", ctx, got.Semantic, want.Semantic)
	} else if got.Semantic != nil && !approxEqual(*got.Semantic, *want.Semantic, tol) {
		t.Errorf("%s: semantic=%.10g, want %.10g (diff=%.3e)", ctx, *got.Semantic, *want.Semantic, math.Abs(*got.Semantic-*want.Semantic))
	}
	if !approxEqual(got.Combined, want.Combined, tol) {
		t.Errorf("%s: combined=%.10g, want %.10g (diff=%.3e)", ctx, got.Combined, want.Combined, math.Abs(got.Combined-want.Combined))
	}
	if got.Basis != want.Basis {
		t.Errorf("%s: basis=%q, want %q (got=%+v, want=%+v)", ctx, got.Basis, want.Basis, got, want)
	}
}

func TestMatcherDifferentialConstants(t *testing.T) {
	c := loadMatcherCases(t).Constants
	if Accept != c.Accept || Floor != c.Floor ||
		SemanticBoost != c.SemanticBoost || SemanticFloor != c.SemanticFloor ||
		SemanticOnlyScore != c.SemanticOnlyScore || GeneralisedScore != c.GeneralisedScore ||
		GeneralisedMinLexical != c.GeneralisedMinLexical || SemanticOnlyMin != c.SemanticOnlyMin ||
		SemanticMargin != c.SemanticMargin || RivalMargin != c.RivalMargin ||
		QualifiedScore != c.QualifiedScore || MaxRemembered != c.MaxRemembered {
		t.Fatalf("matcher constants mismatch vs Python: %+v", c)
	}
	if ModelFile != c.ModelFile || TokenizerFile != c.TokenizerFile ||
		ManifestFile != c.ManifestFile || Prefix != c.Prefix || SemanticModelName != c.ModelName {
		t.Fatalf("semantic constants mismatch vs Python: %+v", c)
	}
}

func TestMatcherDifferentialPhrases(t *testing.T) {
	cases := loadMatcherCases(t)
	for _, tc := range cases.Phrases {
		spec := &FieldSpec{
			Name:        tc.Spec.Name,
			Path:        tc.Spec.Path,
			Type:        tc.Spec.Type,
			Description: tc.Spec.Description,
			Aliases:     tc.Spec.Aliases,
		}
		gotTrue := Phrases(spec)
		if !reflect.DeepEqual(gotTrue, tc.BareTrue) {
			t.Errorf("Phrases(%q, bare=true) = %#v, want %#v", spec.Path, gotTrue, tc.BareTrue)
		}
		gotFalse := Phrases(spec, PhrasesOpts{Bare: false})
		if !reflect.DeepEqual(gotFalse, tc.BareFalse) {
			t.Errorf("Phrases(%q, bare=false) = %#v, want %#v", spec.Path, gotFalse, tc.BareFalse)
		}
	}
}

func TestMatcherDifferentialLexical(t *testing.T) {
	cases := loadMatcherCases(t)
	limits := defaultTestLimits(t)

	for _, sc := range cases.Lexical {
		t.Run(sc.Name, func(t *testing.T) {
			schema, err := ParseSchema(sc.SchemaJSON, limits)
			if err != nil {
				t.Fatalf("ParseSchema: %v", err)
			}
			pages := make([]Page, len(sc.Pages))
			for i, p := range sc.Pages {
				pages[i] = p.toPage()
			}
			doc := DocumentModelFromPages(pages)

			var leaves, objects, tableFields []*FieldSpec
			parents := make(map[string]*FieldSpec)
			collectFields(schema.Root, &leaves, &objects, parents, &tableFields)
			labels := doc.Labels(LabelsOpts{IncludeBare: true})

			m, err := NewMatcher(MatcherOpts{
				Leaves:      leaves,
				ExtraLeaves: tableFields,
				Objects:     objects,
				Labels:      labels,
				Scorer:      nil,
				MaxTexts:    4000,
			})
			if err != nil {
				t.Fatalf("NewMatcher: %v", err)
			}
			if m.SemanticUsed || m.SemanticPartial {
				t.Errorf("lexicon-only matcher: SemanticUsed=%v SemanticPartial=%v, want false/false", m.SemanticUsed, m.SemanticPartial)
			}

			leafByPath := make(map[string]*FieldSpec, len(leaves))
			for _, lf := range leaves {
				leafByPath[lf.Path] = lf
			}

			for text, want := range sc.NamesAField {
				if got := m.NamesAField(text); got != want {
					t.Errorf("NamesAField(%q) = %v, want %v", text, got, want)
				}
			}

			for _, p := range sc.Pairs {
				lf := leafByPath[p.Path]
				if gotLex := m.Lexical(lf, p.Text); !approxEqual(gotLex, p.Lexical, 1e-12) {
					t.Errorf("Lexical(%q, %q) = %.15g, want %.15g", p.Path, p.Text, gotLex, p.Lexical)
				}
				gotScore := m.Score(lf, p.Text)
				assertScoreEqual(t, fmt.Sprintf("Score(%q, %q)", p.Path, p.Text), gotScore, p.Score, 1e-12)

				if gotRival := m.Rival(lf, p.Text, gotScore.Combined); gotRival != p.Rival {
					t.Errorf("Rival(%q, %q) = %v, want %v", p.Path, p.Text, gotRival, p.Rival)
				}
				rivals := m.RivalsAtPar(lf, p.Text, gotScore.Combined)
				gotPaths := make([]string, len(rivals))
				for i, r := range rivals {
					gotPaths[i] = r.Path
				}
				wantPaths := p.RivalsAtPar
				if wantPaths == nil {
					wantPaths = []string{}
				}
				if !reflect.DeepEqual(gotPaths, wantPaths) {
					t.Errorf("RivalsAtPar(%q, %q) = %v, want %v", p.Path, p.Text, gotPaths, wantPaths)
				}
			}

			for _, lc := range sc.LabelChecks {
				if lc.LabelIndex >= len(labels) {
					t.Fatalf("label index %d out of range (len=%d)", lc.LabelIndex, len(labels))
				}
				lb := labels[lc.LabelIndex]
				if lb.Text != lc.LabelText {
					t.Errorf("label[%d].Text = %q, want %q", lc.LabelIndex, lb.Text, lc.LabelText)
				}
				gotSec, gotOK := m.Section(doc, lb)
				if lc.Section == nil {
					if gotOK {
						t.Errorf("Section(%q) = (%q, true), want none", lb.Text, gotSec)
					}
				} else if !gotOK || gotSec != *lc.Section {
					t.Errorf("Section(%q) = (%q, %v), want (%q, true)", lb.Text, gotSec, gotOK, *lc.Section)
				}

				for _, pl := range lc.PerLeaf {
					lf := leafByPath[pl.Path]
					if gotQ := m.Qualified(doc, lb, lf); gotQ != pl.Qualified {
						t.Errorf("Qualified(%q, %q) = %v, want %v", lb.Text, pl.Path, gotQ, pl.Qualified)
					}
					parent := parents[pl.Path]
					if gotCtx := m.Context(doc, lb, parent); !approxEqual(gotCtx, pl.Context, 1e-12) {
						t.Errorf("Context(%q, %q) = %.15g, want %.15g", lb.Text, pl.Path, gotCtx, pl.Context)
					}
				}
			}
		})
	}
}

func TestMatcherDifferentialSemantic(t *testing.T) {
	cases := loadMatcherCases(t)
	limits := defaultTestLimits(t)

	for _, sc := range cases.Semantic {
		t.Run(sc.Name, func(t *testing.T) {
			schema, err := ParseSchema(sc.SchemaJSON, limits)
			if err != nil {
				t.Fatalf("ParseSchema: %v", err)
			}
			var leaves, objects, tableFields []*FieldSpec
			parents := make(map[string]*FieldSpec)
			collectFields(schema.Root, &leaves, &objects, parents, &tableFields)

			labels := make([]Label, len(sc.LabelTexts))
			for i, txt := range sc.LabelTexts {
				labels[i] = Label{Text: txt, Kind: "colon"}
			}

			var competitors map[string]bool
			if sc.Competitors != nil {
				competitors = make(map[string]bool, len(sc.Competitors))
				for _, c := range sc.Competitors {
					competitors[c] = true
				}
			}

			scorer := &tableScorer{name: "stand-in", vectors: sc.Vectors}
			m, err := NewMatcher(MatcherOpts{
				Leaves:            leaves,
				ExtraLeaves:       tableFields,
				Objects:           objects,
				Labels:            labels,
				Competitors:       competitors,
				Scorer:            scorer,
				MaxTexts:          sc.MaxTexts,
				AllowSemanticOnly: sc.AllowSemanticOnly,
			})
			if err != nil {
				t.Fatalf("NewMatcher: %v", err)
			}

			if m.SemanticUsed != sc.SemanticUsed {
				t.Errorf("SemanticUsed = %v, want %v", m.SemanticUsed, sc.SemanticUsed)
			}
			if m.SemanticPartial != sc.SemanticPartial {
				t.Errorf("SemanticPartial = %v, want %v", m.SemanticPartial, sc.SemanticPartial)
			}
			gotAsked := scorer.asked
			if gotAsked == nil {
				gotAsked = []int{}
			}
			wantAsked := sc.ExpectedAsked
			if wantAsked == nil {
				wantAsked = []int{}
			}
			if !reflect.DeepEqual(gotAsked, wantAsked) {
				t.Errorf("scorer.asked = %v, want %v", gotAsked, wantAsked)
			}

			specByPath := make(map[string]*FieldSpec, len(leaves)+len(tableFields))
			for _, lf := range leaves {
				specByPath[lf.Path] = lf
			}
			for _, ef := range tableFields {
				specByPath[ef.Path] = ef
			}

			for _, item := range sc.Scores {
				spec := specByPath[item.Path]
				if spec == nil {
					t.Fatalf("spec %q not found", item.Path)
				}
				got := m.Score(spec, item.Text)
				assertScoreEqual(t, fmt.Sprintf("Score(%q, %q)", item.Path, item.Text), got, item.Score, 1e-6)

				if gotRival := m.Rival(spec, item.Text, got.Combined); gotRival != item.Rival {
					t.Errorf("Rival(%q, %q) = %v, want %v", item.Path, item.Text, gotRival, item.Rival)
				}
				rivals := m.RivalsAtPar(spec, item.Text, got.Combined)
				gotPaths := make([]string, len(rivals))
				for i, r := range rivals {
					gotPaths[i] = r.Path
				}
				wantPaths := item.RivalsAtPar
				if wantPaths == nil {
					wantPaths = []string{}
				}
				if !reflect.DeepEqual(gotPaths, wantPaths) {
					t.Errorf("RivalsAtPar(%q, %q) = %v, want %v", item.Path, item.Text, gotPaths, wantPaths)
				}
			}
		})
	}
}

// --- Ported unit tests from tests/test_ocr_fields_semantic_bounds.py -------------------------

type hashUnitScorer struct {
	dim   int
	asked []int
}

func (s *hashUnitScorer) Name() string { return "hash-unit" }

func (s *hashUnitScorer) Embed(texts []string) ([][]float32, error) {
	s.asked = append(s.asked, len(texts))
	out := make([][]float32, len(texts))
	for i, t := range texts {
		vec := make([]float32, s.dim)
		var h uint64 = 14695981039346656037
		for j := 0; j < len(t); j++ {
			h ^= uint64(t[j])
			h *= 1099511628211
		}
		var normSq float32
		for d := 0; d < s.dim; d++ {
			h ^= h >> 12
			h ^= h << 25
			h ^= h >> 27
			v := float32((h*2685821657736338717)%1000)/1000.0 + 1.0
			vec[d] = v
			normSq += v * v
		}
		norm := float32(math.Sqrt(float64(normSq)))
		for d := 0; d < s.dim; d++ {
			vec[d] /= norm
		}
		out[i] = vec
	}
	return out, nil
}

func TestMatcherBudgetCoversSchemaAndLabels(t *testing.T) {
	desc := "apa saja"
	leaves := make([]*FieldSpec, 60)
	for i := range leaves {
		aliases := make([]string, 10)
		for j := range aliases {
			aliases[j] = fmt.Sprintf("alias_%d_%d", i, j)
		}
		leaves[i] = &FieldSpec{
			Name:        fmt.Sprintf("field_%d", i),
			Path:        fmt.Sprintf("field_%d", i),
			Type:        "string",
			Description: &desc,
			Aliases:     aliases,
		}
	}
	labels := make([]Label, 300)
	for i := range labels {
		labels[i] = Label{Text: fmt.Sprintf("Label %d", i), Kind: "colon"}
	}

	scorer := &hashUnitScorer{dim: 8}
	m, err := NewMatcher(MatcherOpts{
		Leaves:   leaves,
		Labels:   labels,
		Scorer:   scorer,
		MaxTexts: 400,
	})
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}
	totalAsked := 0
	for _, n := range scorer.asked {
		totalAsked += n
	}
	if totalAsked > 400 {
		t.Errorf("total embedded texts = %d, want <= 400", totalAsked)
	}
	if !m.SemanticPartial || !m.SemanticUsed {
		t.Errorf("got SemanticPartial=%v SemanticUsed=%v, want true/true", m.SemanticPartial, m.SemanticUsed)
	}
}

func TestMatcherTableSizeAndClearTopPerformance(t *testing.T) {
	leaves := make([]*FieldSpec, 30)
	for i := range leaves {
		name := fmt.Sprintf("kode_f%04d", i)
		leaves[i] = &FieldSpec{Name: name, Path: name, Type: "string"}
	}
	labels := make([]Label, 1000)
	for i := range labels {
		labels[i] = Label{Text: fmt.Sprintf("Kode w%04d", i), Kind: "colon"}
	}
	scorer := &hashUnitScorer{dim: 4}
	m, err := NewMatcher(MatcherOpts{
		Leaves:   leaves,
		Labels:   labels,
		Scorer:   scorer,
		MaxTexts: 4000,
	})
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}
	if !m.SemanticUsed || len(m.best) != 30*1000 {
		t.Fatalf("unexpected best table: used=%v len=%d", m.SemanticUsed, len(m.best))
	}

	started := time.Now()
	for _, lf := range leaves {
		for _, lb := range labels {
			_ = m.Score(lf, lb.Text)
		}
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("30,000 Score calls took %v, want < 5s", took)
	}
}

type failingScorer struct{ err error }

func (f failingScorer) Name() string                          { return "failing" }
func (f failingScorer) Embed(_ []string) ([][]float32, error) { return nil, f.err }

func TestMatcherScorerErrorPropagation(t *testing.T) {
	wantErr := errors.New("boom")
	_, err := NewMatcher(MatcherOpts{
		Leaves:   []*FieldSpec{{Name: "nama", Path: "nama", Type: "string"}},
		Labels:   []Label{{Text: "Nama", Kind: "colon"}},
		Scorer:   failingScorer{err: wantErr},
		MaxTexts: 100,
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("NewMatcher error = %v, want %v", err, wantErr)
	}
}
