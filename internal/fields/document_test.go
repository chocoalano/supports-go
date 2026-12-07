package fields

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/esas/supports-go/internal/ocr"
)

type jsonBox struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

func (jb *jsonBox) toBox() *Box {
	if jb == nil {
		return nil
	}
	return &Box{X: jb.X, Y: jb.Y, Width: jb.Width, Height: jb.Height}
}

type jsonRef struct {
	Page  int `json:"page"`
	Line  int `json:"line"`
	Start int `json:"start"`
	End   int `json:"end"`
}

func (jr *jsonRef) toRef() *Ref {
	if jr == nil {
		return nil
	}
	return &Ref{Page: jr.Page, Line: jr.Line, Start: jr.Start, End: jr.End}
}

type jsonWord struct {
	Index      int      `json:"index"`
	Text       string   `json:"text"`
	Confidence *float64 `json:"confidence"`
	Box        *jsonBox `json:"box"`
}

type jsonLine struct {
	Index      int        `json:"index"`
	Text       string     `json:"text"`
	Confidence *float64   `json:"confidence"`
	Box        *jsonBox   `json:"box"`
	Words      []jsonWord `json:"words"`
}

type jsonPage struct {
	Page            int        `json:"page"`
	Method          string     `json:"method"`
	Status          string     `json:"status"`
	Text            string     `json:"text"`
	Confidence      *float64   `json:"confidence"`
	Lines           []jsonLine `json:"lines"`
	Warnings        []string   `json:"warnings"`
	RotationApplied int        `json:"rotation_applied"`
}

func (jp jsonPage) toPage() Page {
	lines := make([]Line, len(jp.Lines))
	for i, jl := range jp.Lines {
		words := make([]Word, len(jl.Words))
		for j, jw := range jl.Words {
			words[j] = Word{
				Index:      jw.Index,
				Text:       jw.Text,
				Confidence: jw.Confidence,
				Box:        jw.Box.toBox(),
			}
		}
		lines[i] = Line{
			Index:      jl.Index,
			Text:       jl.Text,
			Confidence: jl.Confidence,
			Box:        jl.Box.toBox(),
			Words:      words,
		}
	}
	return Page{
		Page:            jp.Page,
		Method:          jp.Method,
		Status:          jp.Status,
		Text:            jp.Text,
		Confidence:      jp.Confidence,
		Lines:           lines,
		Warnings:        jp.Warnings,
		RotationApplied: jp.RotationApplied,
	}
}

type jsonLabelOut struct {
	Text             string    `json:"text"`
	Kind             string    `json:"kind"`
	SegmentRef       jsonRef   `json:"segment_ref"`
	Inline           *jsonRef  `json:"inline"`
	InlineText       *string   `json:"inline_text"`
	StandsAsLabel    bool      `json:"stands_as_label"`
	ValuesRight      []jsonRef `json:"values_right"`
	ValuesRightTexts []*string `json:"values_right_texts"`
	ValuesBelow      []jsonRef `json:"values_below"`
	ValuesBelowTexts []*string `json:"values_below_texts"`
	HeadingsAbove    []string  `json:"headings_above"`
}

type documentCasesFile struct {
	BoxClamped []struct {
		Args   []float64 `json:"args"`
		Result *jsonBox  `json:"result"`
	} `json:"box_clamped"`
	BoxFromPixels []struct {
		Args   []float64 `json:"args"`
		Result *jsonBox  `json:"result"`
	} `json:"box_from_pixels"`
	BoxUnion []struct {
		A      jsonBox `json:"a"`
		B      jsonBox `json:"b"`
		Result jsonBox `json:"result"`
	} `json:"box_union"`
	Layout struct {
		PageW    int `json:"page_w"`
		PageH    int `json:"page_h"`
		RawWords []struct {
			Text       string   `json:"text"`
			Confidence *float64 `json:"confidence"`
			Left       int      `json:"left"`
			Top        int      `json:"top"`
			Width      int      `json:"width"`
			Height     int      `json:"height"`
			Group      [3]int   `json:"group"`
		} `json:"raw_words"`
		LinesWithWords    []jsonLine `json:"lines_with_words"`
		LinesWithoutWords []jsonLine `json:"lines_without_words"`
		RenumberInput     []jsonLine `json:"renumber_input"`
		Renumbered        []jsonLine `json:"renumbered"`
		MeanConfidences   []struct {
			Values []*float64 `json:"values"`
			Result *float64   `json:"result"`
		} `json:"mean_confidences"`
	} `json:"layout"`
	Separators []struct {
		Text        string `json:"text"`
		ValueOffset int    `json:"value_offset"`
		Remainder   string `json:"remainder"`
		CleanLabel  string `json:"clean_label"`
	} `json:"separators"`
	LabelChecks []struct {
		Text           string `json:"text"`
		CleanLabel     string `json:"clean_label"`
		PlausibleLabel bool   `json:"plausible_label"`
		IsCaption      bool   `json:"is_caption"`
	} `json:"label_checks"`
	Scenarios []struct {
		Name           string     `json:"name"`
		Pages          []jsonPage `json:"pages"`
		CharacterCount int        `json:"character_count"`
		PageNumbers    []int      `json:"page_numbers"`
		PageMetrics    map[string]struct {
			Method     string  `json:"method"`
			Slope      float64 `json:"slope"`
			Pitch      float64 `json:"pitch"`
			TextHeight float64 `json:"text_height"`
		} `json:"page_metrics"`
		Lines []struct {
			Page       int      `json:"page"`
			Index      int      `json:"index"`
			Text       string   `json:"text"`
			Box        *jsonBox `json:"box"`
			Confidence *float64 `json:"confidence"`
			Segments   []struct {
				Index    int      `json:"index"`
				Start    int      `json:"start"`
				End      int      `json:"end"`
				Text     string   `json:"text"`
				Box      *jsonBox `json:"box"`
				Row      int      `json:"row"`
				LabelsIn *struct {
					Text   string   `json:"text"`
					Kind   string   `json:"kind"`
					Inline *jsonRef `json:"inline"`
				} `json:"labels_in"`
			} `json:"segments"`
		} `json:"lines"`
		Rows map[string][]struct {
			Index    int     `json:"index"`
			Top      float64 `json:"top"`
			Bottom   float64 `json:"bottom"`
			Center   float64 `json:"center"`
			Segments []struct {
				Page  int      `json:"page"`
				Line  int      `json:"line"`
				Index int      `json:"index"`
				Start int      `json:"start"`
				End   int      `json:"end"`
				Text  string   `json:"text"`
				Box   *jsonBox `json:"box"`
				Row   int      `json:"row"`
			} `json:"segments"`
		} `json:"rows"`
		LabelsStrict []jsonLabelOut `json:"labels_strict"`
		LabelsBare   []jsonLabelOut `json:"labels_bare"`
		Dash         *struct {
			Fields []string       `json:"fields"`
			Labels []jsonLabelOut `json:"labels"`
		} `json:"dash"`
		Refs []struct {
			Ref             jsonRef  `json:"ref"`
			TextOf          *string  `json:"text_of"`
			BoxOf           *jsonBox `json:"box_of"`
			ConfidenceOf    *float64 `json:"confidence_of"`
			MinConfidenceOf *float64 `json:"min_confidence_of"`
			SegmentAtText   *string  `json:"segment_at_text"`
		} `json:"refs"`
		Continuations []struct {
			Ref       jsonRef   `json:"ref"`
			StopTexts []string  `json:"stop_texts"`
			MaxLines  int       `json:"max_lines"`
			Result    []jsonRef `json:"result"`
			Texts     []*string `json:"texts"`
		} `json:"continuations"`
		LevelOf *struct {
			Page  int     `json:"page"`
			Box   jsonBox `json:"box"`
			Level float64 `json:"level"`
		} `json:"level_of"`
	} `json:"scenarios"`
	Results struct {
		OverallStatus []struct {
			Statuses         []string `json:"statuses"`
			CoverageComplete bool     `json:"coverage_complete"`
			Expected         string   `json:"expected"`
		} `json:"overall_status"`
		ReviewRequired []struct {
			Status         string `json:"status"`
			ReviewRequired bool   `json:"review_required"`
		} `json:"review_required"`
	} `json:"results"`
}

func loadDocumentCases(t *testing.T) documentCasesFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "document_cases.json"))
	if err != nil {
		t.Fatalf("read document_cases.json: %v", err)
	}
	var out documentCasesFile
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal document_cases.json: %v", err)
	}
	return out
}

func assertBoxPtrEqual(t *testing.T, ctx string, got *Box, want *jsonBox) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s: got box %+v, want nil", ctx, *got)
		}
		return
	}
	if got == nil {
		t.Errorf("%s: got nil box, want %+v", ctx, *want)
		return
	}
	if !approxEqual(got.X, want.X, 1e-9) ||
		!approxEqual(got.Y, want.Y, 1e-9) ||
		!approxEqual(got.Width, want.Width, 1e-9) ||
		!approxEqual(got.Height, want.Height, 1e-9) {
		t.Errorf("%s: got box %+v, want %+v", ctx, *got, *want)
	}
}

func assertFloatPtrEqual(t *testing.T, ctx string, got, want *float64, tol float64) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s: got %v, want nil", ctx, *got)
		}
		return
	}
	if got == nil {
		t.Errorf("%s: got nil, want %v", ctx, *want)
		return
	}
	if !approxEqual(*got, *want, tol) {
		t.Errorf("%s: got %.12g, want %.12g", ctx, *got, *want)
	}
}

func assertRefPtrEqual(t *testing.T, ctx string, got *Ref, want *jsonRef) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s: got ref %+v, want nil", ctx, *got)
		}
		return
	}
	if got == nil {
		t.Errorf("%s: got nil ref, want %+v", ctx, *want)
		return
	}
	w := *want.toRef()
	if *got != w {
		t.Errorf("%s: got ref %+v, want %+v", ctx, *got, w)
	}
}

func assertLabelsEqual(t *testing.T, ctx string, dm *DocumentModel, got []Label, want []jsonLabelOut) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: len=%d want %d (got=%+v)", ctx, len(got), len(want), got)
		return
	}
	for i, w := range want {
		g := got[i]
		pfx := ctx + "[" + strconv.Itoa(i) + ":" + w.Text + "]"
		if g.Text != w.Text {
			t.Errorf("%s.Text = %q, want %q", pfx, g.Text, w.Text)
		}
		if g.Kind != w.Kind {
			t.Errorf("%s.Kind = %q, want %q", pfx, g.Kind, w.Kind)
		}
		if g.Segment.Ref() != *w.SegmentRef.toRef() {
			t.Errorf("%s.Segment.Ref = %+v, want %+v", pfx, g.Segment.Ref(), *w.SegmentRef.toRef())
		}
		assertRefPtrEqual(t, pfx+".Inline", g.Inline, w.Inline)
		if g.Inline != nil {
			txt, ok := dm.TextOf(*g.Inline)
			if w.InlineText == nil {
				if ok {
					t.Errorf("%s.InlineText = %q, want nil", pfx, txt)
				}
			} else if !ok || txt != *w.InlineText {
				t.Errorf("%s.InlineText = (%q,%v), want %q", pfx, txt, ok, *w.InlineText)
			}
		}
		if gotStands := dm.StandsAsLabel(g); gotStands != w.StandsAsLabel {
			t.Errorf("%s.StandsAsLabel = %v, want %v", pfx, gotStands, w.StandsAsLabel)
		}
		vr := dm.ValuesRight(g)
		if len(vr) != len(w.ValuesRight) {
			t.Errorf("%s.ValuesRight len=%d want %d (got=%+v)", pfx, len(vr), len(w.ValuesRight), vr)
		} else {
			for j, wr := range w.ValuesRight {
				if vr[j] != *wr.toRef() {
					t.Errorf("%s.ValuesRight[%d] = %+v, want %+v", pfx, j, vr[j], *wr.toRef())
				}
				txt, ok := dm.TextOf(vr[j])
				if w.ValuesRightTexts[j] != nil && (!ok || txt != *w.ValuesRightTexts[j]) {
					t.Errorf("%s.ValuesRightText[%d] = %q, want %q", pfx, j, txt, *w.ValuesRightTexts[j])
				}
			}
		}
		vb := dm.ValuesBelow(g)
		if len(vb) != len(w.ValuesBelow) {
			t.Errorf("%s.ValuesBelow len=%d want %d (got=%+v)", pfx, len(vb), len(w.ValuesBelow), vb)
		} else {
			for j, wr := range w.ValuesBelow {
				if vb[j] != *wr.toRef() {
					t.Errorf("%s.ValuesBelow[%d] = %+v, want %+v", pfx, j, vb[j], *wr.toRef())
				}
				txt, ok := dm.TextOf(vb[j])
				if w.ValuesBelowTexts[j] != nil && (!ok || txt != *w.ValuesBelowTexts[j]) {
					t.Errorf("%s.ValuesBelowText[%d] = %q, want %q", pfx, j, txt, *w.ValuesBelowTexts[j])
				}
			}
		}
		ha := dm.HeadingsAbove(g)
		if ha == nil {
			ha = []string{}
		}
		if !reflect.DeepEqual(ha, w.HeadingsAbove) {
			t.Errorf("%s.HeadingsAbove = %#v, want %#v", pfx, ha, w.HeadingsAbove)
		}
	}
}

func TestTypesAndBoxDifferential(t *testing.T) {
	cases := loadDocumentCases(t)
	for i, tc := range cases.BoxClamped {
		got := BoxClamped(tc.Args[0], tc.Args[1], tc.Args[2], tc.Args[3])
		assertBoxPtrEqual(t, "BoxClamped["+strconv.Itoa(i)+"]", got, tc.Result)
	}
	// Non-finite BoxClamped checks
	if BoxClamped(math.NaN(), 0, 0.5, 0.5) != nil {
		t.Error("BoxClamped(NaN) should be nil")
	}
	if BoxClamped(0, math.Inf(1), 0.5, 0.5) != nil {
		t.Error("BoxClamped(+Inf) should be nil")
	}
	if BoxClamped(0, 0, math.Inf(-1), 0.5) != nil {
		t.Error("BoxClamped(-Inf) should be nil")
	}

	for i, tc := range cases.BoxFromPixels {
		got := BoxFromPixels(tc.Args[0], tc.Args[1], tc.Args[2], tc.Args[3], int(tc.Args[4]), int(tc.Args[5]))
		assertBoxPtrEqual(t, "BoxFromPixels["+strconv.Itoa(i)+"]", got, tc.Result)
	}
	for i, tc := range cases.BoxUnion {
		a := *tc.A.toBox()
		b := *tc.B.toBox()
		got := a.Union(b)
		assertBoxPtrEqual(t, "BoxUnion["+strconv.Itoa(i)+"]", &got, &tc.Result)
	}
}

func TestLayoutDifferential(t *testing.T) {
	cases := loadDocumentCases(t)
	lc := cases.Layout
	raw := make([]RawWord, len(lc.RawWords))
	for i, rw := range lc.RawWords {
		raw[i] = RawWord{
			Text:       rw.Text,
			Confidence: rw.Confidence,
			Left:       rw.Left,
			Top:        rw.Top,
			Width:      rw.Width,
			Height:     rw.Height,
			Group:      rw.Group,
		}
	}
	assertLines := func(label string, got []Line, want []jsonLine) {
		if len(got) != len(want) {
			t.Fatalf("%s: len=%d want %d", label, len(got), len(want))
		}
		for i, wl := range want {
			gl := got[i]
			pfx := label + "[" + strconv.Itoa(i) + "]"
			if gl.Index != wl.Index || gl.Text != wl.Text {
				t.Errorf("%s: got (%d,%q) want (%d,%q)", pfx, gl.Index, gl.Text, wl.Index, wl.Text)
			}
			assertFloatPtrEqual(t, pfx+".Confidence", gl.Confidence, wl.Confidence, 1e-9)
			assertBoxPtrEqual(t, pfx+".Box", gl.Box, wl.Box)
			if len(gl.Words) != len(wl.Words) {
				t.Errorf("%s.Words: len=%d want %d", pfx, len(gl.Words), len(wl.Words))
				continue
			}
			for j, ww := range wl.Words {
				gw := gl.Words[j]
				wpfx := pfx + ".Words[" + strconv.Itoa(j) + "]"
				if gw.Index != ww.Index || gw.Text != ww.Text {
					t.Errorf("%s: got (%d,%q) want (%d,%q)", wpfx, gw.Index, gw.Text, ww.Index, ww.Text)
				}
				assertFloatPtrEqual(t, wpfx+".Confidence", gw.Confidence, ww.Confidence, 1e-9)
				assertBoxPtrEqual(t, wpfx+".Box", gw.Box, ww.Box)
			}
		}
	}

	assertLines("LinesFromRawWords(withWords=true)", LinesFromRawWords(raw, lc.PageW, lc.PageH, true), lc.LinesWithWords)
	assertLines("LinesFromRawWords(withWords=false)", LinesFromRawWords(raw, lc.PageW, lc.PageH, false), lc.LinesWithoutWords)

	renInput := make([]Line, len(lc.RenumberInput))
	for i, jl := range lc.RenumberInput {
		renInput[i] = Line{Index: jl.Index, Text: jl.Text, Confidence: jl.Confidence, Box: jl.Box.toBox(), Words: []Word{}}
	}
	assertLines("RenumberLines", RenumberLines(renInput), lc.Renumbered)

	for i, mc := range lc.MeanConfidences {
		got := MeanConfidence(mc.Values)
		assertFloatPtrEqual(t, "MeanConfidence["+strconv.Itoa(i)+"]", got, mc.Result, 1e-9)
	}
}

func TestSeparatorsAndLabelChecksDifferential(t *testing.T) {
	cases := loadDocumentCases(t)
	for _, tc := range cases.Separators {
		gotOff := valueOffset(tc.Text)
		if gotOff != tc.ValueOffset {
			t.Errorf("valueOffset(%q) = %d, want %d", tc.Text, gotOff, tc.ValueOffset)
		}
		gotRem := string([]rune(tc.Text)[gotOff:])
		if gotRem != tc.Remainder {
			t.Errorf("remainder(%q) = %q, want %q", tc.Text, gotRem, tc.Remainder)
		}
		if gotClean := cleanLabel(tc.Text); gotClean != tc.CleanLabel {
			t.Errorf("cleanLabel(%q) = %q, want %q", tc.Text, gotClean, tc.CleanLabel)
		}
	}
	for _, tc := range cases.LabelChecks {
		if got := cleanLabel(tc.Text); got != tc.CleanLabel {
			t.Errorf("cleanLabel(%q) = %q, want %q", tc.Text, got, tc.CleanLabel)
		}
		if got := plausibleLabel(tc.Text); got != tc.PlausibleLabel {
			t.Errorf("plausibleLabel(%q) = %v, want %v", tc.Text, got, tc.PlausibleLabel)
		}
		if got := isCaption(tc.Text); got != tc.IsCaption {
			t.Errorf("isCaption(%q) = %v, want %v", tc.Text, got, tc.IsCaption)
		}
	}
}

func TestDocumentModelDifferentialScenarios(t *testing.T) {
	cases := loadDocumentCases(t)
	for _, sc := range cases.Scenarios {
		t.Run(sc.Name, func(t *testing.T) {
			pages := make([]Page, len(sc.Pages))
			for i, jp := range sc.Pages {
				pages[i] = jp.toPage()
			}
			dm := DocumentModelFromPages(pages)

			if got := dm.CharacterCount(); got != sc.CharacterCount {
				t.Errorf("CharacterCount = %d, want %d", got, sc.CharacterCount)
			}
			if got := dm.PageNumbers(); !reflect.DeepEqual(got, sc.PageNumbers) {
				t.Errorf("PageNumbers = %v, want %v", got, sc.PageNumbers)
			}

			// Rows & page metrics
			for _, p := range sc.PageNumbers {
				key := strconv.Itoa(p)
				wantRows := sc.Rows[key]
				gotRows := dm.Rows(p)
				if len(gotRows) != len(wantRows) {
					t.Errorf("Rows(%d): len=%d want %d", p, len(gotRows), len(wantRows))
				} else {
					for ri, wr := range wantRows {
						gr := gotRows[ri]
						rpfx := "Rows(" + key + ")[" + strconv.Itoa(ri) + "]"
						if gr.Index != wr.Index {
							t.Errorf("%s.Index = %d, want %d", rpfx, gr.Index, wr.Index)
						}
						if !approxEqual(gr.Top, wr.Top, 1e-9) || !approxEqual(gr.Bottom, wr.Bottom, 1e-9) || !approxEqual(gr.Center(), wr.Center, 1e-9) {
							t.Errorf("%s bounds = (%v,%v,%v), want (%v,%v,%v)", rpfx, gr.Top, gr.Bottom, gr.Center(), wr.Top, wr.Bottom, wr.Center)
						}
						if len(gr.Segments) != len(wr.Segments) {
							t.Errorf("%s.Segments len=%d want %d", rpfx, len(gr.Segments), len(wr.Segments))
						} else {
							for si, ws := range wr.Segments {
								gs := gr.Segments[si]
								if gs.Page != ws.Page || gs.Line != ws.Line || gs.Index != ws.Index ||
									gs.Start != ws.Start || gs.End != ws.End || gs.Text != ws.Text || gs.Row != ws.Row {
									t.Errorf("%s.Seg[%d] = %+v, want %+v", rpfx, si, gs, ws)
								}
								assertBoxPtrEqual(t, rpfx+".Seg["+strconv.Itoa(si)+"].Box", gs.Box, ws.Box)
							}
						}
					}
				}
				wm := sc.PageMetrics[key]
				if got := dm.Method(p); got != wm.Method {
					t.Errorf("Method(%d) = %q, want %q", p, got, wm.Method)
				}
				if got := dm.Slope(p); !approxEqual(got, wm.Slope, 1e-9) {
					t.Errorf("Slope(%d) = %.12g, want %.12g", p, got, wm.Slope)
				}
				if got := dm.Pitch(p); !approxEqual(got, wm.Pitch, 1e-9) {
					t.Errorf("Pitch(%d) = %.12g, want %.12g", p, got, wm.Pitch)
				}
				if got := dm.TextHeight(p); !approxEqual(got, wm.TextHeight, 1e-9) {
					t.Errorf("TextHeight(%d) = %.12g, want %.12g", p, got, wm.TextHeight)
				}
			}

			// Lines & segments
			if len(dm.Lines) != len(sc.Lines) {
				t.Fatalf("Lines len=%d want %d", len(dm.Lines), len(sc.Lines))
			}
			for li, wl := range sc.Lines {
				gl := dm.Lines[li]
				if gl.Page != wl.Page || gl.Index != wl.Index || gl.Text != wl.Text {
					t.Errorf("Lines[%d] = (%d,%d,%q) want (%d,%d,%q)", li, gl.Page, gl.Index, gl.Text, wl.Page, wl.Index, wl.Text)
				}
				assertBoxPtrEqual(t, "Lines["+strconv.Itoa(li)+"].Box", gl.Box, wl.Box)
				assertFloatPtrEqual(t, "Lines["+strconv.Itoa(li)+"].Confidence", gl.Confidence, wl.Confidence, 1e-9)
				if len(gl.Segments) != len(wl.Segments) {
					t.Errorf("Lines[%d].Segments len=%d want %d", li, len(gl.Segments), len(wl.Segments))
					continue
				}
				for si, ws := range wl.Segments {
					gs := gl.Segments[si]
					spfx := "Lines[" + strconv.Itoa(li) + "].Seg[" + strconv.Itoa(si) + "]"
					if gs.Index != ws.Index || gs.Start != ws.Start || gs.End != ws.End || gs.Text != ws.Text || gs.Row != ws.Row {
						t.Errorf("%s = %+v, want %+v", spfx, gs, ws)
					}
					assertBoxPtrEqual(t, spfx+".Box", gs.Box, ws.Box)
					gotIn := dm.LabelsIn(gs)
					if ws.LabelsIn == nil {
						if gotIn != nil {
							t.Errorf("%s.LabelsIn = %+v, want nil", spfx, gotIn)
						}
					} else if gotIn == nil {
						t.Errorf("%s.LabelsIn = nil, want %+v", spfx, ws.LabelsIn)
					} else {
						if gotIn.Text != ws.LabelsIn.Text || gotIn.Kind != ws.LabelsIn.Kind {
							t.Errorf("%s.LabelsIn = (%q,%q), want (%q,%q)", spfx, gotIn.Text, gotIn.Kind, ws.LabelsIn.Text, ws.LabelsIn.Kind)
						}
						assertRefPtrEqual(t, spfx+".LabelsIn.Inline", gotIn.Inline, ws.LabelsIn.Inline)
					}
				}
			}

			// Labels strict & bare
			assertLabelsEqual(t, "Labels(strict)", dm, dm.Labels(), sc.LabelsStrict)
			assertLabelsEqual(t, "Labels(bare)", dm, dm.Labels(LabelsOpts{IncludeBare: true}), sc.LabelsBare)

			// Dash labels
			if sc.Dash != nil {
				allowed := sc.Dash.Fields
				gotDash := dm.DashLabels(func(text string) bool {
					for _, f := range allowed {
						if Similarity(f, text) >= 0.5 {
							return true
						}
					}
					return false
				})
				assertLabelsEqual(t, "DashLabels", dm, gotDash, sc.Dash.Labels)
			}

			// Extra ref queries
			for ri, rc := range sc.Refs {
				ref := *rc.Ref.toRef()
				pfx := "Refs[" + strconv.Itoa(ri) + "]"
				txt, ok := dm.TextOf(ref)
				if rc.TextOf == nil {
					if ok {
						t.Errorf("%s.TextOf = %q, want nil", pfx, txt)
					}
				} else if !ok || txt != *rc.TextOf {
					t.Errorf("%s.TextOf = (%q,%v), want %q", pfx, txt, ok, *rc.TextOf)
				}
				assertBoxPtrEqual(t, pfx+".BoxOf", dm.BoxOf(ref), rc.BoxOf)
				assertFloatPtrEqual(t, pfx+".ConfidenceOf", dm.ConfidenceOf(ref), rc.ConfidenceOf, 1e-9)
				assertFloatPtrEqual(t, pfx+".MinConfidenceOf", dm.MinConfidenceOf(ref), rc.MinConfidenceOf, 1e-9)
				seg := dm.SegmentAt(ref)
				if rc.SegmentAtText == nil {
					if seg != nil {
						t.Errorf("%s.SegmentAt = %q, want nil", pfx, seg.Text)
					}
				} else if seg == nil || seg.Text != *rc.SegmentAtText {
					t.Errorf("%s.SegmentAt = %+v, want %q", pfx, seg, *rc.SegmentAtText)
				}
			}

			// Continuations
			for ci, cc := range sc.Continuations {
				stopSet := make(map[string]bool, len(cc.StopTexts))
				for _, s := range cc.StopTexts {
					stopSet[s] = true
				}
				gotCont := dm.ContinuationAfter(*cc.Ref.toRef(), func(s string) bool { return stopSet[s] }, cc.MaxLines)
				if len(gotCont) != len(cc.Result) {
					t.Errorf("Continuation[%d]: len=%d want %d (got=%+v)", ci, len(gotCont), len(cc.Result), gotCont)
					continue
				}
				for j, wr := range cc.Result {
					if gotCont[j] != *wr.toRef() {
						t.Errorf("Continuation[%d][%d] = %+v, want %+v", ci, j, gotCont[j], *wr.toRef())
					}
					txt, ok := dm.TextOf(gotCont[j])
					if cc.Texts[j] != nil && (!ok || txt != *cc.Texts[j]) {
						t.Errorf("Continuation[%d][%d].Text = %q, want %q", ci, j, txt, *cc.Texts[j])
					}
				}
			}

			// LevelOf
			if sc.LevelOf != nil {
				got := dm.LevelOf(sc.LevelOf.Page, *sc.LevelOf.Box.toBox())
				if !approxEqual(got, sc.LevelOf.Level, 1e-9) {
					t.Errorf("LevelOf = %.12g, want %.12g", got, sc.LevelOf.Level)
				}
			}
		})
	}
}

func TestResultsDifferential(t *testing.T) {
	cases := loadDocumentCases(t)
	for i, tc := range cases.Results.OverallStatus {
		results := make([]FieldResult, len(tc.Statuses))
		for j, s := range tc.Statuses {
			results[j] = FieldResult{Path: "f" + strconv.Itoa(j), Status: s}
		}
		complete := tc.CoverageComplete
		got := OverallStatus(results, OverallStatusOpts{CoverageComplete: &complete})
		if got != tc.Expected {
			t.Errorf("OverallStatus[%d](%v, complete=%v) = %q, want %q", i, tc.Statuses, complete, got, tc.Expected)
		}
		if tc.CoverageComplete {
			if gotDefault := OverallStatus(results); gotDefault != tc.Expected {
				t.Errorf("OverallStatus[%d] default opts = %q, want %q", i, gotDefault, tc.Expected)
			}
		}
	}
	for _, tc := range cases.Results.ReviewRequired {
		fr := FieldResult{Path: "x", Status: tc.Status}
		if got := fr.ReviewRequired(); got != tc.ReviewRequired {
			t.Errorf("FieldResult(%q).ReviewRequired() = %v, want %v", tc.Status, got, tc.ReviewRequired)
		}
	}
}

func TestOCRAdapterDocument(t *testing.T) {
	c95, c90, c88 := 0.95, 0.90, 0.88
	word := func(i int, text string, conf *float64, x, w float64) ocr.WordOut {
		return ocr.WordOut{Index: i, Text: text, Confidence: conf, BoundingBox: &ocr.BoxOut{X: x, Y: 0.06, Width: w, Height: 0.016}}
	}
	scanned := &ocr.Document{
		FileType: "pdf",
		Pages: []ocr.PageOut{
			{
				Page: 1, Method: "ocr", Status: "completed", Text: "Nama : Budi", RotationApplied: 90,
				Lines: []ocr.LineOut{{Index: 0, Text: "Nama : Budi", Words: []ocr.WordOut{
					word(0, "Nama", &c95, 0.08, 0.044), word(1, ":", &c90, 0.13, 0.011), word(2, "Budi", &c88, 0.34, 0.044),
				}}},
			},
			// A page given as text only (detail=page): lines come from the text.
			{Page: 2, Method: "native", Status: "completed", Text: "Alamat : Jl. Merdeka 10\n\nKota : Bandung"},
		},
	}

	pages := PagesFromOCRDocument(scanned)
	if len(pages) != 2 {
		t.Fatalf("len(pages) = %d, want 2", len(pages))
	}
	if pages[0].RotationApplied != 90 || pages[0].Status != "completed" || pages[0].Method != "ocr" {
		t.Errorf("page 1 meta mismatch: %+v", pages[0])
	}
	if pages[1].Method != "native" || len(pages[1].Lines) != 2 {
		t.Errorf("page 2 native mismatch: %+v", pages[1])
	}

	dm := DocumentModelFromOCRDocument(scanned)
	if dm.Method(1) != "ocr" || dm.Method(2) != "native" {
		t.Errorf("methods = (%q,%q)", dm.Method(1), dm.Method(2))
	}
	lbls := dm.Labels()
	if len(lbls) != 3 {
		t.Fatalf("expected 3 colon labels across OCR+native pages, got %d: %+v", len(lbls), lbls)
	}
	// Page 1: "Nama :" in col 1, value "Budi" in col 2 (right)
	vr := dm.ValuesRight(lbls[0])
	if len(vr) != 1 {
		t.Fatalf("expected 1 value right for Nama, got %d", len(vr))
	}
	if txt, ok := dm.TextOf(vr[0]); !ok || txt != "Budi" {
		t.Errorf("Nama value = (%q,%v), want Budi", txt, ok)
	}
	// Page 2 (native unboxed): inline colon labels still resolve
	if txt, ok := dm.TextOf(*lbls[1].Inline); !ok || txt != "Jl. Merdeka 10" {
		t.Errorf("Alamat inline = (%q,%v), want Jl. Merdeka 10", txt, ok)
	}
	if txt, ok := dm.TextOf(*lbls[2].Inline); !ok || txt != "Bandung" {
		t.Errorf("Kota inline = (%q,%v), want Bandung", txt, ok)
	}

	// Also verify ocr.Document -> DocumentModel adapter (including unboxed native LineOut with empty Words)
	ocrDoc := &ocr.Document{
		FileType: "pdf",
		Pages: []ocr.PageOut{
			{
				Page:            1,
				Method:          "ocr",
				Status:          "completed",
				Text:            "NIK : 3201234567890001",
				Confidence:      &c95,
				RotationApplied: 180,
				Lines: []ocr.LineOut{
					{
						Index:       0,
						Text:        "NIK : 3201234567890001",
						Confidence:  &c95,
						BoundingBox: &ocr.BoxOut{X: 0.08, Y: 0.06, Width: 0.5, Height: 0.016},
						Words: []ocr.WordOut{
							{Index: 0, Text: "NIK", Confidence: &c95, BoundingBox: &ocr.BoxOut{X: 0.08, Y: 0.06, Width: 0.033, Height: 0.016}},
							{Index: 1, Text: ":", Confidence: &c95, BoundingBox: &ocr.BoxOut{X: 0.12, Y: 0.06, Width: 0.011, Height: 0.016}},
							{Index: 2, Text: "3201234567890001", Confidence: &c95, BoundingBox: &ocr.BoxOut{X: 0.34, Y: 0.06, Width: 0.176, Height: 0.016}},
						},
					},
				},
			},
			{
				Page:   2,
				Method: "native",
				Status: "completed",
				Text:   "Email : a@b.co",
				Lines: []ocr.LineOut{
					{Index: 0, Text: "Email : a@b.co", Words: []ocr.WordOut{}},
				},
			},
		},
	}
	dm2 := DocumentModelFromOCRDocument(ocrDoc)
	lbls2 := dm2.Labels()
	if len(lbls2) != 2 {
		t.Fatalf("expected 2 labels from ocr.Document adapter, got %d", len(lbls2))
	}
	vr2 := dm2.ValuesRight(lbls2[0])
	if len(vr2) != 1 {
		t.Fatalf("expected 1 right value for NIK, got %d", len(vr2))
	}
	if txt, ok := dm2.TextOf(vr2[0]); !ok || txt != "3201234567890001" {
		t.Errorf("NIK = (%q,%v)", txt, ok)
	}
	if lbls2[1].Inline == nil {
		t.Fatalf("native PageOut Email inline should not be nil")
	}
	if txt, ok := dm2.TextOf(*lbls2[1].Inline); !ok || txt != "a@b.co" {
		t.Errorf("Email = (%q,%v)", txt, ok)
	}
}
