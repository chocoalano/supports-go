package fields

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/esas/supports-go/internal/config"
)

// Port of app/services/ocr/fields/semantic.py.

const (
	ModelFile     = "model_quantized.onnx"
	TokenizerFile = "tokenizer.json"
	ManifestFile  = "model_manifest.json"
	Prefix        = "query: "

	// SemanticModelName is the model identifier reported in SemanticMeta when the local
	// ONNX embedding scorer is active.
	SemanticModelName = "multilingual-e5-small"

	defaultEmbedBatchSize = 32
	maxManifestBytes      = 1 << 20 // 1 MiB safety cap for reading model_manifest.json
)

// SemanticUnavailable indicates the local semantic model cannot be used.
// Reason is a stable code, never a raw library or filesystem path message.
// Port of app/services/ocr/fields/semantic.py:SemanticUnavailable.
type SemanticUnavailable struct {
	Reason string
}

func (e *SemanticUnavailable) Error() string {
	return e.Reason
}

// SemanticScorer embeds short field/label phrases into unit-length L2-normalized float32 vectors,
// one vector per input text.
// Port of app/services/ocr/fields/semantic.py:SemanticScorer.
type SemanticScorer interface {
	Name() string
	Embed(texts []string) ([][]float32, error)
}

// EmbeddingTokenizer tokenizes a batch of texts into token ID sequences (with truncation applied).
type EmbeddingTokenizer interface {
	EncodeBatch(texts []string) ([][]int64, error)
}

// EmbeddingSession runs one forward pass of the ONNX embedding model on padded int64 inputs,
// returning the last hidden state tensor of shape [batch][seqLen][hiddenDim].
type EmbeddingSession interface {
	InputNames() []string
	Run(feed map[string][][]int64) ([][][]float32, error)
}

// OnnxEmbeddingScorerOpts holds optional settings for NewOnnxEmbeddingScorer.
type OnnxEmbeddingScorerOpts struct {
	BatchSize int
}

// OnnxEmbeddingScorer wraps an embedding session and tokenizer to produce mean-pooled,
// L2-normalized float32 vectors matching intfloat/multilingual-e5-small.
// Nothing is cached between calls: document texts must not outlive a request.
// Port of app/services/ocr/fields/semantic.py:OnnxEmbeddingScorer.
type OnnxEmbeddingScorer struct {
	session   EmbeddingSession
	tokenizer EmbeddingTokenizer
	batchSize int
	inputs    map[string]bool
}

// NewOnnxEmbeddingScorer constructs an OnnxEmbeddingScorer with the given session and tokenizer.
// BatchSize defaults to 32 when opts is omitted; when provided, values < 1 are clamped to 1.
func NewOnnxEmbeddingScorer(
	session EmbeddingSession,
	tokenizer EmbeddingTokenizer,
	opts ...OnnxEmbeddingScorerOpts,
) *OnnxEmbeddingScorer {
	batch := defaultEmbedBatchSize
	if len(opts) > 0 {
		batch = opts[0].BatchSize
		if batch < 1 {
			batch = 1
		}
	}
	inputs := make(map[string]bool)
	if session != nil {
		for _, name := range session.InputNames() {
			inputs[name] = true
		}
	}
	return &OnnxEmbeddingScorer{
		session:   session,
		tokenizer: tokenizer,
		batchSize: batch,
		inputs:    inputs,
	}
}

// Name returns the model identifier ("multilingual-e5-small").
func (s *OnnxEmbeddingScorer) Name() string {
	return SemanticModelName
}

// Embed returns unit-length float32 vectors, one per text, processed in bounded batches.
func (s *OnnxEmbeddingScorer) Embed(texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return [][]float32{}, nil
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += s.batchSize {
		end := start + s.batchSize
		if end > len(texts) {
			end = len(texts)
		}
		batchVecs, err := s.embedBatch(texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, batchVecs...)
	}
	return out, nil
}

func (s *OnnxEmbeddingScorer) embedBatch(texts []string) ([][]float32, error) {
	prefixed := make([]string, len(texts))
	for i, t := range texts {
		prefixed[i] = Prefix + t
	}
	encoded, err := s.tokenizer.EncodeBatch(prefixed)
	if err != nil {
		return nil, &SemanticUnavailable{Reason: "model_failed_to_load"}
	}
	if len(encoded) != len(texts) {
		return nil, &SemanticUnavailable{Reason: "model_failed_to_load"}
	}

	width := 0
	for _, seq := range encoded {
		if len(seq) > width {
			width = len(seq)
		}
	}

	ids := make([][]int64, len(encoded))
	mask := make([][]int64, len(encoded))
	for r, seq := range encoded {
		idRow := make([]int64, width)
		maskRow := make([]int64, width)
		copy(idRow, seq)
		for c := range seq {
			maskRow[c] = 1
		}
		ids[r] = idRow
		mask[r] = maskRow
	}

	feed := map[string][][]int64{
		"input_ids":      ids,
		"attention_mask": mask,
	}
	if s.inputs["token_type_ids"] {
		tokenTypes := make([][]int64, len(encoded))
		for r := range encoded {
			tokenTypes[r] = make([]int64, width)
		}
		feed["token_type_ids"] = tokenTypes
	}

	hidden, err := s.session.Run(feed)
	if err != nil {
		return nil, &SemanticUnavailable{Reason: "model_failed_to_load"}
	}
	if len(hidden) != len(encoded) {
		return nil, &SemanticUnavailable{Reason: "model_failed_to_load"}
	}

	const minNorm float32 = 1e-12
	out := make([][]float32, len(encoded))
	for r := range encoded {
		rowHidden := hidden[r]
		dim := 0
		if len(rowHidden) > 0 {
			dim = len(rowHidden[0])
		}
		pooled := make([]float32, dim)
		var weightSum float32
		for t := 0; t < width && t < len(rowHidden); t++ {
			w := float32(mask[r][t])
			weightSum += w
			if w == 0 {
				continue
			}
			tokVec := rowHidden[t]
			for d := 0; d < dim && d < len(tokVec); d++ {
				pooled[d] += tokVec[d] * w
			}
		}
		denom := weightSum
		if denom < 1.0 {
			denom = 1.0
		}
		var normSq float32
		for d := 0; d < dim; d++ {
			v := pooled[d] / denom
			pooled[d] = v
			normSq += v * v
		}
		norm := float32(math.Sqrt(float64(normSq)))
		if norm < minNorm {
			norm = minNorm
		}
		for d := 0; d < dim; d++ {
			pooled[d] /= norm
		}
		out[r] = pooled
	}
	return out, nil
}

// --- optional native backend registry & integrity failure memory -----------------------------

// SemanticBackendLoader loads a native ONNX Runtime SemanticScorer from a provisioned
// model directory without any Python dependency.
type SemanticBackendLoader func(directory string, threads int) (SemanticScorer, error)

var (
	semanticMu      sync.RWMutex
	semanticLoader  SemanticBackendLoader
	integrityFailed = map[string]bool{}
)

// RegisterSemanticBackend registers (or clears, if nil) the native ONNX Runtime backend
// loader used by OnnxEmbeddingScorerFromDirectory and BuildScorer.
func RegisterSemanticBackend(loader SemanticBackendLoader) {
	semanticMu.Lock()
	semanticLoader = loader
	semanticMu.Unlock()
}

func getSemanticLoader() SemanticBackendLoader {
	semanticMu.RLock()
	l := semanticLoader
	semanticMu.RUnlock()
	return l
}

func isIntegrityFailed(directory string) bool {
	key := filepath.Clean(directory)
	semanticMu.RLock()
	failed := integrityFailed[key]
	semanticMu.RUnlock()
	return failed
}

func markIntegrityFailed(directory string) {
	key := filepath.Clean(directory)
	semanticMu.Lock()
	integrityFailed[key] = true
	semanticMu.Unlock()
}

// ResetSemanticIntegrityFailures clears the in-memory set of directories that previously
// failed manifest SHA-256 verification. Intended for tests.
func ResetSemanticIntegrityFailures() {
	semanticMu.Lock()
	integrityFailed = map[string]bool{}
	semanticMu.Unlock()
}

// OnnxEmbeddingScorerFromDirectory loads the semantic model from a provisioned directory
// using the registered native ONNX backend. Errors never expose raw library or path details.
// Port of app/services/ocr/fields/semantic.py:OnnxEmbeddingScorer.from_directory.
func OnnxEmbeddingScorerFromDirectory(directory string, threads int) (SemanticScorer, error) {
	loader := getSemanticLoader()
	if loader == nil {
		return nil, &SemanticUnavailable{Reason: "library_missing"}
	}
	if threads < 1 {
		threads = 1
	}
	scorer, err := loader(directory, threads)
	if err != nil {
		var su *SemanticUnavailable
		if errors.As(err, &su) {
			return nil, su
		}
		slog.Warn("ocr.semantic load failed", "error_type", fmt.Sprintf("%T", err))
		return nil, &SemanticUnavailable{Reason: "model_failed_to_load"}
	}
	if scorer == nil {
		return nil, &SemanticUnavailable{Reason: "model_failed_to_load"}
	}
	return scorer, nil
}

// --- manifest verification & readiness -------------------------------------------------------

type manifestArtifact struct {
	sha256     string
	hasSize    bool
	size       int64
	sizeIsInts bool
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// readManifest reads model_manifest.json and returns artifact metadata or a stable error reason.
// Port of app/services/ocr/fields/semantic.py:_manifest.
func readManifest(directory string) (map[string]manifestArtifact, string) {
	path := filepath.Join(directory, ManifestFile)
	if !isRegularFile(path) {
		return nil, "model_manifest_missing"
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "model_manifest_invalid"
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil || len(raw) > maxManifestBytes || !utf8.Valid(raw) {
		return nil, "model_manifest_invalid"
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, "model_manifest_invalid"
	}
	// Ensure no trailing non-whitespace tokens.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, "model_manifest_invalid"
	}

	rootObj, ok := root.(map[string]any)
	if !ok {
		return nil, "model_manifest_invalid"
	}
	artifactsRaw, ok := rootObj["artifacts"]
	if !ok {
		return nil, "model_manifest_invalid"
	}
	artifactsObj, ok := artifactsRaw.(map[string]any)
	if !ok {
		return nil, "model_manifest_invalid"
	}

	out := make(map[string]manifestArtifact, 2)
	for _, name := range []string{ModelFile, TokenizerFile} {
		entryRaw, ok := artifactsObj[name]
		if !ok {
			return nil, "model_manifest_invalid"
		}
		entryObj, ok := entryRaw.(map[string]any)
		if !ok {
			return nil, "model_manifest_invalid"
		}
		shaRaw, ok := entryObj["sha256"]
		if !ok {
			return nil, "model_manifest_invalid"
		}
		var digest string
		if shaRaw == nil {
			digest = "None"
		} else {
			digest = fmt.Sprint(shaRaw)
		}

		art := manifestArtifact{sha256: digest}
		if sizeRaw, exists := entryObj["size"]; exists && sizeRaw != nil {
			art.hasSize = true
			if num, ok := sizeRaw.(json.Number); ok {
				if iv, err := strconv.ParseInt(num.String(), 10, 64); err == nil {
					art.size = iv
					art.sizeIsInts = true
				} else if fv, err := strconv.ParseFloat(num.String(), 64); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) && math.Trunc(fv) == fv {
					art.size = int64(fv)
					art.sizeIsInts = true
				}
			}
		}
		out[name] = art
	}
	return out, ""
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	buf := make([]byte, 1<<20)
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyManifest returns "" if both model files match their manifest SHA-256 digests,
// else the stable failure reason ("model_manifest_missing", "model_manifest_invalid",
// "model_files_missing", or "model_integrity_failed").
// Port of app/services/ocr/fields/semantic.py:verify_manifest.
func VerifyManifest(directory string) string {
	manifest, reason := readManifest(directory)
	if reason != "" {
		return reason
	}
	for _, name := range []string{ModelFile, TokenizerFile} {
		art := manifest[name]
		digest, err := sha256File(filepath.Join(directory, name))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "model_files_missing"
			}
			return "model_integrity_failed"
		}
		if digest != art.sha256 {
			return "model_integrity_failed"
		}
	}
	return ""
}

// VerifySemanticManifest is an alias for VerifyManifest.
func VerifySemanticManifest(directory string) string {
	return VerifyManifest(directory)
}

// SemanticProblem returns "" when the semantic model can be tried right now, or the exact
// stable reason code explaining why it cannot be used:
// "disabled", "model_dir_not_set", "model_files_missing", "model_manifest_missing",
// "model_manifest_invalid", "model_integrity_failed", or "library_missing".
// Port of app/services/ocr/fields/semantic.py:semantic_problem.
func SemanticProblem(settings config.OCRSettings) string {
	if !settings.SemanticEnabled {
		return "disabled"
	}
	if settings.SemanticModelDir == "" {
		return "model_dir_not_set"
	}

	directory := settings.SemanticModelDir
	if !isRegularFile(filepath.Join(directory, ModelFile)) ||
		!isRegularFile(filepath.Join(directory, TokenizerFile)) {
		return "model_files_missing"
	}

	manifest, reason := readManifest(directory)
	if reason != "" {
		return reason
	}
	for _, name := range []string{ModelFile, TokenizerFile} {
		art := manifest[name]
		if !art.hasSize {
			continue
		}
		if !art.sizeIsInts {
			return "model_integrity_failed"
		}
		info, err := os.Stat(filepath.Join(directory, name))
		if err != nil || info.Size() != art.size {
			return "model_integrity_failed"
		}
	}
	if isIntegrityFailed(directory) {
		return "model_integrity_failed"
	}

	if getSemanticLoader() == nil {
		return "library_missing"
	}
	return ""
}

// BuildScorer attempts to verify and load the local semantic model from settings,
// returning nil (never panicking or returning an error) when unavailable so raw OCR
// and lexicon-only extraction never depend on it.
// Port of app/services/ocr/fields/semantic.py:build_scorer.
func BuildScorer(settings config.OCRSettings) SemanticScorer {
	if SemanticProblem(settings) != "" {
		return nil
	}

	directory := settings.SemanticModelDir
	if reason := VerifyManifest(directory); reason != "" {
		slog.Warn("ocr.semantic refused the model directory", "reason", reason)
		if reason == "model_integrity_failed" {
			markIntegrityFailed(directory)
		}
		return nil
	}

	scorer, err := OnnxEmbeddingScorerFromDirectory(directory, settings.SemanticThreads)
	if err != nil {
		return nil
	}
	return scorer
}

// SemanticCapability reports the server's semantic model capability from configuration and
// loaded scorer alone (matching FieldExtractionService.semantic_meta in service.py).
func SemanticCapability(settings config.OCRSettings, scorer SemanticScorer) SemanticMeta {
	if scorer == nil {
		reason := SemanticProblem(settings)
		if reason == "" {
			reason = "model_failed_to_load"
		}
		return SemanticMeta{
			Requested: "auto",
			Status:    "unavailable",
			Reason:    &reason,
		}
	}
	name := scorer.Name()
	return SemanticMeta{
		Requested: "auto",
		Status:    "used",
		Model:     &name,
	}
}
