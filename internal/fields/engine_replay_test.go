package fields

// The baseline engine's own inputs and answers for every document of its field corpora
// (scripts/gen_fields_engine_cases.py). The Go engine is given the same pages, the same
// re-read and glyph answers, and must reach the same outcome. No OCR is involved.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/ocr"
)

type replayBox []float64

func (b replayBox) box() *Box {
	if len(b) != 4 {
		return nil
	}
	return &Box{X: b[0], Y: b[1], Width: b[2], Height: b[3]}
}

type replayResult struct {
	Path          string       `json:"path"`
	Status        string       `json:"status"`
	Reason        *string      `json:"reason"`
	Page          *int         `json:"page"`
	SourceText    *string      `json:"source_text"`
	Refs          [][4]int     `json:"refs"`
	Box           replayBox    `json:"box"`
	OCRConfidence *float64     `json:"ocr_confidence"`
	MatchScore    *float64     `json:"match_score"`
	Basis         *string      `json:"basis"`
	Steps         []string     `json:"steps"`
	SourceFields  []string     `json:"source_fields"`
	ReferenceDate *string      `json:"reference_date"`
	Candidates    []replayCand `json:"candidates"`
	Required      bool         `json:"required"`
}

type replayCand struct {
	Page       *int     `json:"page"`
	SourceText *string  `json:"source_text"`
	MatchScore *float64 `json:"match_score"`
	Value      any      `json:"value"`
	Reason     *string  `json:"reason"`
}

type replayCase struct {
	ID      string `json:"id"`
	File    string `json:"file"`
	Schema  string `json:"schema"`
	Options string `json:"options"`
	Lines   []struct {
		Page  int       `json:"page"`
		Index int       `json:"index"`
		Text  string    `json:"text"`
		Box   replayBox `json:"box"`
		Words []struct {
			Text       string    `json:"text"`
			Confidence *float64  `json:"confidence"`
			Box        replayBox `json:"box"`
		} `json:"words"`
	} `json:"lines"`
	Methods   map[string]string `json:"methods"`
	Languages []string          `json:"languages"`
	Rereads   []struct {
		Page      int       `json:"page"`
		Box       replayBox `json:"box"`
		Languages []string  `json:"languages"`
		Scale     float64   `json:"scale"`
		Text      *string   `json:"text"`
	} `json:"rereads"`
	Glyphs []struct {
		Page     int       `json:"page"`
		Box      replayBox `json:"box"`
		Text     string    `json:"text"`
		Evidence *[]struct {
			Index  int      `json:"index"`
			Char   string   `json:"char"`
			Why    string   `json:"why"`
			Allows []string `json:"allows"`
		} `json:"evidence"`
	} `json:"glyphs"`
	Outcome struct {
		Results      []replayResult  `json:"results"`
		Data         json.RawMessage `json:"data"`
		Verification map[string]int  `json:"verification"`
		Provenance   map[string]struct {
			Table  string   `json:"table"`
			Record int      `json:"record"`
			Column string   `json:"column"`
			Page   int      `json:"page"`
			Refs   [][4]int `json:"refs"`
		} `json:"provenance"`
	} `json:"outcome"`
	Response json.RawMessage `json:"response"`
	// Settings of a fuzz case; nil is the service's defaults.
	Engine *struct {
		MaxArrayItems  int     `json:"max_array_items"`
		MaxRereads     int     `json:"max_rereads"`
		VerifyBelow    float64 `json:"verify_below"`
		VerifyScope    string  `json:"verify_scope"`
		GlyphMode      string  `json:"glyph_mode"`
		MaxVerifyScale float64 `json:"max_verify_scale"`
	} `json:"engine"`
}

func loadReplayCases(t *testing.T, path string) []replayCase {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	var cases []replayCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func (c *replayCase) document() *DocumentModel {
	var pages []Page
	at := map[int]int{}
	for _, line := range c.Lines {
		i, ok := at[line.Page]
		if !ok {
			i = len(pages)
			at[line.Page] = i
			pages = append(pages, Page{Page: line.Page, Method: c.Methods[fmt.Sprint(line.Page)]})
		}
		words := make([]Word, len(line.Words))
		for n, w := range line.Words {
			words[n] = Word{Index: n, Text: w.Text, Confidence: w.Confidence, Box: w.Box.box()}
		}
		pages[i].Lines = append(pages[i].Lines, Line{Index: line.Index, Text: line.Text, Box: line.Box.box(), Words: words})
	}
	return DocumentModelFromPages(pages)
}

func baselineEngine() *Engine {
	return &Engine{MaxTexts: 4000, MaxArrayItems: 200, MaxRereads: 12, VerifyBelow: 0.85,
		VerifyScope: "critical", GlyphMode: "suggest", MaxVerifyScale: 3.0}
}

func show(v any) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return fmt.Sprintf("%v (%v)", v, err)
	}
	return strings.TrimSpace(buf.String())
}

func candidateValue(v any) any {
	switch d := v.(type) {
	case Date:
		return d.ISOFormat()
	case *Date:
		return d.ISOFormat()
	case DateTime:
		return strings.Replace(d.ISOFormat(), "T", " ", 1)
	case *Decimal:
		return d.String()
	}
	return v
}

func resultsOf(outcome *Outcome) []replayResult {
	out := make([]replayResult, len(outcome.Results))
	for i, r := range outcome.Results {
		got := replayResult{Path: r.Path, Status: r.Status, Reason: r.Reason, Page: r.Page, SourceText: r.SourceText,
			Refs: [][4]int{}, OCRConfidence: r.OCRConfidence, MatchScore: r.MatchScore, Basis: r.Basis,
			Steps: append([]string{}, r.Steps...), SourceFields: append([]string{}, r.SourceFields...),
			Candidates: []replayCand{}, Required: r.Required}
		for _, ref := range r.Refs {
			got.Refs = append(got.Refs, [4]int{ref.Page, ref.Line, ref.Start, ref.End})
		}
		if r.Box != nil {
			got.Box = replayBox{r.Box.X, r.Box.Y, r.Box.Width, r.Box.Height}
		}
		if r.ReferenceDate != nil {
			iso := r.ReferenceDate.Format("2006-01-02")
			got.ReferenceDate = &iso
		}
		for _, c := range r.Candidates {
			page, text, score := c.Page, c.SourceText, c.MatchScore
			got.Candidates = append(got.Candidates, replayCand{Page: &page, SourceText: &text,
				MatchScore: &score, Value: candidateValue(c.Value), Reason: c.Reason})
		}
		out[i] = got
	}
	return out
}

type askedQuestions struct {
	rereads, glyphs map[int]bool
	problems        []string
}

type answered struct {
	RunOpts
	counts *askedQuestions
}

// recordedAnswers gives the engine the baseline's answers. The same question may be answered
// differently the next time, so answers are used in the order they were recorded.
func recordedAnswers(c *replayCase) answered {
	asked := &askedQuestions{rereads: map[int]bool{}, glyphs: map[int]bool{}}
	reread := func(page int, box Box, languages []string, scale float64) (string, error) {
		for i, r := range c.Rereads {
			if !asked.rereads[i] && r.Page == page && *r.Box.box() == box && slices.Equal(r.Languages, languages) && r.Scale == scale {
				asked.rereads[i] = true
				if r.Text == nil {
					return "", nil
				}
				return *r.Text, nil
			}
		}
		asked.problems = append(asked.problems, fmt.Sprintf("unrecorded reread page=%d box=%v scale=%v", page, box, scale))
		return "", nil
	}
	glyphs := func(page int, box Box, text string) ([]ocr.Evidence, error) {
		for i, g := range c.Glyphs {
			if !asked.glyphs[i] && g.Page == page && *g.Box.box() == box && g.Text == text {
				asked.glyphs[i] = true
				if g.Evidence == nil {
					return nil, nil
				}
				out := []ocr.Evidence{}
				for _, e := range *g.Evidence {
					out = append(out, ocr.Evidence{Index: e.Index, Char: e.Char, Why: e.Why, Allows: e.Allows})
				}
				return out, nil
			}
		}
		asked.problems = append(asked.problems, fmt.Sprintf("unrecorded glyph question page=%d %q", page, text))
		return nil, nil
	}
	return answered{RunOpts{Reread: reread, Glyphs: glyphs, Languages: c.Languages}, asked}
}

// replay runs one recorded case and says every way the outcome differs.
func replay(t *testing.T, c *replayCase) (diffs []string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			diffs = append(diffs, fmt.Sprintf("panic: %v", r))
		}
	}()
	settings, err := config.Load("ocr")
	if err != nil {
		t.Fatal(err)
	}
	options, err := ParseOptions(c.Options)
	if err != nil {
		return []string{"options: " + err.Error()}
	}
	schema, err := ParseSchema(c.Schema, LimitsFromSettings(settings.OCR))
	if err != nil {
		return []string{"schema: " + err.Error()}
	}

	answers := recordedAnswers(c)
	asked := answers.counts
	engine := baselineEngine()
	if s := c.Engine; s != nil {
		engine.MaxArrayItems, engine.MaxRereads, engine.VerifyBelow = s.MaxArrayItems, s.MaxRereads, s.VerifyBelow
		engine.VerifyScope, engine.GlyphMode, engine.MaxVerifyScale = s.VerifyScope, s.GlyphMode, s.MaxVerifyScale
	}
	outcome, err := engine.Run(context.Background(), c.document(), schema, options, answers.RunOpts)
	if err != nil {
		return append(diffs, "run: "+err.Error())
	}

	diffs = append(diffs, asked.problems...)
	if len(asked.rereads) != len(c.Rereads) || len(asked.glyphs) != len(c.Glyphs) {
		diffs = append(diffs, fmt.Sprintf("questions: want %d rereads and %d glyph looks, asked %d and %d",
			len(c.Rereads), len(c.Glyphs), len(asked.rereads), len(asked.glyphs)))
	}

	want, got := c.Outcome.Results, resultsOf(outcome)
	wantPaths, gotPaths := []string{}, []string{}
	byPath := map[string]replayResult{}
	for _, r := range got {
		gotPaths = append(gotPaths, r.Path)
		byPath[r.Path] = r
	}
	for _, w := range want {
		wantPaths = append(wantPaths, w.Path)
		g, ok := byPath[w.Path]
		if !ok {
			diffs = append(diffs, "missing result "+w.Path+" "+show(w))
			continue
		}
		wv, gv := reflect.ValueOf(w), reflect.ValueOf(g)
		for i := 0; i < wv.NumField(); i++ {
			a, b := show(wv.Field(i).Interface()), show(gv.Field(i).Interface())
			name := wv.Type().Field(i).Name
			if a == "null" && b == "[]" || a == "[]" && b == "null" {
				continue
			}
			if a != b {
				diffs = append(diffs, fmt.Sprintf("%s.%s: want %s got %s", w.Path, name, a, b))
			}
		}
	}
	if !slices.Equal(wantPaths, gotPaths) {
		diffs = append(diffs, fmt.Sprintf("result paths: want %v got %v", wantPaths, gotPaths))
	}

	var compact bytes.Buffer
	if err := json.Compact(&compact, c.Outcome.Data); err != nil {
		t.Fatal(err)
	}
	if data := show(outcome.Data); data != compact.String() {
		diffs = append(diffs, fmt.Sprintf("data: want %s\n          got %s", compact.String(), data))
	}
	if show(outcome.Verification) != show(c.Outcome.Verification) {
		diffs = append(diffs, fmt.Sprintf("verification: want %s got %s", show(c.Outcome.Verification), show(outcome.Verification)))
	}
	paths := []string{}
	for path := range c.Outcome.Provenance {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	if len(outcome.Provenance) != len(paths) {
		diffs = append(diffs, fmt.Sprintf("provenance: want %d entries got %d", len(paths), len(outcome.Provenance)))
	}
	for _, path := range paths {
		w, g := c.Outcome.Provenance[path], outcome.Provenance[path]
		refs := [][4]int{}
		for _, ref := range g.Refs {
			refs = append(refs, [4]int{ref.Page, ref.Line, ref.Start, ref.End})
		}
		if w.Table != g.Table || w.Record != g.Record || w.Column != g.Column || w.Page != g.Page || !slices.Equal(w.Refs, refs) {
			diffs = append(diffs, fmt.Sprintf("provenance %s: want %s got %s", path, show(w), show(g)))
		}
	}
	return diffs
}

// FSA_FIELDS_REPLAY names a larger fuzz recording (scripts/gen_fields_engine_fuzz.py).
func TestEngineReplaysTheBaseline(t *testing.T) {
	files := map[string]int{"testdata/engine_cases.json.gz": 220}
	if extra := os.Getenv("FSA_FIELDS_REPLAY"); extra != "" {
		files[extra] = 1
	}
	for path, least := range files {
		cases := loadReplayCases(t, path)
		if len(cases) < least {
			t.Fatalf("%s: only %d recorded documents", path, len(cases))
		}
		failed := 0
		for i := range cases {
			c := &cases[i]
			if diffs := replay(t, c); len(diffs) > 0 {
				failed++
				if failed <= 8 {
					if len(diffs) > 5 {
						diffs = append(diffs[:5], fmt.Sprintf("... and %d more", len(diffs)-5))
					}
					t.Errorf("%s:\n  %s", c.ID, strings.Join(diffs, "\n  "))
				}
			}
		}
		if failed > 0 {
			t.Errorf("%s: %d of %d documents differ from the baseline", path, failed, len(cases))
		}
		t.Logf("%s: %d documents replayed", path, len(cases))
	}
}
