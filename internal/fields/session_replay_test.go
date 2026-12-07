//go:build opencv

package fields

// The whole chain on real files: the Go engine reads the document with Tesseract, asks its own
// document session to look again, and must see what the baseline saw and answer what it answered.
// FSA_FIELDS_CORPUS names a directory of rendered corpus documents (bin/fields-corpus after
// scripts/gen_fields_engine_cases.py); without it the few documents under testdata/session run.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/ocr"
)

func corpusTesseract(t *testing.T) (*ocr.Tesseract, *config.Settings) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(root, "bin", "native", "fsa-pdfium-worker")
	if _, err := os.Stat(worker); err != nil {
		t.Fatalf("the PDF worker is not built (scripts/build_native_helpers.sh): %v", err)
	}
	env := map[string]string{
		"FSA_OCR_ENABLED": "true", "FSA_OCR_TESSDATA_DIR": filepath.Join(root, "models", "ocr", "tessdata"),
		"FSA_OCR_TEMP_DIR": t.TempDir(), "FSA_OCR_PDF_WORKER_COMMAND": worker,
	}
	settings, err := config.LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "ocr")
	if err != nil {
		t.Fatal(err)
	}
	settings.OCR.PDFWorkerCommand = []string{worker}
	return ocr.NewTesseract(&settings.OCR), settings
}

func TestCorpusDocumentsEndToEnd(t *testing.T) {
	dir := os.Getenv("FSA_FIELDS_CORPUS")
	if dir == "" {
		dir = "testdata/session"
	}
	tesseract, settings := corpusTesseract(t)
	cases := loadReplayCases(t, "testdata/engine_cases.json.gz")
	// What one version of the engine saw says nothing about another's, confidences first of all:
	// the Python service on such a host would not repeat the recording either.
	if recorded, here := recordedEngine(t, cases[0].Response), tesseract.Version(context.Background()); recorded != here {
		t.Skipf("the recordings were made with Tesseract %s; this host has %s", recorded, here)
	}
	ran, failed, rereads, looks := 0, 0, 0, 0
	for _, c := range cases {
		path, err := filepath.Abs(filepath.Join(dir, c.File))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		ran++
		rereads, looks = rereads+len(c.Rereads), looks+len(c.Glyphs)
		if diffs := endToEnd(t, tesseract, settings, &c, path); len(diffs) > 0 {
			failed++
			if failed <= 8 {
				if len(diffs) > 6 {
					diffs = diffs[:6]
				}
				t.Errorf("%s:\n  %s", c.ID, strings.Join(diffs, "\n  "))
			}
		}
	}
	if ran == 0 || (os.Getenv("FSA_FIELDS_CORPUS") != "" && ran < 220) {
		t.Fatalf("only %d documents found in %s", ran, dir)
	}
	if failed > 0 {
		t.Errorf("%d of %d documents differ from the baseline", failed, ran)
	}
	t.Logf("%d documents read end to end (%d re-reads, %d glyph looks recorded)", ran, rereads, looks)
}

func recordedEngine(t *testing.T, response json.RawMessage) string {
	t.Helper()
	var answer struct {
		Meta struct {
			Document struct {
				EngineVersion string `json:"engine_version"`
			} `json:"document"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(response, &answer); err != nil || answer.Meta.Document.EngineVersion == "" {
		t.Fatalf("the recording does not name its engine version: %v", err)
	}
	return answer.Meta.Document.EngineVersion
}

func endToEnd(t *testing.T, tesseract *ocr.Tesseract, settings *config.Settings, c *replayCase, path string) (diffs []string) {
	t.Helper()
	ctx := context.Background()
	options, err := ParseOptions(c.Options)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := ParseSchema(c.Schema, LimitsFromSettings(settings.OCR))
	if err != nil {
		t.Fatal(err)
	}
	params, err := tesseract.Parameters("", "word", "auto", nil, nil)
	if err != nil {
		return []string{"parameters: " + err.Error()}
	}
	kind := strings.TrimPrefix(filepath.Ext(path), ".")
	read, err := tesseract.Read(ctx, path, kind, params)
	if err != nil {
		return []string{"read: " + err.Error()}
	}
	doc := DocumentModelFromOCRDocument(read)

	// What the engine is handed must be what the baseline's engine was handed.
	want := c.document()
	if show(lineShapes(doc)) != show(lineShapes(want)) {
		return []string{firstDifference(lineShapes(want), lineShapes(doc))}
	}

	session := tesseract.NewSession(path, kind, read)
	reread := func(page int, box Box, languages []string, scale float64) (string, error) {
		return session.Reread(ctx, page, ocr.BoxOut(box), languages, scale)
	}
	glyphs := func(page int, box Box, text string) ([]ocr.Evidence, error) {
		return session.Glyphs(ctx, page, ocr.BoxOut(box), text)
	}

	// Every question the baseline asked gets the baseline's answer.
	for _, r := range c.Rereads {
		got, err := reread(r.Page, *r.Box.box(), r.Languages, r.Scale)
		expected := ""
		if r.Text != nil {
			expected = *r.Text
		}
		if err != nil || got != expected {
			diffs = append(diffs, fmt.Sprintf("reread page %d %v x%v: want %q got %q %v", r.Page, r.Box, r.Scale, expected, got, err))
		}
	}
	for _, g := range c.Glyphs {
		got, err := glyphs(g.Page, *g.Box.box(), g.Text)
		var expected []ocr.Evidence
		if g.Evidence != nil {
			for _, e := range *g.Evidence {
				expected = append(expected, ocr.Evidence{Index: e.Index, Char: e.Char, Why: e.Why, Allows: e.Allows})
			}
		}
		if err != nil || show(expected) != show(got) && len(expected)+len(got) > 0 {
			diffs = append(diffs, fmt.Sprintf("glyphs %q: want %s got %s %v", g.Text, show(expected), show(got), err))
		}
	}

	outcome, err := baselineEngine().Run(ctx, doc, schema, options,
		RunOpts{Reread: reread, Glyphs: glyphs, Languages: params.Languages})
	if err != nil {
		return append(diffs, "run: "+err.Error())
	}
	if show(resultsOf(outcome)) != show(normalised(c.Outcome.Results)) {
		diffs = append(diffs, firstDifference(normalised(c.Outcome.Results), resultsOf(outcome)))
	}
	if show(outcome.Verification) != show(c.Outcome.Verification) {
		diffs = append(diffs, fmt.Sprintf("verification: want %s got %s", show(c.Outcome.Verification), show(outcome.Verification)))
	}
	return diffs
}

// normalised writes the recorded results' empty lists the way resultsOf writes them.
func normalised(results []replayResult) []replayResult {
	out := append([]replayResult{}, results...)
	for i := range out {
		if out[i].Refs == nil {
			out[i].Refs = [][4]int{}
		}
		if out[i].Steps == nil {
			out[i].Steps = []string{}
		}
		if out[i].SourceFields == nil {
			out[i].SourceFields = []string{}
		}
		if out[i].Candidates == nil {
			out[i].Candidates = []replayCand{}
		}
	}
	return out
}

func lineShapes(doc *DocumentModel) []any {
	var out []any
	for _, line := range doc.Lines {
		words := []any{}
		for _, w := range line.Words {
			words = append(words, []any{w.Text, w.Confidence, w.Box})
		}
		out = append(out, []any{line.Page, line.Index, doc.Method(line.Page), line.Text, line.Box, words})
	}
	return out
}

func firstDifference[T any](want, got []T) string {
	for i := 0; i < max(len(want), len(got)); i++ {
		a, b := "(nothing)", "(nothing)"
		if i < len(want) {
			a = show(want[i])
		}
		if i < len(got) {
			b = show(got[i])
		}
		if a != b {
			return fmt.Sprintf("item %d: want %.600s\n      got %.600s", i, a, b)
		}
	}
	return "same items, different encoding"
}
