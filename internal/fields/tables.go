package fields

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Port of app/services/ocr/fields/tables.py: the rows of a table, records under a heading, and
// lists of plain values. A cell is assigned by where it sits, never by counting cells.

const (
	columnTolerance        = 0.02
	tableGapPitches        = 3.0
	wrapGapPitches         = 1.8
	maxCentreDistance      = 0.15
	spanSlack              = 0.5
	maxTitleWords          = 4
	maxHeaderWords         = 24
	misreadMinLength       = 3
	continuationSearchRows = 8
	sameColumnOverlap      = 0.3
	clashOverlap           = 0.5
	roundTie               = 0.02
	partialTitle           = 0.5
	maxWordsBetweenTitles  = 1
	fullTitleCover         = 0.9
	settleRows             = 12
	wordGap                = 0.02
	counterMinRows         = 3
	recordMinCells         = 3
	tightShare             = 0.8
	tightMinRecords        = 2
	wrapAlignment          = 0.02
	alignmentSlack         = 0.025
)

var tableScore = NewScore(1.0, nil, 1.0, "table")

var (
	// `(IDR)`, `(%)`, `[kg]`: a unit in brackets, which is not a title of its own.
	unitRE = regexp.MustCompile(`^[(\[][^()\[\]\s\x{a0}]{1,12}[)\]]$`)
	// A figure with a decimal part or digit groups, or a date: what a cell of data is.
	amountCellRE = regexp.MustCompile(`^(?:[-+]?\(?\p{Nd}{1,3}(?:[.,]\p{Nd}{3})+(?:[.,]\p{Nd}+)?\)?|[-+]?\p{Nd}+[.,]\p{Nd}+%?|\p{Nd}{1,2}[-/.]\p{Nd}{1,2}[-/.]\p{Nd}{2,4})$`)
	// `I. PEKERJAAN PERSIAPAN`, `B) Peralatan`: a numeral or a letter, a stop, and a name.
	sectionRE = regexp.MustCompile(`^(?:[IVXLC]{1,5}|[A-Z])[.)][\s\x{a0}]+([^\s\x{a0}].*)$`)
	// What a column that counts the records is headed with. A quantity is not.
	counterTitleRE = regexp.MustCompile(`(?i)^(?:no|nomor|nr|num|number|urut|ke|item|seq|sl|sr|s/n|#|[.\s\x{a0}])+$`)
	counterCellRE  = regexp.MustCompile(`^\p{Nd}{1,3}[.)]?$`)
	subTotalRE     = regexp.MustCompile(`sub[\s\x{a0}\-]+total`)
	asciiWordRE    = regexp.MustCompile(`[a-z]+`)
	alnumWordRE    = regexp.MustCompile(`[a-z0-9]+`)
	bulletRE       = regexp.MustCompile(`^[\s\x{a0}]*(?:[-•*·–]|\p{Nd}+[.)])[\s\x{a0}]+`)
	// `[x] Goods`, `[ ] Services`, `☑`, `☐`: a box, and whether it is ticked.
	tickBoxRE = regexp.MustCompile(`^[\s\x{a0}]*(?:\[[\s\x{a0}]*([^\]\s\x{a0}]?)[\s\x{a0}]*\]|([☐☑☒✓✔]))[\s\x{a0}]*`)
)

var totalFirst = wordSet("total subtotal jumlah grand")

var totalTail = wordSet("total bayar tagihan akhir harga amount due payment biaya sewa nilai " +
	"keseluruhan semua all items item barang gross net neto bruto sum balance saldo sub idr rp " +
	"usd liter liters litre litres qty quantity kg pcs unit units hours jam days hari orang pax " +
	"km meter ton")

func wordSet(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[w] = true
	}
	return out
}

type titleOption struct {
	score       float64
	length      int
	first, last int
	exact       bool // written exactly as the field's name or one of its aliases
}

type column struct {
	spec   *FieldSpec
	x0, x1 float64
	// joins: a header word no field asked about that shares its header cell with one title.
	joins *column
	title string
}

type table struct {
	page, row int
	columns   []*column
}

func (t *table) fields() map[string]bool {
	out := map[string]bool{}
	for _, c := range t.columns {
		if c.spec != nil {
			out[c.spec.Name] = true
		}
	}
	return out
}

type headerWord struct {
	segment *Segment
	word    DocWord
}

func (st *run) array(spec *FieldSpec) any {
	item := spec.Item
	if item == nil {
		return nil
	}
	if item.Type == "object" {
		return st.objectArray(spec)
	}
	if item.IsScalar() {
		return st.primitiveArray(spec)
	}
	return st.unavailable(spec, "unsupported_item_structure", NotFound)
}

func (st *run) unavailable(spec *FieldSpec, reason, status string) any {
	st.put(spec.Path, &FieldResult{Path: spec.Path, Status: status, Reason: strPtr(reason), Required: spec.Required})
	return nil
}

// -- headers ----------------------------------------------------------------------------------

func rowWords(row *Row) []headerWord {
	var pairs []headerWord
	for _, seg := range row.Segments {
		for _, w := range seg.Words {
			if w.Box != nil {
				pairs = append(pairs, headerWord{seg, w})
			}
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].word.Box.X < pairs[j].word.Box.X })
	return pairs
}

func (st *run) titleScore(spec *FieldSpec, text string) float64 {
	key := [2]string{spec.Path, Casefold(text)}
	score, ok := st.titleScores[key]
	if !ok {
		score = st.matcher.Score(spec, text).Combined
		st.titleScores[key] = score
	}
	return score
}

// withinOne: at most one letter changed, inserted or dropped.
func withinOne(a, b string) bool {
	if a == b {
		return true
	}
	short, long := []rune(a), []rune(b)
	if len(short) > len(long) {
		short, long = long, short
	}
	if len(long)-len(short) > 1 {
		return false
	}
	if len(short) == len(long) {
		diff := 0
		for i := range short {
			if short[i] != long[i] {
				diff++
			}
		}
		return diff <= 1
	}
	i := 0
	for i < len(short) && short[i] == long[i] {
		i++
	}
	return slices.Equal(short[i:], long[i+1:])
}

// couldBeMisread: a word one letter away from a word the field's name goes by (`Oty` for `Qty`).
func couldBeMisread(spec *FieldSpec, text string) bool {
	word := Casefold(text)
	if runeLen(word) < misreadMinLength {
		return false
	}
	wordsOf := func(name string) map[string]bool {
		out := map[string]bool{}
		for _, token := range PhraseTokens(strings.ReplaceAll(name, "_", " ")) {
			for w := range token.Words() {
				out[w] = true
			}
		}
		return out
	}
	names := wordsOf(spec.Name)
	// A page title that is only the parent's word is not a title of the nested field.
	own := wordsOf(spec.Path[strings.LastIndex(spec.Path, ".")+1:])
	if names[word] && !own[word] {
		return false
	}
	for w := range names {
		if runeLen(w) >= misreadMinLength && withinOne(w, word) {
			return true
		}
	}
	return false
}

func overlaps(a, b titleOption) bool { return a.first <= b.last && b.first <= a.last }

func exactRank(exact bool) int {
	if exact {
		return 1
	}
	return 0
}

// beaten: is there another field whose best title overlaps this one and is at least as good?
func beaten(name string, option titleOption, names []string, best map[string]titleOption) bool {
	for _, other := range names {
		p, ok := best[other]
		if !ok || other == name || !overlaps(option, p) {
			continue
		}
		mine, theirs := pyRound(option.score-roundTie, 2), pyRound(p.score, 2)
		if exactRank(p.exact) > exactRank(option.exact) || (p.exact == option.exact && theirs >= mine) {
			return true
		}
	}
	return false
}

func writtenAs(text string) string {
	return strings.Join(alnumWordRE.FindAllString(Casefold(text), -1), " ")
}

func joinWords(words []headerWord, first, last int) string {
	parts := make([]string, 0, last-first+1)
	for _, w := range words[first : last+1] {
		parts = append(parts, w.word.Text)
	}
	return strings.Join(parts, " ")
}

type run2 struct{ first, last int }

// assignHeader maps field name to the run of words that titles its column.
func (st *run) assignHeader(fields []*FieldSpec, words []headerWord) map[string]run2 {
	n := len(words)
	options := map[string][]titleOption{}
	for _, spec := range fields {
		written := map[string]bool{}
		for _, p := range Phrases(spec) {
			written[writtenAs(p)] = true
		}
		var found []titleOption
		for i := 0; i < n; i++ {
			for j := i; j < min(n, i+maxTitleWords); j++ {
				if words[i].segment != words[j].segment {
					break // a title never runs across a column gap
				}
				text := joinWords(words, i, j)
				if score := st.titleScore(spec, text); score >= Accept {
					found = append(found, titleOption{score, j - i, i, j, written[writtenAs(text)]})
				}
			}
		}
		options[spec.Name] = found
	}

	used, contested := map[int]bool{}, map[int]bool{}
	assigned := map[string]run2{}
	remaining := make([]string, len(fields))
	for i, f := range fields {
		remaining[i] = f.Name
	}
	touches := func(o titleOption, sets ...map[int]bool) bool {
		for k := o.first; k <= o.last; k++ {
			for _, s := range sets {
				if s[k] {
					return true
				}
			}
		}
		return false
	}
	mark := func(o titleOption, set map[int]bool) {
		for k := o.first; k <= o.last; k++ {
			set[k] = true
		}
	}
	// better is Python's max key (exact, score, length, -first).
	better := func(a, b titleOption) bool {
		if a.exact != b.exact {
			return a.exact
		}
		if a.score != b.score {
			return a.score > b.score
		}
		if a.length != b.length {
			return a.length > b.length
		}
		return a.first < b.first
	}

	for len(remaining) > 0 {
		best := map[string]titleOption{}
		var names []string
		for _, name := range remaining {
			var top titleOption
			found := false
			for _, o := range options[name] {
				if !touches(o, used, contested) && (!found || better(o, top)) {
					top, found = o, true
				}
			}
			if found {
				best[name] = top
				names = append(names, name)
			}
		}
		if len(best) == 0 {
			break
		}
		var ready []string
		for _, name := range names {
			if !beaten(name, best[name], names, best) {
				ready = append(ready, name)
			}
		}
		if len(ready) > 0 {
			sort.SliceStable(ready, func(i, j int) bool {
				a, b := best[ready[i]], best[ready[j]]
				if a.exact != b.exact {
					return a.exact
				}
				return a.score > b.score
			})
			for _, name := range ready {
				o := best[name]
				if touches(o, used) {
					continue
				}
				assigned[name] = run2{o.first, o.last}
				mark(o, used)
				remaining = slices.DeleteFunc(remaining, func(s string) bool { return s == name })
			}
		} else {
			for _, o := range best {
				mark(o, contested)
			}
		}
	}

	if len(assigned) > 0 {
		taken := map[int]bool{}
		for k := range used {
			taken[k] = true
		}
		for k := range contested {
			taken[k] = true
		}
		st.assignPartial(fields, words, assigned, taken)
	}

	if len(assigned) >= 2 {
		var left []*FieldSpec
		for _, f := range fields {
			if _, ok := assigned[f.Name]; !ok {
				left = append(left, f)
			}
		}
		var free []int
		for i := 0; i < n; i++ {
			if !used[i] && !contested[i] {
				free = append(free, i)
			}
		}
		near := map[string][]int{}
		for _, f := range left {
			var found []int
			for _, i := range free {
				if couldBeMisread(f, words[i].word.Text) {
					found = append(found, i)
				}
			}
			near[f.Name] = found
		}
		for _, spec := range left {
			candidates := near[spec.Name]
			rivals := false
			for _, o := range left {
				if o != spec && slices.ContainsFunc(candidates, func(i int) bool { return slices.Contains(near[o.Name], i) }) {
					rivals = true
				}
			}
			if len(candidates) == 1 && !rivals {
				assigned[spec.Name] = run2{candidates[0], candidates[0]}
				used[candidates[0]] = true
			}
		}
	}
	return assigned
}

// ownName is the field's own name: `dose` of the object `vaccine`.
func ownName(spec *FieldSpec) string {
	if strings.Contains(spec.Path, ".") {
		last := spec.Path[strings.LastIndex(spec.Path, ".")+1:]
		last, _, _ = strings.Cut(last, "[")
		return strings.ReplaceAll(last, "_", " ")
	}
	return strings.ReplaceAll(spec.Name, "_", " ")
}

type partialWant struct {
	holdsOwn int
	score    float64
	cell     run2
}

// atLeast is Python's `a[:2] >= b[:2]`.
func (a partialWant) atLeast(b partialWant) bool {
	return a.holdsOwn > b.holdsOwn || (a.holdsOwn == b.holdsOwn && a.score >= b.score)
}

// assignPartial gives titles that say a little more or less than a field's name, in a row that
// already has a plain title.
func (st *run) assignPartial(fields []*FieldSpec, words []headerWord, assigned map[string]run2, taken map[int]bool) {
	var cells []run2
	start := 0
	for index := 1; index <= len(words); index++ {
		if index == len(words) || words[index].segment != words[start].segment {
			cells = append(cells, run2{start, index - 1})
			start = index
		}
	}

	wants := map[string][]partialWant{}
	var names []string
	for _, spec := range fields {
		if _, ok := assigned[spec.Name]; ok {
			continue
		}
		own, whole := ownName(spec), strings.ReplaceAll(spec.Name, "_", " ")
		for _, cell := range cells {
			inUse := false
			for k := cell.first; k <= cell.last; k++ {
				inUse = inUse || taken[k]
			}
			if inUse {
				continue
			}
			text := joinWords(words, cell.first, cell.last)
			score := st.titleScore(spec, text)
			if score < partialTitle {
				continue
			}
			holdsOwn := CoveredBy(own, text)
			if holdsOwn || CoveredBy(text, whole) {
				if _, ok := wants[spec.Name]; !ok {
					names = append(names, spec.Name)
				}
				wants[spec.Name] = append(wants[spec.Name], partialWant{exactRank(holdsOwn), score, cell})
			}
		}
	}

	best := map[string]partialWant{}
	for _, name := range names {
		ranked := slices.Clone(wants[name])
		sort.SliceStable(ranked, func(i, j int) bool {
			if ranked[i].holdsOwn != ranked[j].holdsOwn {
				return ranked[i].holdsOwn > ranked[j].holdsOwn
			}
			return ranked[i].score > ranked[j].score
		})
		if len(ranked) > 1 && ranked[0].holdsOwn == ranked[1].holdsOwn && ranked[0].score == ranked[1].score {
			continue // two cells equally its own: neither
		}
		best[name] = ranked[0]
	}
	for _, name := range names {
		mine, ok := best[name]
		if !ok {
			continue
		}
		rivals := false
		for other, o := range best {
			if other != name && o.cell == mine.cell && o.atLeast(mine) {
				rivals = true
			}
		}
		if !rivals {
			assigned[name] = mine.cell
		}
	}
}

// sentenceBetweenTitles: two titles in one header cell with a phrase between them are a sentence.
func sentenceBetweenTitles(words []headerWord, assigned map[string]run2) bool {
	runs := make([]run2, 0, len(assigned))
	for _, r := range assigned {
		runs = append(runs, r)
	}
	sort.Slice(runs, func(i, j int) bool {
		return runs[i].first < runs[j].first || (runs[i].first == runs[j].first && runs[i].last < runs[j].last)
	})
	for i := 0; i+1 < len(runs); i++ {
		last, first := runs[i].last, runs[i+1].first
		if words[last].segment == words[first].segment && first-last-1 > maxWordsBetweenTitles {
			return true
		}
	}
	return false
}

// headerOf reads the row as the header of a table of fields, or nil. With sentences, a run of
// words that only has two titles in it still reads as one; it never starts a table.
func (st *run) headerOf(row *Row, fields []*FieldSpec, sentences bool) *table {
	words := rowWords(row)
	if len(words) < 2 || len(words) > maxHeaderWords {
		return nil
	}
	for _, seg := range row.Segments {
		if amountCellRE.MatchString(pyStrip(seg.Text)) {
			return nil // `Total Liters  284.79`: titles do not have amounts
		}
	}
	assigned := st.assignHeader(fields, words)
	if len(assigned) < min(2, len(fields)) {
		return nil
	}
	if !sentences && sentenceBetweenTitles(words, assigned) {
		return nil
	}

	type titled struct {
		spec *FieldSpec
		last int
	}
	byFirst := map[int]titled{}
	for _, f := range fields {
		if r, ok := assigned[f.Name]; ok {
			if _, dup := byFirst[r.first]; !dup {
				byFirst[r.first] = titled{f, r.last}
			}
		}
	}
	isTitle := func(i int) bool { _, ok := byFirst[i]; return ok }
	columnOf := func(first, last int, spec *FieldSpec) *column {
		c := &column{spec: spec, x0: math.Inf(1), x1: math.Inf(-1), title: joinWords(words, first, last)}
		for _, w := range words[first : last+1] {
			c.x0 = min(c.x0, w.word.Box.X)
			c.x1 = max(c.x1, w.word.Box.X+w.word.Box.Width)
		}
		return c
	}

	var columns []*column
	var ends []int
	var leading *column // words preceding a title in its header cell, waiting to be tied to it
	for index := 0; index < len(words); {
		if t, ok := byFirst[index]; ok {
			last := t.last
			// `Amount (IDR)`: a unit straight after a title is part of the title.
			for last+1 < len(words) && !isTitle(last+1) && words[last+1].segment == words[last].segment &&
				unitRE.MatchString(words[last+1].word.Text) {
				last++
			}
			title := columnOf(index, last, t.spec)
			if leading != nil {
				leading.joins, leading = title, nil
			}
			columns = append(columns, title)
			ends = append(ends, last)
			index = last + 1
			continue
		}
		first, last := index, index
		for last+1 < len(words) && !isTitle(last+1) && words[last+1].segment == words[index].segment {
			last++
		}
		index = last + 1

		// Words that share a cell with exactly one title may be part of its column.
		inCell := words[first].segment
		var after *column
		if len(columns) > 0 && columns[len(columns)-1].spec != nil && ends[len(ends)-1] == first-1 &&
			words[first-1].segment == inCell {
			after = columns[len(columns)-1]
		}
		before := index < len(words) && isTitle(index) && words[index].segment == inCell
		extra := columnOf(first, last, nil)
		if after != nil && !before {
			extra.joins = after
		} else if before && after == nil {
			leading = extra
		}
		columns = append(columns, extra)
		ends = append(ends, last)
	}
	return &table{page: row.Page, row: row.Index, columns: columns}
}

// settleColumns decides from the rows below which header words are columns of their own.
func (st *run) settleColumns(t *table) {
	var extras []*column
	for _, c := range t.columns {
		if c.joins != nil {
			extras = append(extras, c)
		}
	}
	if len(extras) == 0 {
		return
	}
	rows := st.doc.Rows(t.page)
	from := min(t.row+1, len(rows))
	rows = rows[from:min(from+settleRows, len(rows))]
	for _, extra := range extras {
		owner := extra.joins
		if owner == nil || splitProved(extra, owner, rows) {
			continue
		}
		owner.x0, owner.x1 = min(owner.x0, extra.x0), max(owner.x1, extra.x1)
		if i := slices.Index(t.columns, extra); i >= 0 {
			t.columns = slices.Delete(t.columns, i, i+1)
		}
	}
}

// splitProved: is there a row with one separate cell under a and another under b?
func splitProved(a, b *column, rows []*Row) bool {
	low := min(a.x0, b.x0) - columnTolerance
	high := max(a.x1, b.x1) + columnTolerance
	for _, row := range rows {
		under := map[*column]bool{}
		for _, seg := range row.Segments {
			if seg.Box != nil && seg.Box.X+seg.Box.Width >= low && seg.Box.X <= high {
				under[columnFor(*seg.Box, []*column{a, b})] = true
			}
		}
		if len(under) == 2 {
			return true
		}
	}
	return false
}

// coverageOf is how much of the column's title the box covers.
func coverageOf(box Box, c *column) float64 {
	width := max(c.x1-c.x0, 1e-6)
	left := max(box.X, c.x0-columnTolerance)
	right := min(box.X+box.Width, c.x1+columnTolerance)
	return max(0.0, right-left) / width
}

// columnFor is the column a cell sits in: the one its title is most covered by, then the closest edge.
func columnFor(box Box, columns []*column) *column {
	s0, s1 := box.X, box.X+box.Width
	var best *column
	var bestCover, bestEdge float64
	for _, c := range columns {
		cover := coverageOf(box, c)
		if cover <= 0 {
			continue
		}
		rounded := pyRound(min(cover, 1.0), 3)
		edge := -min(abs(s0-c.x0), abs(s1-c.x1))
		if best == nil || rounded > bestCover || (rounded == bestCover && edge > bestEdge) {
			best, bestCover, bestEdge = c, rounded, edge
		}
	}
	if best != nil {
		return best
	}
	centre := (s0 + s1) / 2
	var nearest *column
	var distance float64
	for _, c := range columns {
		d := abs(centre - (c.x0+c.x1)/2)
		if nearest == nil || d < distance {
			nearest, distance = c, d
		}
	}
	if nearest == nil || distance > maxCentreDistance {
		return nil
	}
	return nearest
}

func (st *run) isOutsideLabel(seg *Segment) bool {
	return st.matcher.NamesAField(seg.Text) || st.doc.LabelsIn(seg) != nil
}

func titleOverlap(a, b *column) float64 {
	shared := min(a.x1, b.x1) - max(a.x0, b.x0)
	return max(0.0, shared) / max(min(a.x1-a.x0, b.x1-b.x0), 1e-6)
}

// sameTable: the shared fields sit in the same columns and no field clashes with another.
func sameTable(a, b *table) bool {
	left, right := map[string]*column{}, map[string]*column{}
	for _, c := range a.columns {
		if c.spec != nil {
			left[c.spec.Name] = c
		}
	}
	for _, c := range b.columns {
		if c.spec != nil {
			right[c.spec.Name] = c
		}
	}
	common := 0
	for name, l := range left {
		if r, ok := right[name]; ok {
			common++
			if titleOverlap(l, r) < sameColumnOverlap {
				return false
			}
		}
	}
	if common == 0 {
		return false
	}
	for name, l := range left {
		for other, r := range right {
			if name != other && titleOverlap(l, r) >= clashOverlap {
				return false
			}
		}
	}
	return true
}

// findTable returns the table, or several=true when different tables fit.
func (st *run) findTable(spec *FieldSpec) (result *table, several bool) {
	fields := leavesOf(spec.Item)
	var found []*table
	for _, page := range st.doc.PageNumbers() {
		lastHeader := -2
		for _, row := range st.doc.Rows(page) {
			st.tick()
			t := st.headerOf(row, fields, false)
			if t == nil {
				continue
			}
			if row.Index == lastHeader+1 {
				lastHeader = row.Index // the second line of a header of two
				continue
			}
			lastHeader = row.Index
			found = append(found, t)
		}
	}
	if len(found) == 0 {
		return nil, false
	}
	first := found[0]
	fullest := first
	kept := map[*table]bool{}
	for _, t := range found {
		if t == first || sameTable(first, t) {
			kept[t] = true
			if len(t.fields()) > len(fullest.fields()) {
				fullest = t
			}
		}
	}
	for _, t := range found {
		if !kept[t] && len(t.fields()) >= 2 {
			return nil, true
		}
	}
	return &table{page: first.page, row: first.row, columns: fullest.columns}, false
}

// isASection: the heading of a group of rows, not a row.
func isASection(row *Row) bool {
	if len(row.Segments) != 1 {
		return false
	}
	match := sectionRE.FindStringSubmatch(pyStrip(row.Segments[0].Text))
	if match == nil {
		return false
	}
	name := match[1]
	letters := 0
	for _, r := range name {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	return name == strings.ToUpper(name) && letters >= 3
}

// isANote: one run of words wider than a cell, with no figure and nothing beside it.
func isANote(row *Row, t *table) bool {
	if len(row.Segments) != 1 || row.Segments[0].Box == nil {
		return false
	}
	segment := row.Segments[0]
	spanned := 0
	for _, c := range t.columns {
		if coverageOf(*segment.Box, c) >= fullTitleCover {
			spanned++
		}
	}
	return spanned >= 2 && !strings.ContainsFunc(segment.Text, unicode.IsDigit)
}

type placedRef struct {
	column int
	ref    Ref
}

// assignCells splits the row cell by cell, each with the position of its column.
func assignCells(row *Row, t *table) []placedRef {
	var out []placedRef
	put := func(c *column, ref Ref) {
		if c != nil {
			out = append(out, placedRef{slices.Index(t.columns, c), ref})
		}
	}
	for _, seg := range row.Segments {
		if seg.Box == nil {
			continue
		}
		spanned := 0
		for _, c := range t.columns {
			if coverageOf(*seg.Box, c) >= fullTitleCover {
				spanned++
			}
		}
		if spanned < 2 {
			put(columnFor(*seg.Box, t.columns), seg.Ref())
			continue
		}
		type wordRun struct {
			column  *column
			members []DocWord
		}
		var runs []*wordRun
		for _, word := range seg.Words {
			var c *column
			if word.Box != nil {
				c = columnFor(*word.Box, t.columns)
			}
			if len(runs) > 0 && continuesTheCell(word, runs[len(runs)-1].members, t) {
				c = runs[len(runs)-1].column
			}
			if len(runs) > 0 && runs[len(runs)-1].column == c {
				runs[len(runs)-1].members = append(runs[len(runs)-1].members, word)
			} else {
				runs = append(runs, &wordRun{c, []DocWord{word}})
			}
		}
		for _, r := range runs {
			put(r.column, Ref{Page: seg.Page, Line: seg.Line, Start: r.members[0].Start, End: r.members[len(r.members)-1].End})
		}
	}
	return out
}

// continuesTheCell: a word no title lies over, one ordinary space after a cell, is more of it.
func continuesTheCell(word DocWord, run []DocWord, t *table) bool {
	if word.Box == nil {
		return false
	}
	for _, c := range t.columns {
		if coverageOf(*word.Box, c) > 0 {
			return false
		}
	}
	last := run[len(run)-1]
	return last.Box != nil && word.Box.X-(last.Box.X+last.Box.Width) <= wordGap
}

func cellsOf(assigned []placedRef, t *table) map[string][]Ref {
	cells := map[string][]Ref{}
	for _, p := range assigned {
		if spec := t.columns[p.column].spec; spec != nil {
			cells[spec.Name] = append(cells[spec.Name], p.ref)
		}
	}
	return cells
}

func byColumn(assigned []placedRef) map[int][]Ref {
	out := map[int][]Ref{}
	for _, p := range assigned {
		out[p.column] = append(out[p.column], p.ref)
	}
	return out
}

// -- rows and records -------------------------------------------------------------------------

type tableLine struct {
	cells    map[string][]Ref
	byColumn map[int][]Ref
	near     bool // close enough under the line before it to be its wrapped end
	onlyText bool
	page     int
	top      float64
	bottom   float64
}

func (l *tableLine) center() float64 { return (l.top + l.bottom) / 2 }

type lineSpan struct {
	page        int
	top, bottom float64
}

type record struct {
	cells map[string][]Ref
	lines []lineSpan
}

type proof struct {
	table   string
	record  int
	lines   []lineSpan
	columns map[string]*column
}

func (st *run) tableRows(spec *FieldSpec, t *table) []*record {
	fields := leavesOf(spec.Item)
	stringFields := map[string]bool{}
	titledFields := t.fields()
	typed := false
	for _, f := range fields {
		if f.Type == "string" {
			stringFields[f.Name] = true
		} else if titledFields[f.Name] {
			typed = true
		}
	}
	var lines []*tableLine
	lastCenter := map[int]float64{}
	closed := false
	titleWords := map[string]bool{}
	for _, c := range t.columns {
		for _, w := range asciiWordRE.FindAllString(Casefold(c.title), -1) {
			titleWords[w] = true
		}
	}

	for _, page := range st.doc.PageNumbers() {
		if page < t.page {
			continue
		}
		rows := st.doc.Rows(page)
		pitch := st.doc.Pitch(page)
		start := 0
		if page == t.page {
			start = t.row + 1
		} else {
			// A page that carries the table on: find where the header or the columns begin again.
			first := -1
			for index, row := range rows[:min(len(rows), continuationSearchRows)] {
				if st.headerOf(row, fields, true) != nil {
					first = index + 1
					break
				}
				if st.readsAsTheTable(row, t, fields, lines) {
					first = index
					break
				}
			}
			if first < 0 {
				break
			}
			start = first
		}

		for _, row := range rows[min(start, len(rows)):] {
			st.tick()
			if st.headerOf(row, fields, true) != nil {
				continue
			}
			seen, hasSeen := lastCenter[page]
			if hasSeen && row.Center()-seen > tableGapPitches*pitch {
				closed = true
			}
			if closed || isATotal(row, titleWords) || slices.ContainsFunc(row.Segments, st.isOutsideLabel) {
				closed = true
				break
			}
			if isANote(row, t) || isASection(row) {
				continue
			}
			assigned := assignCells(row, t)
			cells := cellsOf(assigned, t)
			if len(cells) == 0 && len(assigned) == 0 {
				continue
			}
			if len(cells) == 0 {
				// Only columns nothing asked about: not a record, but the counter has to see it.
				lines = append(lines, &tableLine{cells: map[string][]Ref{}, byColumn: byColumn(assigned),
					onlyText: true, page: page, top: row.Top, bottom: row.Bottom})
				lastCenter[page] = row.Center()
				continue
			}
			onlyText := true
			for name := range cells {
				onlyText = onlyText && stringFields[name]
			}
			lines = append(lines, &tableLine{cells: cells, byColumn: byColumn(assigned),
				near: hasSeen && row.Center()-seen <= wrapGapPitches*pitch, onlyText: onlyText,
				page: page, top: row.Top, bottom: row.Bottom})
			lastCenter[page] = row.Center()
		}
		if closed {
			break
		}
	}

	headerAt := st.doc.Rows(t.page)[t.row].Center()
	lines = st.withoutTheHeaderTail(lines, t, headerAt)
	return st.records(lines, t, typed)
}

// lineGaps is how far each line stands below the one before it.
func lineGaps(lines []*tableLine, headerAt *float64, headerPage int) []float64 {
	gaps := make([]float64, len(lines))
	for i, line := range lines {
		switch {
		case i == 0 && headerAt != nil && line.page == headerPage:
			gaps[i] = line.center() - *headerAt
		case i > 0 && lines[i-1].page == line.page:
			gaps[i] = line.center() - lines[i-1].center()
		default:
			gaps[i] = math.Inf(1)
		}
	}
	return gaps
}

// recordLimit is the share of a record's usual spacing, or false with too few records to say.
func recordLimit(lines []*tableLine, gaps []float64) (float64, bool) {
	var records []float64
	for i, line := range lines {
		if len(line.cells) >= recordMinCells && !math.IsInf(gaps[i], 1) {
			records = append(records, gaps[i])
		}
	}
	if len(records) < tightMinRecords {
		return 0, false
	}
	return tightShare * pyMedian(records), true
}

// tightLimit: in a table that wraps tighter than it separates rows, how close a wrap stands.
func tightLimit(lines []*tableLine, gaps []float64) (float64, bool) {
	limit, ok := recordLimit(lines, gaps)
	if !ok {
		return 0, false
	}
	for i, line := range lines {
		if len(line.cells) < recordMinCells && gaps[i] < limit {
			return limit, true
		}
	}
	return 0, false
}

// withoutTheHeaderTail drops the second line of a two line header.
func (st *run) withoutTheHeaderTail(lines []*tableLine, t *table, headerAt float64) []*tableLine {
	if len(lines) == 0 {
		return lines
	}
	gaps := lineGaps(lines, &headerAt, t.page)
	limit, ok := recordLimit(lines[1:], gaps[1:])
	if !ok {
		return lines
	}
	kept := 0
	for kept < len(lines) && lines[kept].page == t.page && gaps[kept] < limit {
		digits := false
		for _, refs := range lines[kept].byColumn {
			for _, ref := range refs {
				text, _ := st.doc.TextOf(ref)
				digits = digits || strings.ContainsFunc(strings.ReplaceAll(text, "(", ""), unicode.IsDigit)
			}
		}
		if digits {
			break
		}
		kept++
	}
	return lines[kept:]
}

type counter struct {
	position int
	lead     string // the leftmost field every numbered record has a cell in, or ""
}

// counterColumn is the column that numbers the records, if the page has one and it counts.
func (st *run) counterColumn(lines []*tableLine, t *table) *counter {
	for position, c := range t.columns {
		if c.title == "" || !counterTitleRE.MatchString(pyStrip(c.title)) {
			continue
		}
		var numbers []int
		var numbered []*tableLine
		for _, line := range lines {
			refs := line.byColumn[position]
			if len(refs) == 0 {
				continue
			}
			text := st.joined(refs)
			if !counterCellRE.MatchString(text) {
				numbers = nil
				break
			}
			numbers = append(numbers, parseRunesInt([]rune(strings.TrimRight(text, ".)"))))
			numbered = append(numbered, line)
		}
		rising := true
		for i := 0; i+1 < len(numbers); i++ {
			rising = rising && numbers[i+1] > numbers[i]
		}
		if len(numbers) >= counterMinRows && rising {
			lead := ""
			for _, col := range t.columns {
				if col.spec == nil {
					continue
				}
				everywhere := true
				for _, line := range numbered {
					_, ok := line.cells[col.spec.Name]
					everywhere = everywhere && ok
				}
				if everywhere {
					lead = col.spec.Name
					break
				}
			}
			return &counter{position, lead}
		}
	}
	return nil
}

// records groups lines: a numbered line starts one, an unnumbered text line ends the one above.
func (st *run) records(lines []*tableLine, t *table, typed bool) []*record {
	count := st.counterColumn(lines, t)
	gaps := lineGaps(lines, nil, 0)
	tight, isTight := tightLimit(lines, gaps)
	var records []*record

	for i, line := range lines {
		if len(line.cells) == 0 {
			continue
		}
		continues := false
		if count != nil {
			numbered := len(line.byColumn[count.position]) > 0
			_, hasLead := line.cells[count.lead]
			hasTheKey := hasLead && len(line.cells) >= 2
			continues = len(records) > 0 && line.onlyText && !numbered && !hasTheKey
		} else {
			near := line.near
			if isTight {
				near = gaps[i] <= tight
			}
			continues = len(records) > 0 && near && line.onlyText &&
				st.continuesRecord(line.cells, records[len(records)-1].cells, typed)
		}
		stand := lineSpan{line.page, line.top, line.bottom}
		if continues {
			last := records[len(records)-1]
			for name, refs := range line.cells {
				last.cells[name] = append(last.cells[name], refs...)
			}
			last.lines = append(last.lines, stand)
		} else {
			cells := map[string][]Ref{}
			for name, refs := range line.cells {
				cells[name] = refs
			}
			records = append(records, &record{cells, []lineSpan{stand}})
		}
	}
	return records
}

// continuesRecord: is this line of text the wrapped end of the record above it?
func (st *run) continuesRecord(cells, above map[string][]Ref, typed bool) bool {
	if len(cells) >= recordMinCells {
		return false
	}
	if len(cells) == 1 {
		for _, refs := range cells {
			if text, _ := st.doc.TextOf(refs[0]); text != "" && isPyLower([]rune(text)[0]) {
				return true
			}
		}
	}
	if !typed || len(cells) >= len(above) {
		return false
	}
	for name, refs := range cells {
		before := above[name]
		if len(before) == 0 {
			return false
		}
		here, there := st.doc.BoxOf(refs[0]), st.doc.BoxOf(before[0])
		if here == nil || there == nil || abs(here.X-there.X) > wrapAlignment {
			return false
		}
	}
	return true
}

func isPyLower(r rune) bool { return unicode.IsLower(r) }

func strPtr(s string) *string     { return &s }
func intPtr(n int) *int           { return &n }
func floatPtr(f float64) *float64 { return &f }
func itoa(n int) string           { return strconv.Itoa(n) }
func runeLen(s string) int        { return utf8.RuneCountInString(s) }
func abs(f float64) float64       { return math.Abs(f) }

func dateTimePtr(d *Date) *time.Time {
	if d == nil {
		return nil
	}
	t := time.Date(d.Year, time.Month(d.Month), d.Day, 0, 0, 0, 0, time.UTC)
	return &t
}

// isATotal: a total ends the table whether or not the schema has a field for it.
func isATotal(row *Row, titles map[string]bool) bool {
	for _, segment := range row.Segments[:min(2, len(row.Segments))] {
		written := subTotalRE.ReplaceAllString(Casefold(segment.Text), "subtotal")
		words := asciiWordRE.FindAllString(written, -1)
		if len(words) == 0 || !totalFirst[words[0]] {
			continue
		}
		onlyTotalWords := true
		for _, w := range words[1:] {
			onlyTotalWords = onlyTotalWords && (totalTail[w] || titles[w])
		}
		if strings.HasSuffix(pyStrip(segment.Text), ":") || onlyTotalWords {
			return true
		}
	}
	return false
}

// readsAsTheTable: on a page with no header, does this row read as a row of the table?
func (st *run) readsAsTheTable(row *Row, t *table, fields []*FieldSpec, lines []*tableLine) bool {
	hits := 0
	for _, seg := range row.Segments {
		if seg.Box != nil && columnFor(*seg.Box, t.columns) != nil {
			hits++
		}
	}
	if hits < 2 {
		return false
	}
	byName := map[string]*FieldSpec{}
	for _, f := range fields {
		byName[f.Name] = f
	}
	for _, p := range assignCells(row, t) {
		var field *FieldSpec
		if spec := t.columns[p.column].spec; spec != nil {
			field = byName[spec.Name]
		}
		if field == nil || field.Type == "string" {
			continue
		}
		text, _ := st.doc.TextOf(p.ref)
		if IsPlaceholder(text) {
			continue
		}
		if _, err := Normalize(field, text, st.values); err != nil {
			return false
		}
		if !st.standsWhereItStood(p.ref, p.column, lines) {
			return false
		}
	}
	return true
}

func (st *run) standsWhereItStood(ref Ref, position int, lines []*tableLine) bool {
	box := st.doc.BoxOf(ref)
	if box == nil {
		return true
	}
	seen := false
	for _, line := range lines {
		for _, other := range line.byColumn[position] {
			b := st.doc.BoxOf(other)
			if b == nil {
				continue
			}
			seen = true
			if abs(box.X-b.X) <= alignmentSlack || abs(box.X+box.Width-(b.X+b.Width)) <= alignmentSlack {
				return true
			}
		}
	}
	return !seen // nothing to compare with: the column has had no figure yet
}

// -- filling records --------------------------------------------------------------------------

// leavesOf is the scalar fields of an item, nested objects flattened as `parent_child`.
func leavesOf(item *FieldSpec) []*FieldSpec {
	var walk func(parent *FieldSpec, prefix string) []*FieldSpec
	walk = func(parent *FieldSpec, prefix string) []*FieldSpec {
		var found []*FieldSpec
		for _, child := range parent.Children {
			if child.IsScalar() {
				if prefix != "" {
					renamed := *child
					renamed.Name = prefix + child.Name
					found = append(found, &renamed)
				} else {
					found = append(found, child)
				}
			} else if child.Type == "object" {
				found = append(found, walk(child, prefix+child.Name+"_")...)
			}
		}
		return found
	}
	leaves := walk(item, "")
	names := map[string]bool{}
	for _, leaf := range leaves {
		names[leaf.Name] = true
	}
	if len(names) == len(leaves) {
		return leaves
	}
	var direct []*FieldSpec
	for _, c := range item.Children {
		if c.IsScalar() {
			direct = append(direct, c)
		}
	}
	return direct
}

func repath(spec *FieldSpec, path string) *FieldSpec {
	out := *spec
	out.Path = path
	out.Children = make([]*FieldSpec, len(spec.Children))
	for i, c := range spec.Children {
		out.Children[i] = repath(c, path+"."+c.Name)
	}
	return &out
}

type rowContext struct {
	cells  map[string][]Ref
	titled map[string]bool // nil for records under a heading
	proof  *proof
	absent string // why a field with no cell has none
}

func (st *run) fillRow(spec *FieldSpec, index int, row rowContext) *Object {
	st.tick()
	return st.fillFields(repath(spec.Item, spec.Path+"["+itoa(index)+"]"), "", row)
}

func (st *run) fillFields(parent *FieldSpec, prefix string, row rowContext) *Object {
	scalars := map[string]*FieldResult{}
	nested := map[string]any{}

	hasPrefix := func(sets []map[string]bool, key string) bool {
		for _, set := range sets {
			for name := range set {
				if strings.HasPrefix(name, key) {
					return true
				}
			}
		}
		return false
	}
	flattened := map[string]bool{}
	for name := range row.titled {
		flattened[name] = true
	}
	for name := range row.cells {
		flattened[name] = true
	}

	for _, child := range parent.Children {
		key := prefix + child.Name
		if child.Type == "object" {
			wanted := map[string]bool{}
			for _, leaf := range leavesOf(child) {
				wanted[key+"_"+leaf.Name] = true
			}
			if hasPrefix([]map[string]bool{flattened, wanted}, key+"_") {
				nested[child.Name] = st.fillFields(child, key+"_", row)
				continue
			}
		}
		if !child.IsScalar() {
			st.put(child.Path, &FieldResult{Path: child.Path, Status: NotFound, Reason: strPtr("unsupported_item_structure")})
			nested[child.Name] = nil
			continue
		}
		var result *FieldResult
		refs, present := row.cells[key]
		if !present {
			reason := row.absent
			if row.titled != nil && !row.titled[key] {
				reason = "column_not_found" // no title for this field, not that its cell is blank
			}
			result = &FieldResult{Path: child.Path, Status: NotFound, Reason: strPtr(reason), Required: child.Required}
		} else {
			text := st.joined(refs)
			var problem string
			if row.proof != nil && !IsPlaceholder(text) {
				problem = st.unproven(refs, row.proof.columns[key], row.proof)
			}
			switch {
			case IsPlaceholder(text):
				result = &FieldResult{Path: child.Path, Status: NotFound, Reason: strPtr("placeholder"), Required: child.Required}
			case problem != "":
				// On the page, but not shown to be this record's: a person is asked.
				result = &FieldResult{Path: child.Path, Status: Ambiguous, Reason: strPtr(problem), Page: intPtr(refs[0].Page),
					SourceText: strPtr(text), Refs: slices.Clone(refs), Required: child.Required}
			default:
				if row.proof != nil {
					st.provenance[child.Path] = Provenance{row.proof.table, row.proof.record, key, refs[0].Page, slices.Clone(refs)}
				}
				result = st.decide(child, []*candidate{{refs: refs, text: text, relation: "cell", score: tableScore, rank: 1.0}})
			}
		}
		scalars[child.Name] = result
		st.put(child.Path, result)
	}

	st.derive(parent, scalars)

	out := newObject()
	for _, c := range parent.Children {
		if value, ok := nested[c.Name]; ok {
			out.set(c.Name, value)
		} else if result, ok := scalars[c.Name]; ok {
			out.set(c.Name, ToJSON(c, result.Value))
		} else {
			out.set(c.Name, nil)
		}
	}
	return out
}

// unproven says why a cell cannot be shown to belong to its record and column, or "".
func (st *run) unproven(refs []Ref, col *column, p *proof) string {
	slack := spanSlack * st.doc.TextHeight(refs[0].Page)
	for _, ref := range refs {
		box := st.doc.BoxOf(ref)
		if box == nil {
			return "cell_evidence_missing"
		}
		level := st.doc.LevelOf(ref.Page, *box)
		inside := false
		for _, line := range p.lines {
			if line.page == ref.Page && line.top-slack <= level && level <= line.bottom+slack {
				inside = true
				break
			}
		}
		if !inside {
			return "cell_outside_its_record"
		}
		if col != nil && coverageOf(*box, col) <= 0 {
			if abs((box.X+box.Width/2)-(col.x0+col.x1)/2) > maxCentreDistance {
				return "cell_outside_its_column"
			}
		}
	}
	return ""
}

func (st *run) finishArray(spec *FieldSpec, records []any) any {
	result := &FieldResult{Path: spec.Path, Status: Extracted, Required: spec.Required, Basis: strPtr("table")}
	if len(records) == 0 {
		result.Reason = strPtr("no_rows")
	}
	st.put(spec.Path, result)
	return records
}

func (st *run) objectArray(spec *FieldSpec) any {
	if len(leavesOf(spec.Item)) == 0 {
		return st.unavailable(spec, "unsupported_item_structure", NotFound)
	}
	found, several := st.findTable(spec)
	if several {
		return st.unavailable(spec, "several_tables", Ambiguous)
	}
	if found != nil {
		st.settleColumns(found)
		rows := st.tableRows(spec, found)
		if len(rows) > st.engine.MaxArrayItems {
			return st.unavailable(spec, "too_many_rows", Invalid)
		}
		titled := found.fields()
		columns := map[string]*column{}
		for _, c := range found.columns {
			if c.spec != nil {
				columns[c.spec.Name] = c
			}
		}
		id := itoa(found.page) + ":" + itoa(found.row)
		records := make([]any, 0, len(rows))
		for i, row := range rows {
			records = append(records, st.fillRow(spec, i, rowContext{
				cells: row.cells, titled: titled, proof: &proof{id, i, row.lines, columns}, absent: "empty_cell",
			}))
		}
		return st.finishArray(spec, records)
	}

	blocks, ok := st.blocks(spec)
	if !ok {
		return st.unavailable(spec, "no_table_found", NotFound)
	}
	if len(blocks) > st.engine.MaxArrayItems {
		return st.unavailable(spec, "too_many_rows", Invalid)
	}
	records := make([]any, 0, len(blocks))
	for i, block := range blocks {
		records = append(records, st.fillRow(spec, i, rowContext{cells: block, absent: "not_in_record"}))
	}
	return st.finishArray(spec, records)
}

// -- records under a heading ------------------------------------------------------------------

func (st *run) blocks(spec *FieldSpec) ([]map[string][]Ref, bool) {
	var labels []Label
	for _, label := range st.doc.Labels(LabelsOpts{IncludeBare: true}) {
		if label.Segment.Box != nil {
			labels = append(labels, label)
		}
	}
	sort.SliceStable(labels, func(i, j int) bool {
		a, b := labels[i].Segment, labels[j].Segment
		if a.Page != b.Page {
			return a.Page < b.Page
		}
		if a.Row != b.Row {
			return a.Row < b.Row
		}
		return a.Box.X < b.Box.X
	})
	anchor := slices.IndexFunc(labels, func(label Label) bool {
		return label.Kind != "colon" && slices.ContainsFunc(Phrases(spec), func(p string) bool {
			return Coverage(p, label.Text) >= 0.99
		})
	})
	if anchor < 0 {
		return nil, false
	}
	var fields []*FieldSpec
	for _, c := range spec.Item.Children {
		if c.IsScalar() {
			fields = append(fields, c)
		}
	}
	if len(fields) == 0 {
		return nil, false
	}

	var records []map[string][]Ref
	current := map[string][]Ref{}
	for _, label := range labels[anchor+1:] {
		st.tick()
		var best float64
		var field *FieldSpec
		for _, f := range fields {
			if s := st.matcher.Score(f, label.Text).Combined; field == nil || s > best {
				best, field = s, f
			}
		}
		if best < Accept {
			if st.matcher.NamesAField(label.Text) {
				break // one of the document's own fields: the records are over
			}
			continue
		}
		refs := st.valueRefs(label)
		if len(refs) == 0 {
			continue
		}
		if _, again := current[field.Name]; again {
			records = append(records, current)
			current = map[string][]Ref{}
		}
		current[field.Name] = refs
	}
	if len(current) > 0 {
		records = append(records, current)
	}
	return records, true
}

func (st *run) valueRefs(label Label) []Ref {
	if label.Kind == "colon" {
		return []Ref{*label.Inline}
	}
	if right := st.doc.ValuesRight(label); len(right) > 0 {
		return right[:1]
	}
	below := st.doc.ValuesBelow(label)
	return below[:min(1, len(below))]
}

// -- lists of plain values --------------------------------------------------------------------

func (st *run) primitiveArray(spec *FieldSpec) any {
	cands := st.candidates(spec)
	if len(cands) == 0 {
		return st.unavailable(spec, "no_matching_label", NotFound)
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].rank > cands[j].rank })
	var inBand []*candidate
	texts := map[string]bool{}
	for _, c := range cands {
		if c.rank >= cands[0].rank-0.08 {
			inBand = append(inBand, c)
			parts := make([]string, len(c.refs))
			for i, r := range c.refs {
				parts[i], _ = st.doc.TextOf(r)
			}
			texts[strings.Join(parts, " ")] = true
		}
	}
	if len(texts) > 1 {
		return st.unavailable(spec, "several_plausible_readings", Ambiguous)
	}

	cand := inBand[0]
	refs := slices.Clone(cand.refs)
	first, _ := st.doc.TextOf(refs[0])
	if bulletRE.MatchString(first) || tickBoxRE.MatchString(first) || cand.relation == "below" {
		refs = append(refs, st.doc.ContinuationAfter(refs[0], st.matcher.NamesAField, st.engine.MaxArrayItems)...)
	}

	var pieces []Ref
	for _, ref := range refs {
		text, _ := st.doc.TextOf(ref)
		lead := 0 // in bytes
		if box := tickBoxRE.FindStringSubmatch(text); box != nil {
			// A list of boxes is the list of what is ticked.
			ticked := box[1] != "" || box[2] == "☑" || box[2] == "☒" || box[2] == "✓" || box[2] == "✔"
			if !ticked {
				continue
			}
			lead = len(box[0])
		}
		if bullet := bulletRE.FindString(text[lead:]); bullet != "" {
			lead += len(bullet)
		}
		base := ref.Start + runeLen(text[:lead])
		body := text[lead:]
		offset := 0 // in runes
		for _, piece := range splitPieces(body) {
			stripped := pyStrip(piece.text)
			if stripped != "" {
				offset = piece.start + runeLen(piece.text) - runeLen(pyLstrip(piece.text))
				start := base + offset
				pieces = append(pieces, Ref{Page: ref.Page, Line: ref.Line, Start: start, End: start + runeLen(stripped)})
			}
		}
	}

	if len(pieces) > st.engine.MaxArrayItems {
		return st.unavailable(spec, "too_many_rows", Invalid)
	}
	if len(pieces) == 0 {
		return st.unavailable(spec, "no_matching_label", NotFound)
	}

	values := make([]any, 0, len(pieces))
	for index, ref := range pieces {
		st.tick()
		item := *spec.Item
		item.Path = spec.Path + "[" + itoa(index) + "]"
		text, _ := st.doc.TextOf(ref)
		result := st.decide(&item, []*candidate{{refs: []Ref{ref}, text: text, relation: "cell", score: tableScore, rank: 1.0}})
		st.put(item.Path, result)
		if result.Status != Extracted {
			return st.unavailable(spec, "item_"+result.Status, Invalid)
		}
		values = append(values, ToJSON(&item, result.Value))
	}
	return st.finishArray(spec, values)
}

type textPiece struct {
	text  string
	start int // rune offset
}

// splitPieces is Python's finditer of `[^,;]+`.
func splitPieces(body string) []textPiece {
	var out []textPiece
	runes := []rune(body)
	start := 0
	for i := 0; i <= len(runes); i++ {
		if i == len(runes) || runes[i] == ',' || runes[i] == ';' {
			if i > start {
				out = append(out, textPiece{string(runes[start:i]), start})
			}
			start = i + 1
		}
	}
	return out
}
