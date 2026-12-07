package ocr

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type glyphFixtureFile struct {
	Images       map[string]string      `json:"images"`
	Calibrations map[string][][2]string `json:"calibrations"`
	AddCases     []glyphAddCase         `json:"add_cases"`
	InspectCases []glyphInspectCase     `json:"inspect_cases"`
	ResolveCases []glyphResolveCase     `json:"resolve_cases"`
}

type glyphEvidenceJSON struct {
	Index  int      `json:"index"`
	Char   string   `json:"char"`
	Allows []string `json:"allows"`
	Why    string   `json:"why"`
}

type glyphDoubtJSON struct {
	Index  int      `json:"index"`
	Char   string   `json:"char"`
	Allows []string `json:"allows"`
}

type glyphResolutionJSON struct {
	Text     string           `json:"text"`
	Replaced [][3]any         `json:"replaced"`
	Doubts   []glyphDoubtJSON `json:"doubts"`
}

type glyphAddCase struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	Text  string `json:"text"`
	Kept  int    `json:"kept"`
}

type glyphInspectCase struct {
	Name        string              `json:"name"`
	Image       string              `json:"image"`
	Text        string              `json:"text"`
	Calibration *string             `json:"calibration"`
	Evidence    []glyphEvidenceJSON `json:"evidence"`
	Resolution  glyphResolutionJSON `json:"resolution"`
}

type glyphResolveCase struct {
	Name       string              `json:"name"`
	Text       string              `json:"text"`
	Evidence   []glyphEvidenceJSON `json:"evidence"`
	Resolution glyphResolutionJSON `json:"resolution"`
}

func loadGlyphFixtures(t *testing.T) (*glyphFixtureFile, map[string]*image.Gray, map[string]*Calibration) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "glyphs_cases.json"))
	if err != nil {
		t.Fatalf("read testdata/glyphs_cases.json: %v", err)
	}
	var fx glyphFixtureFile
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal glyphs_cases.json: %v", err)
	}

	imgs := make(map[string]*image.Gray, len(fx.Images))
	for k, b64 := range fx.Images {
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatalf("decode base64 image %q: %v", k, err)
		}
		decoded, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("decode png image %q: %v", k, err)
		}
		imgs[k] = ToGray(decoded)
	}

	cals := make(map[string]*Calibration, len(fx.Calibrations))
	for name, entries := range fx.Calibrations {
		cal := NewCalibration()
		for _, pair := range entries {
			img, ok := imgs[pair[0]]
			if !ok {
				t.Fatalf("calibration %q references missing image %q", name, pair[0])
			}
			cal.Add(img, pair[1])
		}
		cals[name] = cal
	}
	return &fx, imgs, cals
}

func evidenceFromJSON(items []glyphEvidenceJSON) []Evidence {
	if items == nil {
		return nil
	}
	out := make([]Evidence, len(items))
	for i, it := range items {
		out[i] = Evidence{
			Index:  it.Index,
			Char:   it.Char,
			Allows: it.Allows,
			Why:    it.Why,
		}
	}
	return out
}

func resolutionFromJSON(t *testing.T, r glyphResolutionJSON) Resolution {
	t.Helper()
	var replaced []Replacement
	for _, rep := range r.Replaced {
		idxFloat, ok := rep[0].(float64)
		if !ok {
			t.Fatalf("invalid replacement index %T", rep[0])
		}
		replaced = append(replaced, Replacement{
			Index: int(idxFloat),
			Read:  rep[1].(string),
			To:    rep[2].(string),
		})
	}
	var doubts []Doubt
	for _, d := range r.Doubts {
		doubts = append(doubts, Doubt{
			Index:  d.Index,
			Char:   d.Char,
			Allows: d.Allows,
		})
	}
	return Resolution{
		Text:     r.Text,
		Replaced: replaced,
		Doubts:   doubts,
	}
}

// --- Differential parity tests against Python glyphs.py ----------------------------------------

func TestGlyphDifferentialAdd(t *testing.T) {
	fx, imgs, _ := loadGlyphFixtures(t)
	if len(fx.AddCases) == 0 {
		t.Fatal("expected non-empty add_cases")
	}
	for _, tc := range fx.AddCases {
		t.Run(tc.Name, func(t *testing.T) {
			cal := NewCalibration()
			got := cal.Add(imgs[tc.Image], tc.Text)
			if got != tc.Kept {
				t.Fatalf("Calibration.Add(%q, %q) = %d, want %d", tc.Image, tc.Text, got, tc.Kept)
			}
		})
	}
}

func TestGlyphDifferentialInspectAndResolve(t *testing.T) {
	fx, imgs, cals := loadGlyphFixtures(t)
	if len(fx.InspectCases) == 0 {
		t.Fatal("expected non-empty inspect_cases")
	}
	for _, tc := range fx.InspectCases {
		t.Run(tc.Name, func(t *testing.T) {
			var opts *InspectOpts
			if tc.Calibration != nil {
				opts = &InspectOpts{Calibration: cals[*tc.Calibration]}
			}
			gotEv := Inspect(imgs[tc.Image], tc.Text, opts)
			wantEv := evidenceFromJSON(tc.Evidence)
			if !reflect.DeepEqual(gotEv, wantEv) {
				t.Fatalf("Inspect(%q, %q, cal=%v):\n got  %#v\n want %#v",
					tc.Image, tc.Text, tc.Calibration, gotEv, wantEv)
			}

			gotRes := Resolve(tc.Text, gotEv)
			wantRes := resolutionFromJSON(t, tc.Resolution)
			if !reflect.DeepEqual(gotRes, wantRes) {
				t.Fatalf("Resolve(%q, ev):\n got  %#v\n want %#v", tc.Text, gotRes, wantRes)
			}
		})
	}
}

func TestGlyphDifferentialResolve(t *testing.T) {
	fx, _, _ := loadGlyphFixtures(t)
	if len(fx.ResolveCases) == 0 {
		t.Fatal("expected non-empty resolve_cases")
	}
	for _, tc := range fx.ResolveCases {
		t.Run(tc.Name, func(t *testing.T) {
			ev := evidenceFromJSON(tc.Evidence)
			got := Resolve(tc.Text, ev)
			want := resolutionFromJSON(t, tc.Resolution)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Resolve(%q):\n got  %#v\n want %#v", tc.Text, got, want)
			}
		})
	}
}

// --- Ported tests from tests/test_ocr_glyphs.py ------------------------------------------------

func evidenceAt(t *testing.T, found []Evidence, index int) Evidence {
	t.Helper()
	for _, item := range found {
		if item.Index == index {
			return item
		}
	}
	t.Fatalf("no evidence found at index %d in %#v", index, found)
	return Evidence{}
}

func TestGlyphPortedFromTestOcrGlyphs(t *testing.T) {
	_, imgs, cals := loadGlyphFixtures(t)
	page48 := &InspectOpts{Calibration: cals["page_48"]}

	t.Run("zero_between_digits_is_zero_not_letter", func(t *testing.T) {
		ev := Inspect(imgs["pil_4205839_48"], "4205839", page48)
		if !reflect.DeepEqual(evidenceAt(t, ev, 2).Allows, []string{"0"}) {
			t.Fatalf("got %v, want [0]", evidenceAt(t, ev, 2).Allows)
		}
	})

	t.Run("letter_o_between_digits_is_letter_not_zero", func(t *testing.T) {
		ev := Inspect(imgs["pil_42O5839_48"], "42O5839", page48)
		if !reflect.DeepEqual(evidenceAt(t, ev, 2).Allows, []string{"O"}) {
			t.Fatalf("got %v, want [O]", evidenceAt(t, ev, 2).Allows)
		}
	})

	t.Run("same_shapes_told_apart_inside_mixed_code", func(t *testing.T) {
		ev := Inspect(imgs["pil_RC-BSO0-2958_48"], "RC-BSO0-2958", page48)
		if !reflect.DeepEqual(evidenceAt(t, ev, 5).Allows, []string{"O"}) {
			t.Fatalf("index 5 got %v, want [O]", evidenceAt(t, ev, 5).Allows)
		}
		if !reflect.DeepEqual(evidenceAt(t, ev, 6).Allows, []string{"0"}) {
			t.Fatalf("index 6 got %v, want [0]", evidenceAt(t, ev, 6).Allows)
		}
	})

	t.Run("look_alike_with_no_digit_beside_it", func(t *testing.T) {
		ev := Inspect(imgs["pil_BOOK_48"], "BOOK", page48)
		if !reflect.DeepEqual(evidenceAt(t, ev, 1).Allows, []string{"O"}) {
			t.Fatalf("got %v, want [O]", evidenceAt(t, ev, 1).Allows)
		}
	})

	t.Run("page_is_yardstick_across_sizes", func(t *testing.T) {
		for _, sz := range []string{"30", "48", "96"} {
			opts := &InspectOpts{Calibration: cals["page_"+sz]}
			ev0 := Inspect(imgs["pil_4205839_"+sz], "4205839", opts)
			evO := Inspect(imgs["pil_42O5839_"+sz], "42O5839", opts)
			if !reflect.DeepEqual(evidenceAt(t, ev0, 2).Allows, []string{"0"}) {
				t.Fatalf("size %s zero: got %v", sz, evidenceAt(t, ev0, 2).Allows)
			}
			if !reflect.DeepEqual(evidenceAt(t, evO, 2).Allows, []string{"O"}) {
				t.Fatalf("size %s O: got %v", sz, evidenceAt(t, evO, 2).Allows)
			}
		}
	})

	t.Run("without_page_round_mark_not_decided", func(t *testing.T) {
		if got := evidenceAt(t, Inspect(imgs["pil_4205839_48"], "4205839", nil), 2).Allows; got != nil {
			t.Fatalf("got %v, want nil", got)
		}
		if got := evidenceAt(t, Inspect(imgs["pil_42O5839_48"], "42O5839", nil), 2).Allows; got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})

	t.Run("examples_at_another_size_not_compared", func(t *testing.T) {
		ev := Inspect(imgs["pil_4205839_48"], "4205839", &InspectOpts{Calibration: cals["page_96"]})
		if got := evidenceAt(t, ev, 2).Allows; got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})

	t.Run("too_few_examples_decides_nothing", func(t *testing.T) {
		ev := Inspect(imgs["pil_4205839_48"], "4205839", &InspectOpts{Calibration: cals["thin_48"]})
		if got := evidenceAt(t, ev, 2).Allows; got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})

	t.Run("drawn_alike_nothing_shown", func(t *testing.T) {
		opts := &InspectOpts{Calibration: cals["alike_48"]}
		if got := evidenceAt(t, Inspect(imgs["pil_4205839_48"], "4205839", opts), 2).Allows; got != nil {
			t.Fatalf("got %v, want nil", got)
		}
		if got := evidenceAt(t, Inspect(imgs["pil_42O5839_48"], "42O5839", opts), 2).Allows; got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})

	t.Run("dotted_zero_needs_no_page", func(t *testing.T) {
		ev := Inspect(imgs["pil_4205839_dot_48"], "4205839", nil)
		item := evidenceAt(t, ev, 2)
		if !reflect.DeepEqual(item.Allows, []string{"0"}) || item.Why != "marked_zero" {
			t.Fatalf("got %+v, want Allows=[0] Why=marked_zero", item)
		}
	})

	t.Run("speck_inside_o_not_zero", func(t *testing.T) {
		ev := Inspect(imgs["pil_42O5839_speck_48"], "42O5839", page48)
		if !reflect.DeepEqual(evidenceAt(t, ev, 2).Allows, []string{"O"}) {
			t.Fatalf("got %v, want [O]", evidenceAt(t, ev, 2).Allows)
		}
	})

	t.Run("dust_between_characters_ignored", func(t *testing.T) {
		ev := Inspect(imgs["pil_4205839_dust_48"], "4205839", page48)
		if !reflect.DeepEqual(evidenceAt(t, ev, 2).Allows, []string{"0"}) {
			t.Fatalf("got %v, want [0]", evidenceAt(t, ev, 2).Allows)
		}
	})

	t.Run("strokes_one_I_l", func(t *testing.T) {
		if got := evidenceAt(t, Inspect(imgs["pil_A1B2C3_48"], "A1B2C3", page48), 1).Allows; !reflect.DeepEqual(got, []string{"1"}) {
			t.Fatalf("one got %v, want [1]", got)
		}
		if got := evidenceAt(t, Inspect(imgs["pil_AIB2C3_48"], "AIB2C3", page48), 1).Allows; !reflect.DeepEqual(got, []string{"I", "l"}) {
			t.Fatalf("I got %v, want [I l]", got)
		}
		if got := evidenceAt(t, Inspect(imgs["pil_AlB2C3_48"], "AlB2C3", page48), 1).Allows; !reflect.DeepEqual(got, []string{"I", "l"}) {
			t.Fatalf("l got %v, want [I l]", got)
		}
	})

	t.Run("slanted_capital_I_never_taken_for_one", func(t *testing.T) {
		ev := Inspect(imgs["pil_shear_AIB2C3_48"], "AIB2C3", &InspectOpts{Calibration: cals["italic_48"]})
		if ev == nil {
			t.Fatal("expected non-nil evidence for italic AIB2C3")
		}
		got := evidenceAt(t, ev, 1).Allows
		if got != nil && !reflect.DeepEqual(got, []string{"I", "l"}) {
			t.Fatalf("slanted I got %v, want nil or [I l]", got)
		}
	})

	t.Run("partial_stroke_calibration_only_l_or_only_I", func(t *testing.T) {
		onlyL := &InspectOpts{Calibration: cals["only_l_48"]}
		onlyI := &InspectOpts{Calibration: cals["only_i_48"]}
		if got := evidenceAt(t, Inspect(imgs["pil_A1B2C3_48"], "A1B2C3", onlyL), 1).Allows; got != nil {
			t.Fatalf("only_l 1: got %v, want nil", got)
		}
		if got := evidenceAt(t, Inspect(imgs["pil_AIB2C3_48"], "AIB2C3", onlyL), 1).Allows; got != nil {
			t.Fatalf("only_l I: got %v, want nil", got)
		}
		if got := evidenceAt(t, Inspect(imgs["pil_A1B2C3_48"], "A1B2C3", onlyI), 1).Allows; got != nil {
			t.Fatalf("only_i 1: got %v, want nil", got)
		}
		if got := evidenceAt(t, Inspect(imgs["pil_AlB2C3_48"], "AlB2C3", onlyI), 1).Allows; got != nil {
			t.Fatalf("only_i l: got %v, want nil", got)
		}
	})

	t.Run("refusals_and_polarity", func(t *testing.T) {
		if ev := Inspect(imgs["pil_ABC-249_48"], "ABC-249", page48); ev != nil {
			t.Fatalf("no confusable: got %v, want nil", ev)
		}
		if ev := Inspect(imgs["pil_4205839_48"], "42058", page48); ev != nil {
			t.Fatalf("mark mismatch: got %v, want nil", ev)
		}
		if ev := Inspect(imgs["pil_4205839_frag_48"], "4205839", page48); ev != nil {
			t.Fatalf("fragment: got %v, want nil", ev)
		}
		if ev := Inspect(imgs["pil_4i05839_48"], "4i05839", page48); ev != nil {
			t.Fatalf("two-piece i: got %v, want nil", ev)
		}
		if ev := Inspect(imgs["blank_80x400"], "4205839", page48); ev != nil {
			t.Fatalf("blank: got %v, want nil", ev)
		}
		evInv := Inspect(imgs["pil_4205839_inv_48"], "4205839", page48)
		if !reflect.DeepEqual(evidenceAt(t, evInv, 2).Allows, []string{"0"}) {
			t.Fatalf("light on dark: got %v, want [0]", evidenceAt(t, evInv, 2).Allows)
		}
	})

	t.Run("resolve_correct_reading_never_changes", func(t *testing.T) {
		for _, text := range []string{"4205839", "42O5839", "A1B2C3", "AIB2C3", "AlB2C3", "RC-BSO0-2958"} {
			res := Resolve(text, Inspect(imgs["pil_"+text+"_48"], text, page48))
			if res.Text != text || len(res.Replaced) != 0 {
				t.Fatalf("text %q changed: %+v", text, res)
			}
		}
	})
}

// --- Glyph-unit portions ported from tests/test_ocr_fields_glyphs.py ---------------------------

func TestGlyphResolveFromFieldsGlyphTests(t *testing.T) {
	says := func(idx int, ch string, allows ...string) Evidence {
		return Evidence{Index: idx, Char: ch, Allows: allows, Why: "test"}
	}

	cases := []struct {
		name         string
		text         string
		ev           []Evidence
		wantText     string
		wantReplaced []Replacement
		wantDoubts   []Doubt
	}{
		{
			name:         "contradicted_second_O_corrected_to_zero",
			text:         "RC-BSOO-109",
			ev:           []Evidence{says(5, "O", "O"), says(6, "O", "0")},
			wantText:     "RC-BSO0-109",
			wantReplaced: []Replacement{{Index: 6, Read: "O", To: "0"}},
		},
		{
			name:     "picture_agrees_leaves_text_unchanged",
			text:     "RC-BSO0-109",
			ev:       []Evidence{says(6, "0", "0"), says(5, "O", "O")},
			wantText: "RC-BSO0-109",
		},
		{
			name:       "one_where_picture_is_letter_stroke_is_doubt",
			text:       "KTR1-2026",
			ev:         []Evidence{says(3, "1", "I", "l")},
			wantText:   "KTR1-2026",
			wantDoubts: []Doubt{{Index: 3, Char: "1", Allows: []string{"I", "l"}}},
		},
		{
			name:     "roman_month_X1_confirmed_one",
			text:     "KTR/211/X1/2026",
			ev:       []Evidence{says(9, "1", "1")},
			wantText: "KTR/211/X1/2026",
		},
		{
			name:     "roman_numeral_XI_allowed_as_letter_stroke",
			text:     "KTR/211/XI/2026",
			ev:       []Evidence{says(9, "I", "I", "l")},
			wantText: "KTR/211/XI/2026",
		},
		{
			name:     "shape_could_be_one_or_l_no_doubt_when_char_in_allows",
			text:     "KTR/211/X1/2026",
			ev:       []Evidence{says(9, "1", "1", "l")},
			wantText: "KTR/211/X1/2026",
		},
		{
			name:         "only_second_O_seen_still_replaces_it",
			text:         "RC-BSOO-109",
			ev:           []Evidence{says(6, "O", "0")},
			wantText:     "RC-BSO0-109",
			wantReplaced: []Replacement{{Index: 6, Read: "O", To: "0"}},
		},
		{
			name:     "evidence_for_non_ambiguous_char_leaves_text_unchanged",
			text:     "KTR/211/X1/2026",
			ev:       []Evidence{says(0, "K", "K")},
			wantText: "KTR/211/X1/2026",
		},
		{
			name:     "empty_evidence_no_changes",
			text:     "KTR/211/X1/2026",
			ev:       []Evidence{},
			wantText: "KTR/211/X1/2026",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Resolve(tc.text, tc.ev)
			if got.Text != tc.wantText {
				t.Fatalf("Text = %q, want %q", got.Text, tc.wantText)
			}
			if !reflect.DeepEqual(got.Replaced, tc.wantReplaced) {
				t.Fatalf("Replaced = %#v, want %#v", got.Replaced, tc.wantReplaced)
			}
			if !reflect.DeepEqual(got.Doubts, tc.wantDoubts) {
				t.Fatalf("Doubts = %#v, want %#v", got.Doubts, tc.wantDoubts)
			}
		})
	}
}

// --- Pure Go edge cases (nil safety, sub-image Rect offsets, ToGray, helpers) ------------------

func TestGlyphEdgeCases(t *testing.T) {
	t.Run("nil_and_empty_inputs", func(t *testing.T) {
		var nilCal *Calibration
		if got := nilCal.Add(nil, "2026"); got != 0 {
			t.Fatalf("nil calibration Add = %d, want 0", got)
		}
		if got := Inspect(nil, "4205839", nil); got != nil {
			t.Fatalf("nil image Inspect = %v, want nil", got)
		}
		empty := image.NewGray(image.Rect(0, 0, 0, 0))
		if got := Inspect(empty, "4205839", nil); got != nil {
			t.Fatalf("empty image Inspect = %v, want nil", got)
		}
		if got := ToGray(nil); got != nil {
			t.Fatalf("ToGray(nil) = %v, want nil", got)
		}
	})

	t.Run("nonzero_rect_min_and_ToGray_RGBA", func(t *testing.T) {
		// Create an RGBA image with a non-zero Min origin holding a slashed zero.
		full := image.NewRGBA(image.Rect(0, 0, 120, 80))
		for y := 0; y < 80; y++ {
			for x := 0; x < 120; x++ {
				full.SetRGBA(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
		// Draw a slashed ring inside (20..100, 10..70)
		for y := 20; y < 56; y++ {
			for x := 35; x < 63; x++ {
				border := y < 24 || y >= 52 || x < 39 || x >= 59
				slash := y >= 36 && y < 40
				if border || slash {
					full.SetRGBA(x, y, color.RGBA{R: 0, G: 0, B: 0, A: 255})
				}
			}
		}
		sub := full.SubImage(image.Rect(20, 10, 100, 70))
		gray := ToGray(sub)
		ev := Inspect(gray, "O", nil)
		if len(ev) != 1 || !reflect.DeepEqual(ev[0].Allows, []string{"0"}) || ev[0].Why != "marked_zero" {
			t.Fatalf("sub-image slashed zero: got %#v", ev)
		}
		// Also test passing a *image.Gray with non-zero Rect.Min directly to Inspect.
		grayFull := ToGray(full)
		graySub := grayFull.SubImage(image.Rect(20, 10, 100, 70)).(*image.Gray)
		ev2 := Inspect(graySub, "O", nil)
		if !reflect.DeepEqual(ev, ev2) {
			t.Fatalf("non-zero Gray Rect.Min mismatch: %#v vs %#v", ev2, ev)
		}
	})

	t.Run("confusable_and_one_mark_helpers", func(t *testing.T) {
		for _, r := range []rune{'0', 'O', 'o', 'I', 'l', '1', '|'} {
			if !IsConfusable(r) {
				t.Fatalf("IsConfusable(%q) = false, want true", r)
			}
		}
		if IsConfusable('A') || IsOneMark('i') || IsOneMark('j') || IsOneMark(':') || IsOneMark('é') {
			t.Fatal("unexpected helper classification")
		}
	})
}
