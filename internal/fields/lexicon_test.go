package fields

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

type lexiconCasesFile struct {
	PhraseTokens []struct {
		Phrase string `json:"phrase"`
		Tokens []struct {
			Text     string   `json:"text"`
			Concepts []string `json:"concepts"`
			Weight   float64  `json:"weight"`
			Words    []string `json:"words"`
		} `json:"tokens"`
	} `json:"phrase_tokens"`
	Pairs []struct {
		A             string  `json:"a"`
		B             string  `json:"b"`
		Similarity    float64 `json:"similarity"`
		Coverage      float64 `json:"coverage"`
		LabelCoverage float64 `json:"label_coverage"`
		CoveredBy     bool    `json:"covered_by"`
		Remainder     string  `json:"remainder"`
	} `json:"pairs"`
	Alternatives []struct {
		Input        string   `json:"input"`
		Alternatives []string `json:"alternatives"`
	} `json:"alternatives"`
	Telephone []struct {
		FieldName   string `json:"field_name"`
		IsTelephone bool   `json:"is_telephone"`
	} `json:"telephone"`
}

func loadLexiconCases(t *testing.T) lexiconCasesFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "lexicon_cases.json"))
	if err != nil {
		t.Fatalf("read lexicon_cases.json: %v", err)
	}
	var out lexiconCasesFile
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal lexicon_cases.json: %v", err)
	}
	return out
}

func approxEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestLexiconDifferentialPhraseTokens(t *testing.T) {
	cases := loadLexiconCases(t)
	for _, tc := range cases.PhraseTokens {
		got := PhraseTokens(tc.Phrase)
		if len(got) != len(tc.Tokens) {
			t.Errorf("PhraseTokens(%q): len=%d want %d (got=%+v)", tc.Phrase, len(got), len(tc.Tokens), got)
			continue
		}
		for i, want := range tc.Tokens {
			g := got[i]
			if g.Text != want.Text {
				t.Errorf("PhraseTokens(%q)[%d].Text = %q, want %q", tc.Phrase, i, g.Text, want.Text)
			}
			if !reflect.DeepEqual(g.Concepts, want.Concepts) {
				t.Errorf("PhraseTokens(%q)[%d].Concepts = %v, want %v", tc.Phrase, i, g.Concepts, want.Concepts)
			}
			if !approxEqual(g.Weight, want.Weight, 1e-12) {
				t.Errorf("PhraseTokens(%q)[%d].Weight = %v, want %v", tc.Phrase, i, g.Weight, want.Weight)
			}
			wordsMap := g.Words()
			gotWords := make([]string, 0, len(wordsMap))
			for w := range wordsMap {
				gotWords = append(gotWords, w)
			}
			sort.Strings(gotWords)
			if !reflect.DeepEqual(gotWords, want.Words) {
				t.Errorf("PhraseTokens(%q)[%d].Words() = %v, want %v", tc.Phrase, i, gotWords, want.Words)
			}
		}
	}
}

func TestLexiconDifferentialPairs(t *testing.T) {
	cases := loadLexiconCases(t)
	for _, tc := range cases.Pairs {
		if got := Similarity(tc.A, tc.B); !approxEqual(got, tc.Similarity, 1e-12) {
			t.Errorf("Similarity(%q, %q) = %.15g, want %.15g", tc.A, tc.B, got, tc.Similarity)
		}
		if got := Coverage(tc.A, tc.B); !approxEqual(got, tc.Coverage, 1e-12) {
			t.Errorf("Coverage(%q, %q) = %.15g, want %.15g", tc.A, tc.B, got, tc.Coverage)
		}
		if got := LabelCoverage(tc.A, tc.B); !approxEqual(got, tc.LabelCoverage, 1e-12) {
			t.Errorf("LabelCoverage(%q, %q) = %.15g, want %.15g", tc.A, tc.B, got, tc.LabelCoverage)
		}
		if got := CoveredBy(tc.A, tc.B); got != tc.CoveredBy {
			t.Errorf("CoveredBy(%q, %q) = %v, want %v", tc.A, tc.B, got, tc.CoveredBy)
		}
		if got := Remainder(tc.A, tc.B); got != tc.Remainder {
			t.Errorf("Remainder(%q, %q) = %q, want %q", tc.A, tc.B, got, tc.Remainder)
		}
	}
}

func TestLexiconDifferentialAlternatives(t *testing.T) {
	cases := loadLexiconCases(t)
	for _, tc := range cases.Alternatives {
		got := Alternatives(tc.Input)
		if !reflect.DeepEqual(got, tc.Alternatives) {
			t.Errorf("Alternatives(%q) = %#v, want %#v", tc.Input, got, tc.Alternatives)
		}
	}
}

func TestLexiconDifferentialTelephone(t *testing.T) {
	cases := loadLexiconCases(t)
	for _, tc := range cases.Telephone {
		if got := IsTelephoneField(tc.FieldName); got != tc.IsTelephone {
			t.Errorf("IsTelephoneField(%q) = %v, want %v", tc.FieldName, got, tc.IsTelephone)
		}
	}
}

// Ported unit tests from tests/test_ocr_fields_lexicon.py.
func TestLexiconUnitTests(t *testing.T) {
	simCases := []struct {
		field, label string
		want         float64
	}{
		{"tempat_lahir", "Tempat Lahir", 1.0},
		{"tempat_lahir", "Place of Birth", 1.0},
		{"tempat_lahir", "Tempat Kelahiran", 1.0},
		{"tempat_lahir", "Tempat/Tgl Lahir", 0.8},
		{"tanggal_lahir", "Tempat/Tgl Lahir", 0.8},
		{"tanggal_lahir", "TTL", 0.8},
		{"tanggal_lahir", "Date of Birth", 1.0},
		{"tanggal_lahir", "DOB", 1.0},
		{"tanggal_lahir", "Birth Date", 1.0},
		{"tanggal_lahir", "Tanggal Faktur", 0.5},
		{"tanggal_lahir", "Nama", 0.0},
		{"umur", "Usia", 1.0},
		{"umur", "Age", 1.0},
		{"name", "Nama", 1.0},
		{"name", "Full Name", 2.0 / 2.3},
		{"name", "Nama Lengkap", 2.0 / 2.3},
		{"name", "Nama Perusahaan", 2.0 / 3.0},
		{"grand_total", "Grand Total", 1.0},
		{"grand_total", "Total", 2.0 / 3.0},
		{"grand_total", "Subtotal", 0.0},
		{"dateOfBirth", "Tanggal Lahir", 1.0},
		{"alamat", "Address", 1.0},
		{"nomor_telepon", "No. HP", 1.0},
		{"nomor_telepon", "Phone Number", 1.0},
	}
	for _, tc := range simCases {
		if got := Similarity(tc.field, tc.label); !approxEqual(got, tc.want, 1e-6) {
			t.Errorf("Similarity(%q, %q) = %v, want %v", tc.field, tc.label, got, tc.want)
		}
	}

	// Fuzzy matching boundaries & short words
	if got := Similarity("tempat_lahir", "Tempat Lahlr"); got != 1.0 {
		t.Errorf("misread letter: got %v, want 1.0", got)
	}
	if got := Similarity("tanggal", "Tangga1"); got != 1.0 {
		t.Errorf("misread digit: got %v, want 1.0", got)
	}
	if got := Similarity("nama", "jama"); got != 0.0 {
		t.Errorf("short word fuzzy: got %v, want 0.0", got)
	}
	if got := Similarity("no", "na"); got != 0.0 {
		t.Errorf("2-char fuzzy: got %v, want 0.0", got)
	}
	if got := Similarity("alamat", "Alamat 2"); !(got < 1.0) {
		t.Errorf("non-rate number: got %v, want < 1.0", got)
	}
}
