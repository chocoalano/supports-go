package fields

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/esas/supports-go/internal/ocr"
	"github.com/esas/supports-go/internal/pyjson"
)

// Port of app/services/ocr/fields/engine.py: find each requested field, check it, and say when
// unsure. Exactly one reading is accepted; anything else is null with a status and a reason.

const (
	band                 = 0.08
	narrativeScore       = 0.78
	lowMean              = 0.70
	lowMinCritical       = 0.55
	defaultVerifyBelow   = 0.85
	defaultMaxRereads    = 12
	narrativeWindowWords = 8
	patternScore         = 0.78
	minIdentifyingWidth  = 8
	wordEdges            = ".,;:()<>[]{}\"'"
	valueSeparators      = " \t,;/|:-–—"
)

// A field named for one of these wants a percentage, and may be given one.
var rateWords = map[string]bool{"rate": true, "persen": true, "percent": true, "percentage": true,
	"pct": true, "tarif": true, "bunga": true, "interest": true, "diskon": true}

// RereadFunc reads one place of a page again. "" when nothing could be read there.
type RereadFunc func(page int, box Box, languages []string, scale float64) (string, error)

// GlyphFunc says what the shapes of a word's look-alike characters allow them to be.
type GlyphFunc func(page int, box Box, text string) ([]ocr.Evidence, error)

// Object is a JSON object that keeps its keys in the order of the schema.
type Object struct {
	Keys   []string
	Values map[string]any
}

func newObject() *Object { return &Object{Values: map[string]any{}} }

func (o *Object) set(key string, value any) {
	if _, ok := o.Values[key]; !ok {
		o.Keys = append(o.Keys, key)
	}
	o.Values[key] = value
}

// MarshalJSON writes the members in insertion order.
func (o *Object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range o.Keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := encodeJSON(&buf, key); err != nil {
			return nil, err
		}
		buf.WriteByte(':')
		if err := encodeJSON(&buf, o.Values[key]); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// encodeJSON writes v the way the baseline does: no HTML escaping, floats keep their ".0".
func encodeJSON(buf *bytes.Buffer, v any) error {
	if f, ok := v.(float64); ok {
		out, err := pyjson.AppendFloat(nil, f)
		if err != nil {
			return err
		}
		buf.Write(out)
		return nil
	}
	if list, ok := v.([]any); ok {
		buf.WriteByte('[')
		for i, item := range list {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := encodeJSON(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	}
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	buf.Truncate(buf.Len() - 1) // the encoder's newline
	return nil
}

// Provenance records where one table cell came from.
type Provenance struct {
	Table  string
	Record int
	Column string
	Page   int
	Refs   []Ref
}

// Outcome is what one extraction found.
type Outcome struct {
	// Results in the order their paths were first decided.
	Results         []*FieldResult
	Data            *Object
	SemanticUsed    bool
	SemanticPartial bool
	Verification    map[string]int
	Provenance      map[string]Provenance
}

// Engine reads a document against a schema.
type Engine struct {
	Scorer            SemanticScorer
	MaxTexts          int
	AllowSemanticOnly bool
	MaxArrayItems     int
	MaxRereads        int
	VerifyBelow       float64
	VerifyScope       string // "critical" or "all"
	GlyphMode         string // "off", "suggest" or "correct"
	MaxVerifyScale    float64
}

// RunOpts are the parts of a request that are not the document or the schema.
type RunOpts struct {
	Reread    RereadFunc
	Glyphs    GlyphFunc
	Languages []string
}

type candidate struct {
	label    *Label
	labelID  int
	refs     []Ref
	text     string
	relation string
	score    Score
	rank     float64
	shared   bool
	// Fields that name the same label but ask for another kind of value (a combined label).
	siblings []*FieldSpec
}

func (c *candidate) key() string {
	if c.label == nil {
		return ""
	}
	return strings.Join(pyFields(Casefold(c.label.Text)), " ")
}

type reading struct {
	cand   *candidate
	value  any
	reason string
	steps  []string
	refs   []Ref
}

type rankKey struct {
	path  string
	label int
}

type rank struct {
	score Score
	value float64
}

type run struct {
	engine      *Engine
	ctx         context.Context
	doc         *DocumentModel
	values      Context
	matcher     *Matcher
	labels      []Label
	leaves      []*FieldSpec
	parents     map[string]*FieldSpec
	options     Options
	reread      RereadFunc
	languages   []string
	look        GlyphFunc
	stats       map[string]int
	results     map[string]*FieldResult
	order       []string
	ranks       map[rankKey]rank
	titleScores map[[2]string]float64
	provenance  map[string]Provenance
}

// stopRun carries a deadline or I/O failure out of the matching.
type stopRun struct{ err error }

// tick is asked per label, line and row so the deadline can fall between small units of work.
func (st *run) tick() {
	if err := st.ctx.Err(); err != nil {
		panic(stopRun{err})
	}
}

func (st *run) put(path string, result *FieldResult) {
	if _, ok := st.results[path]; !ok {
		st.order = append(st.order, path)
	}
	st.results[path] = result
}

// Run extracts the fields of schema from doc. The error is the context's, or a failed re-read.
func (e *Engine) Run(ctx context.Context, doc *DocumentModel, schema *SchemaSpec, options Options, opts RunOpts) (out *Outcome, err error) {
	if err := RequireReferenceDates(schema.Root, options); err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			stop, ok := r.(stopRun)
			if !ok {
				panic(r)
			}
			out, err = nil, stop.err
		}
	}()

	var leaves, objects, tableFields []*FieldSpec
	parents := map[string]*FieldSpec{}
	sortFields(schema.Root, &leaves, &objects, parents, &tableFields)

	st := &run{
		engine: e, ctx: ctx, doc: doc, values: ContextFromOptions(options, inferStyle(doc)),
		leaves: leaves, parents: parents, options: options,
		reread: opts.Reread, languages: opts.Languages,
		stats: map[string]int{}, results: map[string]*FieldResult{}, ranks: map[rankKey]rank{},
		titleScores: map[[2]string]float64{}, provenance: map[string]Provenance{},
	}
	if len(st.languages) == 0 {
		st.languages = []string{"ind", "eng"}
	}
	if e.GlyphMode != "off" {
		st.look = opts.Glyphs
	}

	named := map[string]bool{}
	namesAField := func(text string) bool {
		st.tick()
		found, ok := named[text]
		if !ok {
			for _, leaf := range leaves {
				best := 0.0
				for i, p := range Phrases(leaf) {
					if s := Similarity(p, text); i == 0 || s > best {
						best = s
					}
				}
				if best >= Accept {
					found = true
					break
				}
			}
			named[text] = found
		}
		return found
	}

	labels := doc.Labels(LabelsOpts{IncludeBare: true})
	// `Rute - Batam`: a dash makes a label only of a word a field is asked for.
	labels = append(labels, doc.DashLabels(namesAField)...)
	competitors := map[string]bool{}
	for _, label := range labels {
		st.tick()
		if doc.StandsAsLabel(label) {
			competitors[label.Text] = true
		}
	}
	var scorer SemanticScorer
	if options.Semantic != "off" {
		scorer = e.Scorer
	}
	st.labels = labels
	st.matcher, err = NewMatcher(MatcherOpts{
		Leaves: leaves, ExtraLeaves: tableFields, Competitors: competitors, Objects: objects,
		Labels: labels, Scorer: scorer, MaxTexts: e.MaxTexts, AllowSemanticOnly: e.AllowSemanticOnly,
	})
	if err != nil {
		return nil, err
	}

	data := st.object(schema.Root)
	results := make([]*FieldResult, 0, len(st.order))
	for _, path := range st.order {
		results = append(results, st.results[path])
	}
	return &Outcome{
		Results: results, Data: data,
		SemanticUsed: st.matcher.SemanticUsed, SemanticPartial: st.matcher.SemanticPartial,
		Verification: st.stats, Provenance: st.provenance,
	}, nil
}

// -- structure --------------------------------------------------------------------------------

func (st *run) object(spec *FieldSpec) *Object {
	scalars := map[string]*FieldResult{}
	nested := map[string]any{}
	for _, child := range spec.Children {
		st.tick()
		switch {
		case child.IsScalar():
			result := st.scalar(child)
			scalars[child.Name] = result
			st.put(child.Path, result)
		case child.Type == "object":
			nested[child.Name] = st.object(child)
		default:
			nested[child.Name] = st.array(child)
		}
	}
	st.derive(spec, scalars)

	out := newObject()
	for _, child := range spec.Children {
		if child.IsScalar() {
			out.set(child.Name, ToJSON(child, scalars[child.Name].Value))
		} else {
			out.set(child.Name, nested[child.Name])
		}
	}
	return out
}

// -- one scalar field -------------------------------------------------------------------------

func (st *run) scalar(spec *FieldSpec) *FieldResult {
	cands := st.candidates(spec)
	if len(cands) == 0 && spec.Type == "string" && spec.Pattern != nil && *spec.Pattern != "" && identifies(spec) {
		cands = st.byPattern(spec)
	}
	if len(cands) == 0 {
		return &FieldResult{Path: spec.Path, Status: NotFound, Reason: strPtr("no_matching_label"), Required: spec.Required}
	}
	return st.decide(spec, cands)
}

// decide accepts one reading of the candidates, or says why none can be.
func (st *run) decide(spec *FieldSpec, cands []*candidate) *FieldResult {
	cands = append([]*candidate(nil), cands...)
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].rank > cands[j].rank })
	top := cands[0].rank
	var inBand []*candidate
	for _, c := range cands {
		if c.rank >= top-band {
			inBand = append(inBand, c)
		}
	}
	reads := make([]reading, 0, len(inBand))
	for _, c := range inBand {
		reads = append(reads, st.read(spec, c))
	}
	var valid []reading
	for _, r := range reads {
		if r.reason == "" {
			valid = append(valid, r)
		}
	}

	if len(valid) == 0 {
		first := reads[0]
		if first.reason == "placeholder" {
			// The form says "none": nothing to fill in, which is not a mistake to review.
			return st.fail(spec, NotFound, "placeholder", first.cand, inBand)
		}
		return st.fail(spec, Invalid, first.reason, first.cand, inBand)
	}

	var distinct [][]reading
	for _, r := range valid {
		placed := false
		for i := range distinct {
			if sameValue(distinct[i][0].value, r.value) {
				distinct[i] = append(distinct[i], r)
				placed = true
				break
			}
		}
		if !placed {
			distinct = append(distinct, []reading{r})
		}
	}
	if len(distinct) > 1 {
		keys := map[string]bool{}
		for _, r := range valid {
			keys[r.cand.key()] = true
		}
		if len(keys) == 1 && valid[0].cand.label != nil {
			return st.fail(spec, Conflict, "same_label_different_values", valid[0].cand, inBand)
		}
		return st.fail(spec, Ambiguous, "several_plausible_readings", valid[0].cand, inBand)
	}

	chosen := valid[0]
	if chosen.cand.shared {
		return st.fail(spec, Ambiguous, "label_shared", chosen.cand, inBand)
	}

	checked, reason := verifyClaim(st.doc, spec, chosen.refs, chosen.value, st.values)
	if checked == nil {
		return st.fail(spec, Invalid, reason, chosen.cand, inBand)
	}

	steps := append([]string(nil), chosen.steps...)
	if len(distinct[0]) > 1 {
		steps = append(steps, "corroborated")
	}

	// withEvidence keeps what was read beside the reason it is held back.
	withEvidence := func(result *FieldResult) *FieldResult {
		result.Page, result.SourceText, result.Refs = intPtr(checked.page), strPtr(checked.text), chosen.refs
		result.Box, result.OCRConfidence = checked.box, checked.confidence
		return result
	}

	seen := st.lookAtShapes(spec, chosen)
	var looked any = chosen.value
	var confirmed map[int]bool
	if seen != nil {
		looked, confirmed = seen.resolution.Text, seen.confirmed
	}
	if pair := lookAlikeCharacters(spec, looked, confirmed); pair != "" {
		result := withEvidence(st.fail(spec, LowConfidence, "ambiguous_characters", chosen.cand, inBand))
		result.Steps = append(steps, "look_alike:"+pair)
		return result
	}
	if seen != nil && len(seen.resolution.Doubts) > 0 {
		return st.shapesHold(spec, checked, chosen, inBand, steps, "ambiguous_characters", seen)
	}

	hard := st.hardToRead(spec, checked, chosen)
	verdict, readings := st.checkByRereading(spec, checked, chosen, hard)
	switch {
	case verdict == "verified":
		steps, hard = append(steps, "verified_by_reread"), false
	case verdict == "disagree":
		result := withEvidence(st.fail(spec, LowConfidence, "readings_disagree", chosen.cand, inBand))
		for _, r := range readings {
			result.Candidates = append(result.Candidates, CandidateInfo{
				Page: checked.page, SourceText: r.text, MatchScore: 0, Value: ToJSON(spec, r.value), Reason: strPtr("reread"),
			})
		}
		return result
	case verdict == "inconclusive" && !hard:
		steps = append(steps, "reread_inconclusive")
	}
	if hard {
		return withEvidence(st.fail(spec, LowConfidence, "hard_to_read", chosen.cand, inBand))
	}

	value := chosen.value
	if seen != nil && len(seen.resolution.Replaced) > 0 {
		corrected, ok := st.corrected(spec, seen)
		if !ok {
			return st.shapesHold(spec, checked, chosen, inBand, steps, "glyph_disagrees", seen)
		}
		value = corrected
		for _, r := range seen.resolution.Replaced {
			steps = append(steps, "glyph_corrected:"+itoa(r.Index)+":"+r.Read+">"+r.To)
		}
	}

	return &FieldResult{
		Path: spec.Path, Status: Extracted, Value: value, Page: intPtr(checked.page),
		SourceText: strPtr(checked.text), Refs: chosen.refs, Box: checked.box,
		OCRConfidence: checked.confidence, MatchScore: floatPtr(pyRound(chosen.cand.score.Combined, 4)),
		Basis: strPtr(chosen.cand.score.Basis), Steps: steps, Required: spec.Required,
	}
}

type shapeReading struct {
	resolution ocr.Resolution
	// Positions the shapes settle.
	confirmed map[int]bool
}

// lookAtShapes asks only about a critical string that is exactly one word of an OCR'd page.
func (st *run) lookAtShapes(spec *FieldSpec, chosen reading) *shapeReading {
	text, ok := chosen.value.(string)
	if st.look == nil || spec.Type != "string" || !ok {
		return nil
	}
	if len(chosen.refs) != 1 || !isCritical(spec, chosen.value) {
		return nil
	}
	ref := chosen.refs[0]
	if st.doc.Method(ref.Page) == "native" {
		return nil
	}
	line := st.doc.Line(ref.Page, ref.Line)
	if line == nil {
		return nil
	}
	var words []DocWord
	for _, w := range line.Words {
		if w.Start < ref.End && w.End > ref.Start {
			words = append(words, w)
		}
	}
	if len(words) != 1 || words[0].Box == nil || words[0].Text != text || words[0].Confidence == nil {
		return nil // a text layer has no shapes to misread
	}
	found, err := st.look(ref.Page, *words[0].Box, words[0].Text)
	if err != nil {
		panic(stopRun{err})
	}
	if len(found) == 0 {
		return nil
	}
	st.stats["glyph_checked"]++
	return &shapeReading{resolution: ocr.Resolve(text, found), confirmed: confirmedPositions(found)}
}

// corrected is the value the shapes correct it to, unless not asked to apply it or the schema
// will not have it.
func (st *run) corrected(spec *FieldSpec, seen *shapeReading) (any, bool) {
	if st.engine.GlyphMode != "correct" {
		return nil, false
	}
	n, err := Normalize(spec, seen.resolution.Text, st.values)
	if err != nil {
		return nil, false
	}
	return n.Value, true
}

// shapesHold holds a value the shapes contradict.
func (st *run) shapesHold(spec *FieldSpec, ev *evidence, chosen reading, inBand []*candidate, steps []string, reason string, seen *shapeReading) *FieldResult {
	result := st.fail(spec, LowConfidence, reason, chosen.cand, inBand)
	result.Page, result.SourceText, result.Refs = intPtr(ev.page), strPtr(ev.text), chosen.refs
	result.Box, result.OCRConfidence = ev.box, ev.confidence
	for _, d := range seen.resolution.Doubts {
		steps = append(steps, "glyph_doubt:"+itoa(d.Index)+":"+d.Char)
	}
	result.Steps = steps

	read, _ := chosen.value.(string)
	for _, text := range alternativeTexts(read, seen.resolution, 4) {
		n, err := Normalize(spec, text, st.values)
		if err != nil {
			continue
		}
		result.Candidates = append(result.Candidates, CandidateInfo{
			Page: ev.page, SourceText: text, MatchScore: 0, Value: ToJSON(spec, n.Value), Reason: strPtr("glyph"),
		})
	}
	return result
}

type rereading struct {
	text  string
	value any
}

// minConfidence is the weakest word figure over the references, or nil when there is none.
func (st *run) minConfidence(refs []Ref) *float64 {
	var floor *float64
	for _, ref := range refs {
		if c := st.doc.MinConfidenceOf(ref); c != nil && (floor == nil || *c < *floor) {
			floor = c
		}
	}
	return floor
}

// checkByRereading reads the place again, once per language (or at two scales), and compares.
func (st *run) checkByRereading(spec *FieldSpec, ev *evidence, chosen reading, hard bool) (string, []rereading) {
	if st.reread == nil || ev.box == nil || ev.confidence == nil || st.doc.Method(ev.page) == "native" {
		return "skipped", nil
	}
	floor := st.minConfidence(chosen.refs)
	suspicious := isCritical(spec, chosen.value) && floor != nil && *floor < st.engine.VerifyBelow
	if !(hard || suspicious || st.engine.VerifyScope == "all") {
		return "skipped", nil
	}

	// The enlargement is capped, and two readings at the same scale would be one reading twice.
	first, second := min(2.0, st.engine.MaxVerifyScale), min(3.0, st.engine.MaxVerifyScale)
	type step struct {
		languages []string
		scale     float64
	}
	var plan []step
	if len(st.languages) > 1 {
		for _, language := range st.languages {
			plan = append(plan, step{[]string{language}, first})
		}
	} else {
		plan = []step{{st.languages, first}}
		if second > first {
			plan = append(plan, step{st.languages, second})
		}
	}

	var readings []rereading
	asked := 0
	for _, p := range plan {
		if st.stats["rereads"] >= st.engine.MaxRereads {
			break
		}
		st.tick()
		st.stats["rereads"]++
		asked++
		text, err := st.reread(ev.page, *ev.box, p.languages, p.scale)
		if err != nil {
			panic(stopRun{err})
		}
		if text == "" {
			continue
		}
		n, nerr := Normalize(spec, text, st.values)
		if nerr != nil {
			continue
		}
		readings = append(readings, rereading{text, n.Value})
	}

	if asked == 0 {
		return "skipped", nil // the budget is spent: the first reading decides
	}
	if len(readings) == 0 {
		st.stats["inconclusive"]++
		return "inconclusive", nil
	}
	for _, r := range readings {
		if !ValuesEqual(r.value, chosen.value) {
			st.stats["disagreed"]++
			return "disagree", readings
		}
	}
	st.stats["verified"]++
	return "verified", readings
}

func (st *run) hardToRead(spec *FieldSpec, ev *evidence, chosen reading) bool {
	if ev.confidence == nil {
		return false // a text layer has no recognition figures to be poor
	}
	if *ev.confidence < lowMean {
		return true
	}
	if !isCritical(spec, chosen.value) {
		return false
	}
	floor := st.minConfidence(chosen.refs)
	return floor != nil && *floor < lowMinCritical
}

// joined is the text of the references, a missing one counting as empty.
func (st *run) joined(refs []Ref) string {
	texts := make([]string, len(refs))
	for i, ref := range refs {
		texts[i], _ = st.doc.TextOf(ref)
	}
	return pyStrip(strings.Join(texts, " "))
}

func (st *run) fail(spec *FieldSpec, status, reason string, cand *candidate, inBand []*candidate) *FieldResult {
	result := &FieldResult{
		Path: spec.Path, Status: status, MatchScore: floatPtr(pyRound(cand.score.Combined, 4)), Required: spec.Required,
	}
	if reason != "" {
		result.Reason = strPtr(reason)
	}
	for _, each := range inBand {
		result.Candidates = append(result.Candidates, CandidateInfo{
			Page: each.refs[0].Page, SourceText: st.joined(each.refs), MatchScore: pyRound(each.rank, 4),
		})
	}
	if (status == Ambiguous || status == Conflict || status == Invalid) && len(cand.refs) > 0 {
		result.Page = intPtr(cand.refs[0].Page)
		result.SourceText = strPtr(st.joined(cand.refs))
		result.Refs = append([]Ref(nil), cand.refs...)
	}
	return result
}

// -- reading a candidate ----------------------------------------------------------------------

func (st *run) read(spec *FieldSpec, cand *candidate) reading {
	refs, text := append([]Ref(nil), cand.refs...), cand.text
	var steps []string

	if spec.Type == "string" && len(refs) == 1 && (len(cand.siblings) > 0 || labelAddsADate(spec, cand.label)) {
		carved, reason := st.carve(refs[0], text, cand.siblings)
		if reason != "" {
			return reading{cand: cand, reason: reason, refs: refs}
		}
		refs = []Ref{carved}
		text, _ = st.doc.TextOf(carved)
		steps = append(steps, "split_combined_value")
	}

	normalized, err := Normalize(spec, text, st.values)
	if err != nil {
		var rejected *ValueRejected
		if !errors.As(err, &rejected) {
			panic(stopRun{err})
		}
		return reading{cand: cand, reason: rejected.Reason, refs: refs}
	}

	if family(spec) == "date" && len(refs) == 1 {
		// The evidence is the value and nothing around it, found the way the value was read.
		var span [2]int
		var found bool
		if spec.Type == "datetime" {
			span, found = DateTimeSpan(spec, text, st.values)
		} else if hits := FindDates(text, DateOrderOf(spec, st.values)); len(hits) > 0 {
			span, found = [2]int{hits[0].Start, hits[0].End}, true
		}
		if found {
			base := refs[0]
			refs = []Ref{{Page: base.Page, Line: base.Line, Start: base.Start + span[0], End: base.Start + span[1]}}
		}
	}

	return reading{cand: cand, value: normalized.Value, steps: append(append([]string(nil), normalized.Steps...), steps...), refs: refs}
}

// -- candidates -------------------------------------------------------------------------------

func (st *run) rank(spec *FieldSpec, labelID int) rank {
	key := rankKey{spec.Path, labelID}
	if found, ok := st.ranks[key]; ok {
		return found
	}
	label := st.labels[labelID]
	score := st.matcher.Score(spec, label.Text)
	if score.Combined < Accept && st.matcher.Qualified(st.doc, label, spec) {
		score = NewScore(score.Lexical, score.Semantic, QualifiedScore, "section")
	}
	context := 0.0
	if parent := st.parents[spec.Path]; parent != nil && parent.Path != "" {
		context = st.matcher.Context(st.doc, label, parent)
	}
	found := rank{score, score.Combined + 0.5*context}
	if len(st.ranks) < MaxRemembered {
		st.ranks[key] = found
	}
	return found
}

// isALabel: what is a label for something is never a value for another label.
func (st *run) isALabel(ref Ref) bool {
	if segment := st.doc.SegmentAt(ref); segment != nil && st.doc.LabelsIn(segment) != nil {
		return true
	}
	text, _ := st.doc.TextOf(ref)
	return st.matcher.NamesAField(text)
}

func (st *run) candidates(spec *FieldSpec) []*candidate {
	var out []*candidate
	for id := range st.labels {
		st.tick()
		mine := st.rank(spec, id)
		if mine.score.Combined < Accept {
			continue
		}
		var same, different []*FieldSpec
		better := false
		for _, other := range st.leaves {
			if other.Path == spec.Path {
				continue
			}
			theirs := st.rank(other, id)
			if theirs.score.Combined < Accept {
				continue
			}
			if theirs.value > mine.value+RivalMargin {
				better = true // another field names this label clearly better
			}
			if abs(theirs.value-mine.value) <= RivalMargin {
				if family(other) == family(spec) {
					same = append(same, other)
				} else {
					different = append(different, other)
				}
			}
		}
		if better {
			continue
		}

		label := &st.labels[id]
		refs, relation := st.valuesFor(spec, *label)
		if len(refs) == 0 {
			continue
		}
		text := st.joined(refs)
		if text == "" {
			continue
		}
		out = append(out, &candidate{
			label: label, labelID: id, refs: refs, text: text, relation: relation,
			score: mine.score, rank: mine.value, shared: len(same) > 0, siblings: different,
		})
	}
	if f := family(spec); f == "date" || f == "number" {
		out = append(out, st.narrative(spec, out)...)
	}
	return out
}

func (st *run) valuesFor(spec *FieldSpec, label Label) ([]Ref, string) {
	var first []Ref
	var relation string
	if label.Kind == "colon" {
		first, relation = []Ref{*label.Inline}, "inline"
	} else {
		if right := st.doc.ValuesRight(label); len(right) > 0 && !st.isALabel(right[0]) {
			first, relation = right[:1], "right"
		} else {
			if below := st.doc.ValuesBelow(label); len(below) > 0 && !st.isALabel(below[0]) {
				first = below[:1]
			}
			relation = "below"
		}
	}
	if len(first) == 0 {
		return nil, ""
	}
	if spec.Type == "string" && spec.Pattern == nil {
		more := st.doc.ContinuationAfter(first[0], st.matcher.NamesAField)
		first = append(append([]Ref(nil), first...), more...)
	}
	return first, relation
}

// byPattern searches for every word the field's own pattern fits, when no label named it.
func (st *run) byPattern(spec *FieldSpec) []*candidate {
	score := NewScore(1.0, nil, patternScore, "pattern")
	var found []*candidate
	for _, line := range st.doc.Lines {
		st.tick()
		position := 0
		for _, word := range strings.Split(line.Text, " ") {
			start := position
			position += runeLen(word) + 1
			bare := strings.Trim(word, wordEdges)
			if bare == "" || !fitsPattern(spec, bare) {
				continue
			}
			begin := start + runeLen(word[:strings.Index(word, bare)])
			ref := Ref{Page: line.Page, Line: line.Index, Start: begin, End: begin + runeLen(bare)}
			found = append(found, &candidate{refs: []Ref{ref}, text: bare, relation: "pattern", score: score, rank: patternScore})
		}
	}
	return found
}

// narrative finds a date or number inside a sentence, with the field's words just before it.
func (st *run) narrative(spec *FieldSpec, existing []*candidate) []*candidate {
	var found []*candidate
	var taken []Ref
	for _, c := range existing {
		taken = append(taken, c.refs...)
	}
	phrasesOfSpec := Phrases(spec)
	asksForARate := false
	for _, phrase := range phrasesOfSpec {
		for _, token := range PhraseTokens(phrase) {
			if rateWords[token.Text] || sliceContainsString(token.Concepts, "persen") {
				asksForARate = true
			}
		}
	}

	for _, line := range st.doc.Lines {
		st.tick()
		text := []rune(line.Text)
		var spans [][2]int
		if family(spec) == "date" {
			for _, hit := range FindDates(line.Text, DateOrderOf(spec, st.values)) {
				spans = append(spans, [2]int{hit.Start, hit.End})
			}
		} else {
			spans = numberSpans(text)
		}

		for _, span := range spans {
			start, end := span[0], span[1]
			overlaps := false
			for _, r := range taken {
				if r.Page == line.Page && r.Line == line.Index && start < r.End && end > r.Start {
					overlaps = true
					break
				}
			}
			if overlaps {
				continue
			}
			if family(spec) == "number" && end < len(text) && text[end] == '%' && !asksForARate {
				continue // `Tax 11%`: 11 is what the tax is computed at, not the tax
			}
			words := pyFields(string(text[:start]))
			if len(words) > narrativeWindowWords {
				words = words[len(words)-narrativeWindowWords:]
			}
			window := strings.Join(words, " ")
			covered := false
			for _, phrase := range phrasesOfSpec {
				if Coverage(phrase, window) >= 0.99 {
					covered = true
					break
				}
			}
			if !covered {
				continue
			}
			found = append(found, &candidate{
				refs: []Ref{{Page: line.Page, Line: line.Index, Start: start, End: end}},
				text: string(text[start:end]), relation: "narrative",
				score: NewScore(1.0, nil, narrativeScore, "narrative"), rank: narrativeScore,
			})
		}
	}
	return found
}

// numberSpans is Python's `(?<![\w.,])[MINUS+]?\d[\d.,]*`, as rune offsets.
func numberSpans(text []rune) [][2]int {
	var spans [][2]int
	for i := 0; i < len(text); {
		if i > 0 && (isPyReWord(text[i-1]) || text[i-1] == '.' || text[i-1] == ',') {
			i++
			continue
		}
		j := i
		if text[j] == '+' || strings.ContainsRune(MinusSigns, text[j]) {
			j++
		}
		if j >= len(text) || !isPyReDigit(text[j]) {
			i++
			continue
		}
		for j++; j < len(text) && (isPyReDigit(text[j]) || text[j] == '.' || text[j] == ','); j++ {
		}
		spans = append(spans, [2]int{i, j})
		i = j
	}
	return spans
}

// -- derivation -------------------------------------------------------------------------------

func (st *run) derive(parent *FieldSpec, scalars map[string]*FieldResult) {
	var pending []*FieldSpec
	for _, c := range parent.Children {
		if c.IsScalar() && c.Derive != nil {
			pending = append(pending, c)
		}
	}
	done := map[string]bool{}

	var settle func(spec *FieldSpec)
	settle = func(spec *FieldSpec) {
		if done[spec.Name] {
			return
		}
		done[spec.Name] = true
		derive := spec.Derive
		for _, source := range derive.Sources {
			for _, c := range pending {
				if c.Name == source {
					settle(c)
					break
				}
			}
		}

		documented := scalars[spec.Name]
		resolved := true
		for _, name := range derive.Sources {
			if !Resolved[scalars[name].Status] {
				resolved = false
			}
		}
		if !resolved {
			if documented.Status == NotFound {
				documented.Reason = strPtr("dependency_unresolved")
			}
			return
		}
		values := map[string]any{}
		for _, name := range derive.Sources {
			values[name] = scalars[name].Value
		}
		replace := func(result *FieldResult) {
			scalars[spec.Name] = result
			st.put(spec.Path, result)
		}
		derived, err := computeDerivation(derive, spec, values, st.options.ReferenceDate)
		if err != nil {
			var rejected *ValueRejected
			if !errors.As(err, &rejected) {
				panic(stopRun{err})
			}
			if documented.Status == NotFound {
				replace(&FieldResult{Path: spec.Path, Status: Invalid, Reason: strPtr(rejected.Reason), Required: spec.Required})
			}
			return
		}

		switch documented.Status {
		case Extracted:
			if ValuesEqual(documented.Value, derived.value) {
				documented.Steps = append(documented.Steps, "agrees_with_derivation")
				return
			}
			written := CandidateInfo{Value: ToJSON(spec, documented.Value), Reason: strPtr("written_in_document")}
			if documented.Page != nil {
				written.Page = *documented.Page
			}
			if documented.SourceText != nil {
				written.SourceText = *documented.SourceText
			}
			if documented.MatchScore != nil {
				written.MatchScore = *documented.MatchScore
			}
			replace(&FieldResult{
				Path: spec.Path, Status: Conflict, Reason: strPtr("document_value_differs_from_derivation"),
				Page: documented.Page, SourceText: documented.SourceText, Refs: documented.Refs,
				SourceFields: derive.Sources, ReferenceDate: dateTimePtr(derived.referenceDate), Required: spec.Required,
				Candidates: []CandidateInfo{written, {Value: ToJSON(spec, derived.value), Reason: strPtr("derived")}},
			})
		case NotFound:
			paths := make([]string, len(derive.Sources))
			for i, name := range derive.Sources {
				paths[i] = joinPath(parent.Path, name)
			}
			replace(&FieldResult{
				Path: spec.Path, Status: Derived, Value: derived.value, Steps: derived.steps,
				SourceFields: paths, ReferenceDate: dateTimePtr(derived.referenceDate), Required: spec.Required,
			})
		}
	}
	for _, spec := range pending {
		settle(spec)
	}
}

// -- helpers ----------------------------------------------------------------------------------

func family(spec *FieldSpec) string {
	switch spec.Type {
	case "date", "datetime":
		return "date"
	case "integer", "number", "decimal":
		return "number"
	}
	return spec.Type
}

var anyDigitRE = regexp.MustCompile(`\p{Nd}`)

// isCritical: dates, numbers and identifiers, where one wrong character is a different fact.
func isCritical(spec *FieldSpec, value any) bool {
	switch spec.Type {
	case "date", "datetime", "integer", "number", "decimal":
		return true
	case "string":
		text, ok := value.(string)
		return ok && anyDigitRE.MatchString(text) && (!strings.Contains(pyStrip(text), " ") || spec.Pattern != nil)
	}
	return false
}

// Letters and the digit they are mistaken for. A Roman numeral is made of the first row.
var lookAlikes = []struct{ letters, digit string }{
	{"IVXLCDM", "1"}, {"Il", "1"}, {"O", "0"}, {"S", "5"}, {"B", "8"}, {"Z", "2"}, {"G", "6"},
}

func isTokenBreak(r rune) bool {
	return pyIsSpace(r) || strings.ContainsRune(`/\-_.,:;()[]`, r)
}

// lookAlikeCharacters finds a critical identifier with a letter beside the digit it resembles
// that the picture has not settled, and names the pair.
func lookAlikeCharacters(spec *FieldSpec, value any, confirmed map[int]bool) string {
	text, ok := value.(string)
	if spec.Type != "string" || !ok || !isCritical(spec, value) {
		return ""
	}
	runes := []rune(text)
	for start := 0; start < len(runes); {
		if isTokenBreak(runes[start]) {
			start++
			continue
		}
		end := start
		for end < len(runes) && !isTokenBreak(runes[end]) {
			end++
		}
		for _, pair := range lookAlikes {
			digit := []rune(pair.digit)[0]
			for i := start; i+1 < end; i++ {
				a, b := runes[i], runes[i+1]
				if !(strings.ContainsRune(pair.letters, a) && b == digit) && !(a == digit && strings.ContainsRune(pair.letters, b)) {
					continue
				}
				open, settled := 0, 0
				for _, p := range []int{i, i + 1} {
					if ocr.IsConfusable(runes[p]) {
						open++
						if confirmed[p] {
							settled++
						}
					}
				}
				if open > 0 && open == settled {
					continue // the picture shows which it is
				}
				return pair.letters[:1] + pair.digit
			}
		}
		start = end
	}
	return ""
}

// confirmedPositions are those whose character the picture pins to one kind.
func confirmedPositions(found []ocr.Evidence) map[int]bool {
	done := map[int]bool{}
	for _, item := range found {
		if len(item.Allows) == 0 {
			continue
		}
		digits, others, holdsRead := false, false, false
		for _, ch := range item.Allows {
			if unicode.IsDigit([]rune(ch)[0]) {
				digits = true
			} else {
				others = true
			}
			if ch == item.Char {
				holdsRead = true
			}
		}
		if digits != others && (len(item.Allows) == 1 || holdsRead) {
			done[item.Index] = true
		}
	}
	return done
}

// alternativeTexts is what the value would be under each character the picture allows.
func alternativeTexts(read string, resolution ocr.Resolution, limit int) []string {
	var texts []string
	for _, doubt := range resolution.Doubts {
		allows := append([]string(nil), doubt.Allows...)
		sort.Strings(allows)
		for _, ch := range allows {
			chars := []rune(read)
			chars[doubt.Index] = []rune(ch)[0]
			text := string(chars)
			if text != read && !sliceContainsString(texts, text) {
				texts = append(texts, text)
			}
		}
	}
	if len(resolution.Replaced) > 0 && resolution.Text != read {
		texts = append([]string{resolution.Text}, texts...)
	}
	if len(texts) > limit {
		texts = texts[:limit]
	}
	return texts
}

// identifies: is the pattern specific enough that a match is evidence of what the field is?
func identifies(spec *FieldSpec) bool {
	if strings.Contains(*spec.Pattern, "@") {
		return true
	}
	return spec.EnsureMatcher() == nil && spec.Matcher.MinWidth >= minIdentifyingWidth
}

func fitsPattern(spec *FieldSpec, word string) bool {
	if spec.EnsureMatcher() != nil {
		return false
	}
	ok, err := spec.Matcher.Fullmatch(word)
	return err == nil && ok
}

func sortFields(spec *FieldSpec, leaves, objects *[]*FieldSpec, parents map[string]*FieldSpec, tableFields *[]*FieldSpec) {
	for _, child := range spec.Children {
		parents[child.Path] = spec
		switch {
		case child.IsScalar():
			*leaves = append(*leaves, child)
		case child.Type == "object":
			*objects = append(*objects, child)
			sortFields(child, leaves, objects, parents, tableFields)
		case child.Item != nil:
			*tableFields = append(*tableFields, child)
			for _, c := range child.Item.Children {
				if c.IsScalar() {
					*tableFields = append(*tableFields, c)
				}
			}
		}
	}
}

// inferStyle is the notation the document's own amounts can only be in, if it agrees with itself.
func inferStyle(doc *DocumentModel) string {
	styles := map[string]bool{}
	for _, line := range doc.Lines {
		for style := range AmountNotations(line.Text) {
			styles[style] = true
		}
	}
	if len(styles) != 1 {
		return ""
	}
	for style := range styles {
		return style
	}
	return ""
}

// labelAddsADate: does the label ask for a date besides what the field is (`Tempat/Tgl Lahir`)?
func labelAddsADate(spec *FieldSpec, label *Label) bool {
	if label == nil || family(spec) == "date" {
		return false
	}
	for _, phrase := range Phrases(spec) {
		for _, token := range PhraseTokens(Remainder(label.Text, phrase)) {
			if sliceContainsString(token.Concepts, "tanggal") {
				return true
			}
		}
	}
	return false
}

// carve cuts the date out of `Bandung, 14 Mei 1990` for a place field, by where it stands.
func (st *run) carve(ref Ref, text string, siblings []*FieldSpec) (Ref, string) {
	order := st.values.DateOrder
	for _, s := range siblings {
		if family(s) == "date" {
			order = DateOrderOf(s, st.values)
			break
		}
	}
	spans := DateSpans(text, order)
	if len(spans) != 1 {
		return ref, ""
	}
	runes := []rune(text)
	before, after := string(runes[:spans[0][0]]), string(runes[spans[0][1]:])
	lead := runeLen(before) - runeLen(strings.TrimLeft(before, valueSeparators))
	keepBefore := strings.Trim(before, valueSeparators)
	keepAfter := strings.Trim(after, valueSeparators)
	if keepBefore != "" && keepAfter != "" {
		return Ref{}, "split_ambiguous"
	}
	if keepBefore == "" && keepAfter == "" {
		return Ref{}, "empty_after_split"
	}
	if keepBefore != "" {
		start := ref.Start + lead
		return Ref{Page: ref.Page, Line: ref.Line, Start: start, End: start + runeLen(keepBefore)}, ""
	}
	offset := spans[0][1] + runeLen(after) - runeLen(strings.TrimLeft(after, valueSeparators))
	return Ref{Page: ref.Page, Line: ref.Line, Start: ref.Start + offset, End: ref.Start + offset + runeLen(keepAfter)}, ""
}
