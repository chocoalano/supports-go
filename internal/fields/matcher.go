package fields

import (
	"fmt"
	"math"
	"strings"
)

// Port of app/services/ocr/fields/matcher.py.

const (
	// Accept is the minimum combined score for a label to be a candidate for a field.
	Accept = 0.75
	// Floor is the threshold below which a label is not even listed as a weak candidate.
	Floor = 0.45
	// SemanticBoost is the maximum boost added by the semantic model to a lexically accepted label.
	SemanticBoost = 0.05
	// SemanticFloor is the cosine floor below which no semantic boost is added.
	SemanticFloor = 0.85
	// SemanticOnlyScore is the combined score assigned to a two-way best semantic-only match.
	SemanticOnlyScore = 0.76
	// GeneralisedScore is the combined score assigned to a more general label picked by the model.
	GeneralisedScore = 0.76
	// GeneralisedMinLexical is the minimum lexical similarity for a generalised match.
	GeneralisedMinLexical = 0.5
	// SemanticOnlyMin is the minimum semantic cosine for a semantic-only match.
	SemanticOnlyMin = 0.90
	// SemanticMargin is the required lead over the runner-up for semantic ranking decisions.
	SemanticMargin = 0.02
	// RivalMargin is the score lead by which another field takes a label.
	RivalMargin = 0.1
	// QualifiedScore is the combined score when a partial label is completed by a heading above it.
	QualifiedScore = 0.80
	// MaxRemembered caps each per-run memo table so high-cardinality pages stay bounded in memory.
	MaxRemembered = 100_000
)

// Score holds the lexical, optional semantic, and combined score plus match basis for a (field, label) pair.
// Port of app/services/ocr/fields/matcher.py:Score.
type Score struct {
	Lexical  float64
	Semantic *float64
	Combined float64
	Basis    string
}

// NewScore creates a Score with default Basis "lexical" when basis is empty.
func NewScore(lexical float64, semantic *float64, combined float64, basis string) Score {
	if basis == "" {
		basis = "lexical"
	}
	var semCopy *float64
	if semantic != nil {
		v := *semantic
		semCopy = &v
	}
	return Score{
		Lexical:  lexical,
		Semantic: semCopy,
		Combined: combined,
		Basis:    basis,
	}
}

// PhrasesOpts holds keyword-only options for Phrases.
type PhrasesOpts struct {
	Bare bool
}

// Phrases returns what a field is called: its name, aliases, and (when Bare is true, the default)
// two lexical shortenings: its own path leaf name and, for date/datetime fields, its own name
// without the "tanggal"/date concept.
// Port of app/services/ocr/fields/matcher.py:phrases.
func Phrases(spec *FieldSpec, opts ...PhrasesOpts) []string {
	bare := true
	if len(opts) > 0 {
		bare = opts[0].Bare
	}

	name := strings.ReplaceAll(spec.Name, "_", " ")
	out := make([]string, 0, 1+len(spec.Aliases)+2)
	out = append(out, name)
	out = append(out, spec.Aliases...)
	if !bare {
		return out
	}

	// Of the field's *own* name: `lahir_tanggal` is `tanggal` of the object `lahir`.
	own := spec.Name
	if idx := strings.LastIndexByte(spec.Path, '.'); idx >= 0 {
		tail := spec.Path[idx+1:]
		if bracket := strings.IndexByte(tail, '['); bracket >= 0 {
			tail = tail[:bracket]
		}
		own = tail
	}
	if !strings.HasSuffix(spec.Name, own) {
		own = spec.Name
	}
	own = strings.ReplaceAll(own, "_", " ")
	if own != name && !sliceContainsString(out, own) {
		out = append(out, own)
	}

	if spec.Type == "date" || spec.Type == "datetime" {
		tokens := PhraseTokens(own)
		parts := make([]string, 0, len(tokens))
		for _, tok := range tokens {
			isTanggal := false
			for _, c := range tok.Concepts {
				if c == "tanggal" {
					isTanggal = true
					break
				}
			}
			if !isTanggal {
				parts = append(parts, tok.Text)
			}
		}
		short := strings.Join(parts, " ")
		if short != "" && short != name && !sliceContainsString(out, short) {
			out = append(out, short)
		}
	}

	return out
}

func sliceContainsString(xs []string, target string) bool {
	for _, x := range xs {
		if x == target {
			return true
		}
	}
	return false
}

// MatcherOpts holds the constructor options for NewMatcher.
type MatcherOpts struct {
	Leaves            []*FieldSpec
	Objects           []*FieldSpec
	Labels            []Label
	ExtraLeaves       []*FieldSpec
	Competitors       map[string]bool // nil means every embedded label competes
	Scorer            SemanticScorer
	MaxTexts          int
	AllowSemanticOnly bool
}

type scoreMemoKey struct {
	path string
	name string
	text string
}

type wordedMemoKey struct {
	path string
	name string
}

type sectionMemoKey struct {
	segment *Segment
	text    string
	kind    string
}

type sectionMemoVal struct {
	heading string
	found   bool
}

type topTwoVal struct {
	ok       bool
	first    float64
	runnerUp float64
}

type rowTopVal struct {
	at     int
	first  float64
	second float64
}

// Matcher scores how well document labels name requested schema fields, combining lexicon
// similarity with optional bounded embedding-model similarity and section context.
// Port of app/services/ocr/fields/matcher.py:Matcher.
type Matcher struct {
	leaves      []*FieldSpec
	extra       []*FieldSpec
	objects     []*FieldSpec
	allowOnly   bool
	competitors map[string]bool

	// Dense float32 table of shape (numRows, numCols) matching numpy's self._best.
	best        []float32
	numRows     int
	numCols     int
	row         map[string]int
	column      map[string]int
	columnTexts []string
	tops        map[string]topTwoVal
	rowTops     map[string]rowTopVal
	worded      map[wordedMemoKey]bool

	SemanticUsed    bool
	SemanticPartial bool

	sectionMemo map[sectionMemoKey]sectionMemoVal
	lexicalMemo map[scoreMemoKey]float64
	scoresMemo  map[scoreMemoKey]Score
	missingMemo map[scoreMemoKey][]string
	namedMemo   map[string]bool
}

// NewMatcher builds a Matcher over the schema leaves, objects, and detected labels.
// When opts.Scorer is non-nil and both fields and labels are present, embeddings are computed
// within opts.MaxTexts budget (at most half for schema phrases, remainder for unique label texts).
func NewMatcher(opts MatcherOpts) (*Matcher, error) {
	m := &Matcher{
		leaves:      opts.Leaves,
		extra:       opts.ExtraLeaves,
		objects:     opts.Objects,
		allowOnly:   opts.AllowSemanticOnly,
		competitors: opts.Competitors,
		row:         make(map[string]int),
		column:      make(map[string]int),
		tops:        make(map[string]topTwoVal),
		rowTops:     make(map[string]rowTopVal),
		worded:      make(map[wordedMemoKey]bool),
		sectionMemo: make(map[sectionMemoKey]sectionMemoVal),
		lexicalMemo: make(map[scoreMemoKey]float64),
		scoresMemo:  make(map[scoreMemoKey]Score),
		missingMemo: make(map[scoreMemoKey][]string),
		namedMemo:   make(map[string]bool),
	}

	if opts.Scorer != nil && (len(m.leaves) > 0 || len(m.extra) > 0) && len(opts.Labels) > 0 {
		if err := m.embed(opts.Scorer, opts.Labels, opts.MaxTexts); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (m *Matcher) embed(scorer SemanticScorer, labels []Label, maxTexts int) error {
	allSpecs := make([]*FieldSpec, 0, len(m.leaves)+len(m.extra))
	allSpecs = append(allSpecs, m.leaves...)
	allSpecs = append(allSpecs, m.extra...)

	queryOrder := make([]string, 0, len(allSpecs))
	queries := make(map[string][]string, len(allSpecs))
	for _, spec := range allSpecs {
		wanted := Phrases(spec, PhrasesOpts{Bare: false})
		if spec.Description != nil && *spec.Description != "" {
			wanted = append(wanted, wanted[0]+": "+*spec.Description)
		}
		if _, exists := queries[spec.Path]; !exists {
			queryOrder = append(queryOrder, spec.Path)
		}
		queries[spec.Path] = wanted
	}

	flat := make([]string, 0, len(allSpecs)*2)
	flatSeen := make(map[string]bool, len(allSpecs)*2)
	for _, path := range queryOrder {
		for _, q := range queries[path] {
			if !flatSeen[q] {
				flatSeen[q] = true
				flat = append(flat, q)
			}
		}
	}
	half := maxTexts / 2
	if half < 0 {
		half = 0
	}
	if len(flat) > half {
		flat = flat[:half]
		m.SemanticPartial = true
	}

	texts := make([]string, 0, len(labels))
	textSeen := make(map[string]bool, len(labels))
	for _, label := range labels {
		if !textSeen[label.Text] {
			textSeen[label.Text] = true
			texts = append(texts, label.Text)
		}
	}
	room := maxTexts - len(flat)
	if room < 0 {
		room = 0
	}
	if len(texts) > room {
		texts = texts[:room]
		m.SemanticPartial = true
	}
	if len(flat) == 0 || len(texts) == 0 {
		return nil
	}

	// Preserve Python's exact embedding call order: labels first, then queries.
	labelVectors, err := scorer.Embed(texts)
	if err != nil {
		return err
	}
	if len(labelVectors) != len(texts) {
		return fmt.Errorf("semantic scorer returned %d vectors for %d label texts", len(labelVectors), len(texts))
	}
	queryVectors, err := scorer.Embed(flat)
	if err != nil {
		return err
	}
	if len(queryVectors) != len(flat) {
		return fmt.Errorf("semantic scorer returned %d vectors for %d query texts", len(queryVectors), len(flat))
	}

	position := make(map[string]int, len(flat))
	for i, q := range flat {
		position[q] = i
	}

	type rowPlan struct {
		path  string
		known []int
	}
	plans := make([]rowPlan, 0, len(queryOrder))
	for _, path := range queryOrder {
		group := queries[path]
		var known []int
		for _, q := range group {
			if pos, ok := position[q]; ok {
				known = append(known, pos)
			}
		}
		if len(known) > 0 {
			m.row[path] = len(plans)
			plans = append(plans, rowPlan{path: path, known: known})
		}
	}
	if len(plans) == 0 {
		return nil
	}

	numRows := len(plans)
	numCols := len(texts)
	best := make([]float32, numRows*numCols)
	for r, plan := range plans {
		rowOffset := r * numCols
		for c := 0; c < numCols; c++ {
			lv := labelVectors[c]
			maxVal := dotFloat32(queryVectors[plan.known[0]], lv)
			for _, qIdx := range plan.known[1:] {
				v := dotFloat32(queryVectors[qIdx], lv)
				if v > maxVal {
					maxVal = v
				}
			}
			best[rowOffset+c] = maxVal
		}
	}

	m.best = best
	m.numRows = numRows
	m.numCols = numCols
	m.columnTexts = texts
	for c, text := range texts {
		m.column[text] = c
	}
	m.SemanticUsed = true
	return nil
}

func dotFloat32(a, b []float32) float32 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var sum float32
	for i := 0; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func (m *Matcher) semanticScore(path, text string) (float64, bool) {
	if m.best == nil {
		return 0, false
	}
	r, okR := m.row[path]
	c, okC := m.column[text]
	if !okR || !okC {
		return 0, false
	}
	return float64(m.best[r*m.numCols+c]), true
}

// -- scores -----------------------------------------------------------------------------------

// Lexical returns the maximum lexicon Similarity across all Phrases(spec) against text (memoized).
// Port of app/services/ocr/fields/matcher.py:Matcher.lexical.
func (m *Matcher) Lexical(spec *FieldSpec, text string) float64 {
	key := scoreMemoKey{path: spec.Path, name: spec.Name, text: text}
	if found, ok := m.lexicalMemo[key]; ok {
		return found
	}
	best := 0.0
	for i, p := range Phrases(spec) {
		s := Similarity(p, text)
		if i == 0 || s > best {
			best = s
		}
	}
	if len(m.lexicalMemo) < MaxRemembered {
		m.lexicalMemo[key] = best
	}
	return best
}

// NamesAField reports whether text lexically names any requested leaf field (>= Accept).
// Port of app/services/ocr/fields/matcher.py:Matcher.names_a_field.
func (m *Matcher) NamesAField(text string) bool {
	if found, ok := m.namedMemo[text]; ok {
		return found
	}
	found := false
	for _, leaf := range m.leaves {
		if m.Lexical(leaf, text) >= Accept {
			found = true
			break
		}
	}
	if len(m.namedMemo) < MaxRemembered {
		m.namedMemo[text] = found
	}
	return found
}

// Score returns the combined lexical + optional semantic Score for (spec, text) (memoized).
// Port of app/services/ocr/fields/matcher.py:Matcher.score.
func (m *Matcher) Score(spec *FieldSpec, text string) Score {
	key := scoreMemoKey{path: spec.Path, name: spec.Name, text: text}
	if found, ok := m.scoresMemo[key]; ok {
		return found
	}
	found := m.computeScore(spec, text)
	if len(m.scoresMemo) < MaxRemembered {
		m.scoresMemo[key] = found
	}
	return found
}

func (m *Matcher) computeScore(spec *FieldSpec, text string) Score {
	lex := m.Lexical(spec, text)
	sem, hasSem := m.semanticScore(spec.Path, text)
	if !hasSem {
		return Score{Lexical: lex, Semantic: nil, Combined: lex, Basis: "lexical"}
	}
	semVal := sem

	if lex >= Accept {
		boost := (sem - SemanticFloor) / (1.0 - SemanticFloor)
		if boost < 0.0 {
			boost = 0.0
		}
		if boost > 1.0 {
			boost = 1.0
		}
		combined := lex + float64(SemanticBoost*boost)
		if combined > 1.0 {
			combined = 1.0
		}
		return Score{Lexical: lex, Semantic: &semVal, Combined: combined, Basis: "lexical"}
	}

	if lex >= GeneralisedMinLexical && m.clearTop(spec, text) && m.general(spec, text) {
		return Score{Lexical: lex, Semantic: &semVal, Combined: GeneralisedScore, Basis: "generalised"}
	}

	if m.allowOnly && lex < GeneralisedMinLexical && m.semanticOnly(spec, text, sem) {
		return Score{Lexical: lex, Semantic: &semVal, Combined: SemanticOnlyScore, Basis: "semantic"}
	}

	return Score{Lexical: lex, Semantic: &semVal, Combined: lex, Basis: "lexical"}
}

func (m *Matcher) general(spec *FieldSpec, text string) bool {
	for _, p := range Phrases(spec) {
		if LabelCoverage(p, text) >= 0.99 {
			return true
		}
	}
	return false
}

func (m *Matcher) clearTop(spec *FieldSpec, text string) bool {
	mine, ok := m.semanticScore(spec.Path, text)
	if !ok || (m.competitors != nil && !m.competitors[text]) {
		return false
	}
	tops := m.topTwo(spec.Path)
	if !tops.ok {
		return false
	}
	return mine == tops.first && tops.first-tops.runnerUp >= SemanticMargin
}

func (m *Matcher) topTwo(path string) topTwoVal {
	if cached, ok := m.tops[path]; ok {
		return cached
	}
	r := m.row[path]
	rowOffset := r * m.numCols

	count := 0
	var first, second float32
	for c, text := range m.columnTexts {
		if m.competitors != nil && !m.competitors[text] {
			continue
		}
		v := m.best[rowOffset+c]
		if count == 0 {
			first = v
		} else if count == 1 {
			if v > first {
				second = first
				first = v
			} else {
				second = v
			}
		} else {
			if v >= first {
				second = first
				first = v
			} else if v > second {
				second = v
			}
		}
		count++
	}

	var res topTwoVal
	switch count {
	case 0:
		res = topTwoVal{ok: false}
	case 1:
		res = topTwoVal{ok: true, first: float64(first), runnerUp: -1.0}
	default:
		res = topTwoVal{ok: true, first: float64(first), runnerUp: float64(second)}
	}
	m.tops[path] = res
	return res
}

func (m *Matcher) semanticOnly(spec *FieldSpec, text string, sem float64) bool {
	if sem < SemanticOnlyMin {
		return false
	}

	r := m.row[spec.Path]
	c := m.column[text]
	rowOffset := r * m.numCols

	if m.numCols > 1 {
		rt, ok := m.rowTops[spec.Path]
		if !ok {
			var at int
			var first, second float32
			for col := 0; col < m.numCols; col++ {
				v := m.best[rowOffset+col]
				if col == 0 {
					at = 0
					first = v
				} else if col == 1 {
					if v > first {
						second = first
						first = v
						at = 1
					} else {
						second = v
					}
				} else {
					if v >= first {
						second = first
						first = v
						at = col
					} else if v > second {
						second = v
					}
				}
			}
			rt = rowTopVal{at: at, first: float64(first), second: float64(second)}
			m.rowTops[spec.Path] = rt
		}
		otherBest := rt.first
		if rt.at == c {
			otherBest = rt.second
		}
		if sem-otherBest < SemanticMargin {
			return false
		}
	}

	if m.numRows > 1 {
		hasOther := false
		var otherMax float32
		for otherRow := 0; otherRow < m.numRows; otherRow++ {
			if otherRow == r {
				continue
			}
			v := m.best[otherRow*m.numCols+c]
			if !hasOther || v > otherMax {
				otherMax = v
				hasOther = true
			}
		}
		if hasOther && sem-float64(otherMax) < SemanticMargin {
			return false
		}
	}

	wkey := wordedMemoKey{path: spec.Path, name: spec.Name}
	isWorded, ok := m.worded[wkey]
	if !ok {
		for _, labelText := range m.columnTexts {
			if m.Lexical(spec, labelText) >= Floor {
				isWorded = true
				break
			}
		}
		m.worded[wkey] = isWorded
	}
	return !isWorded
}

// Rival reports whether a different leaf field names text clearly better than rank (> rank + RivalMargin).
// Port of app/services/ocr/fields/matcher.py:Matcher.rival.
func (m *Matcher) Rival(spec *FieldSpec, text string, rank float64) bool {
	for _, other := range m.leaves {
		if other.Path != spec.Path && m.Score(other, text).Combined > rank+RivalMargin {
			return true
		}
	}
	return false
}

// RivalsAtPar returns other leaf fields of the same type whose score on text is at least Accept
// and within RivalMargin of rank.
// Port of app/services/ocr/fields/matcher.py:Matcher.rivals_at_par.
func (m *Matcher) RivalsAtPar(spec *FieldSpec, text string, rank float64) []*FieldSpec {
	var out []*FieldSpec
	for _, other := range m.leaves {
		if other.Path == spec.Path || other.Type != spec.Type {
			continue
		}
		sc := m.Score(other, text).Combined
		if math.Abs(sc-rank) <= RivalMargin && sc >= Accept {
			out = append(out, other)
		}
	}
	return out
}

// -- sections ---------------------------------------------------------------------------------

// Qualified reports whether label says part of spec's name and a heading above it in doc says the rest.
// Port of app/services/ocr/fields/matcher.py:Matcher.qualified.
func (m *Matcher) Qualified(doc *DocumentModel, label Label, spec *FieldSpec) bool {
	missing := m.leftUnsaid(spec, label.Text)
	if len(missing) == 0 {
		return false
	}
	headings := doc.HeadingsAbove(label)
	for _, words := range missing {
		for _, h := range headings {
			if Similarity(words, h) >= Accept {
				return true
			}
		}
	}
	return false
}

func (m *Matcher) leftUnsaid(spec *FieldSpec, text string) []string {
	key := scoreMemoKey{path: spec.Path, name: spec.Name, text: text}
	if found, ok := m.missingMemo[key]; ok {
		return found
	}
	var found []string
	for _, phrase := range Phrases(spec) {
		if LabelCoverage(phrase, text) >= 0.99 {
			if words := Remainder(phrase, text); words != "" {
				found = append(found, words)
			}
		}
	}
	if len(m.missingMemo) < MaxRemembered {
		m.missingMemo[key] = found
	}
	return found
}

// Section returns the nearest heading above label in its column that matches any schema object
// (Similarity >= 0.5), or ("", false) if none.
// Port of app/services/ocr/fields/matcher.py:Matcher.section.
func (m *Matcher) Section(doc *DocumentModel, label Label) (string, bool) {
	key := sectionMemoKey{segment: label.Segment, text: label.Text, kind: label.Kind}
	if cached, ok := m.sectionMemo[key]; ok {
		return cached.heading, cached.found
	}
	var res sectionMemoVal
	for _, heading := range doc.HeadingsAbove(label) {
		matched := false
		for _, obj := range m.objects {
			for _, p := range Phrases(obj) {
				if Similarity(p, heading) >= 0.5 {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if matched {
			res = sectionMemoVal{heading: heading, found: true}
			break
		}
	}
	if len(m.sectionMemo) < MaxRemembered {
		m.sectionMemo[key] = res
	}
	return res.heading, res.found
}

// Context returns how well label's section heading names parent (0.0 to 1.0).
// Port of app/services/ocr/fields/matcher.py:Matcher.context.
func (m *Matcher) Context(doc *DocumentModel, label Label, parent *FieldSpec) float64 {
	if parent == nil {
		return 0.0
	}
	heading, ok := m.Section(doc, label)
	if !ok {
		return 0.0
	}
	best := 0.0
	for i, p := range Phrases(parent) {
		s := Similarity(p, heading)
		if i == 0 || s > best {
			best = s
		}
	}
	return best
}
