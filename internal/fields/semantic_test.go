package fields

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/esas/supports-go/internal/config"
)

// fakeTokenizer splits on whitespace and assigns ids 1..N, mirroring tests/test_ocr_fields_semantic.py.
type fakeTokenizer struct {
	seen []string
}

func (f *fakeTokenizer) EncodeBatch(texts []string) ([][]int64, error) {
	f.seen = append(f.seen, texts...)
	out := make([][]int64, len(texts))
	for i, t := range texts {
		parts := strings.Fields(t)
		ids := make([]int64, len(parts))
		for j := range parts {
			ids[j] = int64(j + 1)
		}
		out[i] = ids
	}
	return out, nil
}

// fakeSession produces deterministic hidden states for testing mean-pooling and normalization.
type fakeSession struct {
	withTokenTypeIDs bool
	uniformHidden    bool
	zeroOutput       bool
	calls            []map[string][][]int64
}

func (f *fakeSession) InputNames() []string {
	if f.withTokenTypeIDs {
		return []string{"input_ids", "attention_mask", "token_type_ids"}
	}
	return []string{"input_ids", "attention_mask"}
}

func (f *fakeSession) Run(feed map[string][][]int64) ([][][]float32, error) {
	cp := make(map[string][][]int64, len(feed))
	for k, mat := range feed {
		m := make([][]int64, len(mat))
		for i, row := range mat {
			r := make([]int64, len(row))
			copy(r, row)
			m[i] = r
		}
		cp[k] = m
	}
	f.calls = append(f.calls, cp)

	ids := feed["input_ids"]
	out := make([][][]float32, len(ids))
	for r, row := range ids {
		seq := make([][]float32, len(row))
		for t, id := range row {
			v := float32(id)
			switch {
			case f.zeroOutput:
				seq[t] = []float32{0, 0, 0}
			case f.uniformHidden:
				seq[t] = []float32{v, v, v}
			default:
				seq[t] = []float32{v, v*0.5 + 1.0, v * 2.0}
			}
		}
		out[r] = seq
	}
	return out, nil
}

func TestSemanticDifferentialEmbed(t *testing.T) {
	cases := loadMatcherCases(t)
	for _, tc := range cases.SemanticEmbed {
		t.Run(tc.Name, func(t *testing.T) {
			tok := &fakeTokenizer{}
			sess := &fakeSession{
				withTokenTypeIDs: tc.WithTokenTypeIDs,
				zeroOutput:       tc.ZeroOutput,
			}
			scorer := NewOnnxEmbeddingScorer(sess, tok, OnnxEmbeddingScorerOpts{BatchSize: tc.BatchSize})
			if scorer.Name() != SemanticModelName {
				t.Errorf("Name() = %q, want %q", scorer.Name(), SemanticModelName)
			}

			got, err := scorer.Embed(tc.Texts)
			if err != nil {
				t.Fatalf("Embed: %v", err)
			}

			gotSeen := tok.seen
			if gotSeen == nil {
				gotSeen = []string{}
			}
			wantSeen := tc.SeenPrefixed
			if wantSeen == nil {
				wantSeen = []string{}
			}
			if !reflect.DeepEqual(gotSeen, wantSeen) {
				t.Errorf("seen prefixed = %#v, want %#v", gotSeen, wantSeen)
			}

			gotCalls := sess.calls
			if gotCalls == nil {
				gotCalls = []map[string][][]int64{}
			}
			wantCalls := tc.Calls
			if wantCalls == nil {
				wantCalls = []map[string][][]int64{}
			}
			if !reflect.DeepEqual(gotCalls, wantCalls) {
				t.Errorf("session calls = %#v, want %#v", gotCalls, wantCalls)
			}

			if len(got) != len(tc.Vectors) {
				t.Fatalf("len(vectors) = %d, want %d", len(got), len(tc.Vectors))
			}
			for i := range got {
				if len(got[i]) != len(tc.Vectors[i]) {
					t.Fatalf("vectors[%d] dim = %d, want %d", i, len(got[i]), len(tc.Vectors[i]))
				}
				for j := range got[i] {
					if diff := math.Abs(float64(got[i][j] - tc.Vectors[i][j])); diff > 1e-6 {
						t.Errorf("vectors[%d][%d] = %.8g, want %.8g (diff=%.3e)", i, j, got[i][j], tc.Vectors[i][j], diff)
					}
				}
			}
		})
	}
}

func TestSemanticDifferentialAvailability(t *testing.T) {
	cases := loadMatcherCases(t)

	// Register a dummy backend so SemanticProblem matches Python venv where onnxruntime/tokenizers exist.
	RegisterSemanticBackend(func(_ string, _ int) (SemanticScorer, error) {
		return nil, errors.New("not an onnx file")
	})
	t.Cleanup(func() {
		RegisterSemanticBackend(nil)
		ResetSemanticIntegrityFailures()
	})

	for _, tc := range cases.SemanticAvailability {
		t.Run(tc.Name, func(t *testing.T) {
			ResetSemanticIntegrityFailures()
			dir := ""
			if tc.ModelDirSet {
				dir = t.TempDir()
				for fname, content := range tc.Files {
					if err := os.WriteFile(filepath.Join(dir, fname), []byte(content), 0o600); err != nil {
						t.Fatalf("write %s: %v", fname, err)
					}
				}
			}
			settings := config.OCRSettings{
				Enabled:          true,
				SemanticEnabled:  tc.Enabled,
				SemanticModelDir: dir,
				SemanticThreads:  1,
			}

			gotProb := SemanticProblem(settings)
			wantProb := ""
			if tc.Problem != nil {
				wantProb = *tc.Problem
			}
			if gotProb != wantProb {
				t.Errorf("SemanticProblem = %q, want %q", gotProb, wantProb)
			}

			if tc.ModelDirSet && (tc.Verify != nil || tc.Name == "valid_manifest_without_size" || tc.Name == "valid_provisioned_dir") {
				gotVer := VerifyManifest(dir)
				wantVer := ""
				if tc.Verify != nil {
					wantVer = *tc.Verify
				}
				if gotVer != wantVer {
					t.Errorf("VerifyManifest = %q, want %q", gotVer, wantVer)
				}
				if gotAlias := VerifySemanticManifest(dir); gotAlias != gotVer {
					t.Errorf("VerifySemanticManifest = %q, want %q", gotAlias, gotVer)
				}
			}
		})
	}
}

// --- Ported unit tests from tests/test_ocr_fields_semantic.py ----------------------------------

func TestOnnxEmbeddingScorerUnitTests(t *testing.T) {
	t.Run("vectors_are_mean_pooled_over_real_tokens_and_unit_length", func(t *testing.T) {
		s := NewOnnxEmbeddingScorer(&fakeSession{uniformHidden: true}, &fakeTokenizer{})
		vecs, err := s.Embed([]string{"a b", "a b c d"})
		if err != nil {
			t.Fatalf("Embed: %v", err)
		}
		if len(vecs) != 2 || len(vecs[0]) != 3 || len(vecs[1]) != 3 {
			t.Fatalf("unexpected shape: %v", vecs)
		}
		want := float32(1.0 / math.Sqrt(3.0))
		for r, vec := range vecs {
			var normSq float64
			for _, v := range vec {
				normSq += float64(v) * float64(v)
				if math.Abs(float64(v-want)) > 1e-6 {
					t.Errorf("row %d val=%v, want %v", r, v, want)
				}
			}
			if math.Abs(math.Sqrt(normSq)-1.0) > 1e-6 {
				t.Errorf("row %d norm=%v, want 1.0", r, math.Sqrt(normSq))
			}
		}
	})

	t.Run("padding_does_not_leak_into_pooled_vector", func(t *testing.T) {
		sess := &fakeSession{uniformHidden: true}
		s := NewOnnxEmbeddingScorer(sess, &fakeTokenizer{})
		if _, err := s.Embed([]string{"a", "a b c"}); err != nil {
			t.Fatalf("Embed: %v", err)
		}
		feed := sess.calls[0]
		if len(feed["input_ids"]) != 2 || len(feed["input_ids"][0]) != 4 {
			t.Fatalf("unexpected input_ids shape: %v", feed["input_ids"])
		}
		wantMask := [][]int64{{1, 1, 0, 0}, {1, 1, 1, 1}}
		if !reflect.DeepEqual(feed["attention_mask"], wantMask) {
			t.Errorf("attention_mask = %v, want %v", feed["attention_mask"], wantMask)
		}
	})

	t.Run("every_text_is_embedded_as_query_and_batched", func(t *testing.T) {
		tok := &fakeTokenizer{}
		sess := &fakeSession{uniformHidden: true}
		s := NewOnnxEmbeddingScorer(sess, tok, OnnxEmbeddingScorerOpts{BatchSize: 4})
		texts := make([]string, 10)
		for i := range texts {
			texts[i] = "item"
		}
		vecs, err := s.Embed(texts)
		if err != nil {
			t.Fatalf("Embed: %v", err)
		}
		if len(vecs) != 10 {
			t.Fatalf("len(vecs) = %d, want 10", len(vecs))
		}
		var batchSizes []int
		for _, c := range sess.calls {
			batchSizes = append(batchSizes, len(c["input_ids"]))
		}
		if !reflect.DeepEqual(batchSizes, []int{4, 4, 2}) {
			t.Errorf("batchSizes = %v, want [4 4 2]", batchSizes)
		}
		for _, seen := range tok.seen {
			if seen != Prefix+"item" {
				t.Errorf("seen %q, want %q", seen, Prefix+"item")
			}
		}
	})
}

func writeProvisionedDir(t *testing.T, onnxData []byte) string {
	t.Helper()
	dir := t.TempDir()
	tokData := []byte("{}")
	if err := os.WriteFile(filepath.Join(dir, ModelFile), onnxData, 0o600); err != nil {
		t.Fatalf("write model: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, TokenizerFile), tokData, 0o600); err != nil {
		t.Fatalf("write tokenizer: %v", err)
	}
	hOnnx := sha256.Sum256(onnxData)
	hTok := sha256.Sum256(tokData)
	manifest := map[string]any{
		"source": map[string]any{"repository": "example/model", "revision": "abc"},
		"artifacts": map[string]any{
			ModelFile:     map[string]any{"sha256": hex.EncodeToString(hOnnx[:]), "size": len(onnxData)},
			TokenizerFile: map[string]any{"sha256": hex.EncodeToString(hTok[:]), "size": len(tokData)},
		},
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), raw, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return dir
}

func TestSemanticIntegrityMemoryAndCapability(t *testing.T) {
	t.Cleanup(func() {
		RegisterSemanticBackend(nil)
		ResetSemanticIntegrityFailures()
	})

	t.Run("no_backend_reports_library_missing", func(t *testing.T) {
		RegisterSemanticBackend(nil)
		ResetSemanticIntegrityFailures()
		dir := writeProvisionedDir(t, []byte("not an onnx file"))
		cfg := config.OCRSettings{SemanticEnabled: true, SemanticModelDir: dir, SemanticThreads: 1}

		if got := SemanticProblem(cfg); got != "library_missing" {
			t.Errorf("SemanticProblem = %q, want library_missing", got)
		}
		if got := BuildScorer(cfg); got != nil {
			t.Errorf("BuildScorer = %v, want nil", got)
		}
		_, err := OnnxEmbeddingScorerFromDirectory(dir, 1)
		var su *SemanticUnavailable
		if !errors.As(err, &su) || su.Reason != "library_missing" {
			t.Errorf("OnnxEmbeddingScorerFromDirectory err = %v, want SemanticUnavailable(library_missing)", err)
		}
		capMeta := SemanticCapability(cfg, nil)
		if capMeta.Status != "unavailable" || capMeta.Requested != "auto" || capMeta.Model != nil || capMeta.Reason == nil || *capMeta.Reason != "library_missing" {
			t.Errorf("SemanticCapability = %+v", capMeta)
		}
	})

	t.Run("tampered_same_size_file_refused_and_remembered", func(t *testing.T) {
		RegisterSemanticBackend(func(_ string, _ int) (SemanticScorer, error) {
			t.Fatal("loader must not be called when manifest integrity fails")
			return nil, nil
		})
		ResetSemanticIntegrityFailures()

		dir := writeProvisionedDir(t, []byte("not an onnx file"))
		// Same length (16 bytes), different content: size check passes, SHA-256 check fails!
		if err := os.WriteFile(filepath.Join(dir, ModelFile), []byte("NOT an onnx file"), 0o600); err != nil {
			t.Fatalf("tamper model: %v", err)
		}
		cfg := config.OCRSettings{SemanticEnabled: true, SemanticModelDir: dir, SemanticThreads: 1}

		if got := SemanticProblem(cfg); got != "" {
			t.Errorf("SemanticProblem before BuildScorer = %q, want empty (size matches)", got)
		}
		if got := VerifyManifest(dir); got != "model_integrity_failed" {
			t.Errorf("VerifyManifest = %q, want model_integrity_failed", got)
		}
		if got := BuildScorer(cfg); got != nil {
			t.Errorf("BuildScorer = %v, want nil", got)
		}
		// Integrity failure must be remembered across calls (matching _INTEGRITY_FAILED).
		if got := SemanticProblem(cfg); got != "model_integrity_failed" {
			t.Errorf("SemanticProblem after BuildScorer = %q, want model_integrity_failed", got)
		}
	})

	t.Run("intact_directory_whose_loader_fails_hides_raw_error", func(t *testing.T) {
		rawSecretErr := errors.New("onnxruntime C++ error at /secret/internal/path/model.onnx")
		RegisterSemanticBackend(func(_ string, _ int) (SemanticScorer, error) {
			return nil, rawSecretErr
		})
		ResetSemanticIntegrityFailures()

		dir := writeProvisionedDir(t, []byte("not an onnx file"))
		cfg := config.OCRSettings{SemanticEnabled: true, SemanticModelDir: dir, SemanticThreads: 1}

		if got := VerifyManifest(dir); got != "" {
			t.Errorf("VerifyManifest = %q, want empty", got)
		}
		if got := SemanticProblem(cfg); got != "" {
			t.Errorf("SemanticProblem = %q, want empty", got)
		}
		_, err := OnnxEmbeddingScorerFromDirectory(dir, 1)
		var su *SemanticUnavailable
		if !errors.As(err, &su) {
			t.Fatalf("expected *SemanticUnavailable, got %T (%v)", err, err)
		}
		if su.Reason != "model_failed_to_load" || su.Error() != "model_failed_to_load" {
			t.Errorf("reason/Error = %q/%q, want model_failed_to_load", su.Reason, su.Error())
		}
		if strings.Contains(su.Error(), "/secret") {
			t.Errorf("SemanticUnavailable leaked raw path/message: %q", su.Error())
		}
		if got := BuildScorer(cfg); got != nil {
			t.Errorf("BuildScorer = %v, want nil", got)
		}
		capMeta := SemanticCapability(cfg, nil)
		if capMeta.Status != "unavailable" || capMeta.Reason == nil || *capMeta.Reason != "model_failed_to_load" {
			t.Errorf("SemanticCapability = %+v, want reason=model_failed_to_load", capMeta)
		}
	})

	t.Run("loaded_scorer_reports_used_capability", func(t *testing.T) {
		stub := NewOnnxEmbeddingScorer(&fakeSession{uniformHidden: true}, &fakeTokenizer{})
		RegisterSemanticBackend(func(_ string, _ int) (SemanticScorer, error) {
			return stub, nil
		})
		ResetSemanticIntegrityFailures()

		dir := writeProvisionedDir(t, []byte("valid placeholder"))
		cfg := config.OCRSettings{SemanticEnabled: true, SemanticModelDir: dir, SemanticThreads: 2}

		got := BuildScorer(cfg)
		if got == nil || got.Name() != SemanticModelName {
			t.Fatalf("BuildScorer = %v, want %q", got, SemanticModelName)
		}
		capMeta := SemanticCapability(cfg, got)
		if capMeta.Status != "used" || capMeta.Requested != "auto" || capMeta.Reason != nil || capMeta.Model == nil || *capMeta.Model != SemanticModelName {
			t.Errorf("SemanticCapability = %+v", capMeta)
		}
	})

	t.Run("concurrent_access_is_race_free", func(t *testing.T) {
		RegisterSemanticBackend(func(_ string, _ int) (SemanticScorer, error) {
			return nil, errors.New("load fail")
		})
		ResetSemanticIntegrityFailures()

		dir := writeProvisionedDir(t, []byte("abcd"))
		if err := os.WriteFile(filepath.Join(dir, ModelFile), []byte("efgh"), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		cfg := config.OCRSettings{SemanticEnabled: true, SemanticModelDir: dir, SemanticThreads: 1}

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = SemanticProblem(cfg)
				_ = BuildScorer(cfg)
				_ = SemanticCapability(cfg, nil)
			}()
		}
		wg.Wait()
	})
}
