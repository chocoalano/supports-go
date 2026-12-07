package fields

import (
	"math"
	"strconv"
	"unicode"
	"unicode/utf8"
)

// Safe-pattern subset limits matching app/services/ocr/fields/patterns.py.
const (
	MaxPatternLength    = 200
	MaxUnboundedRepeats = 3
	// BigRepeat: a repeat whose upper bound is this large counts as an open-ended one.
	BigRepeat = 100
	// MaxStates: states of the NFA a pattern may need.
	MaxStates = 2000
	// MaxText: code points of text a pattern is tried on.
	MaxText = 512
	// MaxSteps: backstop on the work of one match, in state visits.
	MaxSteps = 4_000_000
)

const maxRepeatLimit = math.MaxUint32 // Python 3.12 sre_constants.MAXREPEAT = 2**32 - 1

// PatternRefused is returned when a pattern is invalid or outside the safe subset.
// Reason is "invalid_pattern" or "unsafe_pattern".
type PatternRefused struct {
	Reason string
}

func (e *PatternRefused) Error() string { return e.Reason }

// PatternTooCostly is returned when a text cannot be matched inside the step/length bound.
// Reason is "too_long_for_pattern" or "pattern_too_costly".
type PatternTooCostly struct {
	Reason string
}

func (e *PatternTooCostly) Error() string { return e.Reason }

// regex flags matching Python re flags.
const (
	reFlagIGNORECASE = 1 << iota
	reFlagMULTILINE
	reFlagDOTALL
	reFlagVERBOSE
	reFlagASCII
	reFlagUNICODE
)

// NFA node kinds.
const (
	nfaChar = iota
	nfaSplit
	nfaAssert
	nfaMatch
)

// Anchor kinds matching sre_constants AT_*.
const (
	atBeginning = iota
	atBeginningString
	atEnd
	atEndString
	atBoundary
	atNonBoundary
)

// Character class category kinds matching sre_constants CATEGORY_*.
const (
	catDigit = iota
	catNotDigit
	catSpace
	catNotSpace
	catWord
	catNotWord
)

// AST opcodes matching Python sre_parse.
const (
	opLiteral = iota
	opNotLiteral
	opAny
	opIn
	opAt
	opSubpattern
	opBranch
	opMaxRepeat
	opMinRepeat
	opPossessiveRepeat
	opGroupRef
	opAssert
	opAssertNot
	opGroupRefExists
	opAtomicGroup
)

type classItemKind int

const (
	clsLiteral classItemKind = iota
	clsRange
	clsCategory
)

type classItem struct {
	kind classItemKind
	lo   rune
	hi   rune
	cat  int
}

type charClass struct {
	negate bool
	items  []classItem
}

type astNode struct {
	op       int
	lit      rune
	cls      charClass
	at       int
	addFlags int
	delFlags int
	groupID  int
	children []astNode
	branches [][]astNode
	low      uint64
	high     uint64
	dir      int // +1 lookahead, -1 lookbehind
}

type charMatcher struct {
	kind  int // 0=literal, 1=not_literal, 2=any, 3=class
	lit   rune
	cls   charClass
	flags int
}

func (m *charMatcher) match(r rune) bool {
	ic := m.flags&reFlagIGNORECASE != 0
	ascii := m.flags&reFlagASCII != 0
	switch m.kind {
	case 0: // literal
		if !ic {
			return r == m.lit
		}
		return runeCaseEqual(r, m.lit, ascii)
	case 1: // not_literal
		if !ic {
			return r != m.lit
		}
		return !runeCaseEqual(r, m.lit, ascii)
	case 2: // any
		if m.flags&reFlagDOTALL != 0 {
			return true
		}
		return r != '\n'
	case 3: // class
		hit := false
		for _, it := range m.cls.items {
			switch it.kind {
			case clsLiteral:
				if !ic {
					if r == it.lo {
						hit = true
					}
				} else if runeCaseEqual(r, it.lo, ascii) {
					hit = true
				}
			case clsRange:
				if !ic {
					if r >= it.lo && r <= it.hi {
						hit = true
					}
				} else if runeInRangeFold(r, it.lo, it.hi, ascii) {
					hit = true
				}
			case clsCategory:
				if matchCategory(r, it.cat, ascii) {
					hit = true
				}
			}
			if hit {
				break
			}
		}
		if m.cls.negate {
			return !hit
		}
		return hit
	}
	return false
}

type assertData struct {
	at    int
	flags int
}

// CompiledPattern is a Thompson NFA fullmatch matcher for one accepted safe-subset pattern.
// Safe for concurrent Fullmatch calls.
type CompiledPattern struct {
	Source   string
	MinWidth int

	kind    []int
	a       []int
	b       []int
	matcher []charMatcher
	asserts []assertData
	start   int
}

// StateCount returns the number of states in the compiled NFA.
func (p *CompiledPattern) StateCount() int {
	return len(p.kind)
}

// CompilePattern parses, validates, and compiles a pattern into a bounded CompiledPattern.
func CompilePattern(source string) (*CompiledPattern, error) {
	if utf8.RuneCountInString(source) > MaxPatternLength {
		return nil, &PatternRefused{Reason: "unsafe_pattern"}
	}

	tree, flags, err := parseRegex(source)
	if err != nil {
		return nil, err
	}

	minW, _ := seqWidth(tree)
	unbounded, err := checkShape(tree, false)
	if err != nil {
		return nil, err
	}
	if unbounded > MaxUnboundedRepeats {
		return nil, &PatternRefused{Reason: "unsafe_pattern"}
	}

	cp := &CompiledPattern{
		Source:   source,
		MinWidth: int(minW),
	}
	accept, err := cp.addNode(nfaMatch, -1, -1, charMatcher{}, assertData{})
	if err != nil {
		return nil, err
	}
	start, err := cp.buildSequence(tree, flags, accept)
	if err != nil {
		return nil, err
	}
	cp.start = start
	return cp, nil
}

func (p *CompiledPattern) addNode(kind, a, b int, cm charMatcher, ad assertData) (int, error) {
	if len(p.kind) >= MaxStates {
		return -1, &PatternRefused{Reason: "unsafe_pattern"}
	}
	p.kind = append(p.kind, kind)
	p.a = append(p.a, a)
	p.b = append(p.b, b)
	p.matcher = append(p.matcher, cm)
	p.asserts = append(p.asserts, ad)
	return len(p.kind) - 1, nil
}

func (p *CompiledPattern) buildSequence(items []astNode, flags int, then int) (int, error) {
	for i := len(items) - 1; i >= 0; i-- {
		var err error
		then, err = p.buildItem(items[i], flags, then)
		if err != nil {
			return -1, err
		}
	}
	return then, nil
}

func (p *CompiledPattern) buildItem(item astNode, flags int, then int) (int, error) {
	kept := flags & (reFlagIGNORECASE | reFlagDOTALL | reFlagASCII)
	switch item.op {
	case opLiteral:
		return p.addNode(nfaChar, then, -1, charMatcher{kind: 0, lit: item.lit, flags: kept}, assertData{})
	case opNotLiteral:
		return p.addNode(nfaChar, then, -1, charMatcher{kind: 1, lit: item.lit, flags: kept}, assertData{})
	case opAny:
		return p.addNode(nfaChar, then, -1, charMatcher{kind: 2, flags: kept}, assertData{})
	case opIn:
		return p.addNode(nfaChar, then, -1, charMatcher{kind: 3, cls: item.cls, flags: kept}, assertData{})
	case opAt:
		return p.addNode(nfaAssert, then, -1, charMatcher{}, assertData{at: item.at, flags: flags})
	case opSubpattern:
		nextFlags := (flags | item.addFlags) &^ item.delFlags
		if item.addFlags&reFlagASCII != 0 {
			nextFlags &^= reFlagUNICODE
		}
		if item.addFlags&reFlagUNICODE != 0 {
			nextFlags &^= reFlagASCII
		}
		return p.buildSequence(item.children, nextFlags, then)
	case opBranch:
		starts := make([]int, len(item.branches))
		for i, br := range item.branches {
			st, err := p.buildSequence(br, flags, then)
			if err != nil {
				return -1, err
			}
			starts[i] = st
		}
		first := starts[len(starts)-1]
		for i := len(starts) - 2; i >= 0; i-- {
			var err error
			first, err = p.addNode(nfaSplit, starts[i], first, charMatcher{}, assertData{})
			if err != nil {
				return -1, err
			}
		}
		return first, nil
	case opMaxRepeat, opMinRepeat:
		low := item.low
		high := item.high
		var current int
		if high == maxRepeatLimit {
			loop, err := p.addNode(nfaSplit, -1, then, charMatcher{}, assertData{})
			if err != nil {
				return -1, err
			}
			innerStart, err := p.buildSequence(item.children, flags, loop)
			if err != nil {
				return -1, err
			}
			p.a[loop] = innerStart
			current = loop
		} else {
			current = then
			for i := uint64(0); i < high-low; i++ {
				innerStart, err := p.buildSequence(item.children, flags, current)
				if err != nil {
					return -1, err
				}
				current, err = p.addNode(nfaSplit, innerStart, then, charMatcher{}, assertData{})
				if err != nil {
					return -1, err
				}
			}
		}
		for i := uint64(0); i < low; i++ {
			var err error
			current, err = p.buildSequence(item.children, flags, current)
			if err != nil {
				return -1, err
			}
		}
		return current, nil
	default:
		return -1, &PatternRefused{Reason: "unsafe_pattern"}
	}
}

// Fullmatch reports whether the entire text matches the compiled pattern.
// Returns PatternTooCostly if text exceeds MaxText runes or matching exceeds MaxSteps state visits.
func (p *CompiledPattern) Fullmatch(text string) (bool, error) {
	runes := []rune(text)
	if len(runes) > MaxText {
		return false, &PatternTooCostly{Reason: "too_long_for_pattern"}
	}

	seenGen := make([]int, len(p.kind))
	gen := 0
	stack := make([]int, 0, 32)
	current := make([]int, 0, 32)
	following := make([]int, 0, 32)

	closure := func(seeds []int, pos int) (int, []int) {
		gen++
		stack = append(stack[:0], seeds...)
		out := current[:0]
		visited := 0
		for len(stack) > 0 {
			st := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seenGen[st] == gen {
				continue
			}
			seenGen[st] = gen
			visited++
			switch p.kind[st] {
			case nfaSplit:
				stack = append(stack, p.a[st], p.b[st])
			case nfaAssert:
				if holdsAssert(p.asserts[st], runes, pos) {
					stack = append(stack, p.a[st])
				}
			default:
				out = append(out, st)
			}
		}
		return visited, out
	}

	steps := 0
	var cost int
	cost, current = closure([]int{p.start}, 0)
	steps += cost

	for pos, ch := range runes {
		following = following[:0]
		for _, s := range current {
			if p.kind[s] == nfaChar && p.matcher[s].match(ch) {
				following = append(following, p.a[s])
			}
		}
		steps += len(current)
		if len(following) == 0 {
			return false, nil
		}
		cost, current = closure(following, pos+1)
		steps += cost
		if steps > MaxSteps {
			return false, &PatternTooCostly{Reason: "pattern_too_costly"}
		}
	}

	for _, s := range current {
		if p.kind[s] == nfaMatch {
			return true, nil
		}
	}
	return false, nil
}

func checkShape(tree []astNode, insideRepeat bool) (int, error) {
	unbounded := 0
	for _, item := range tree {
		switch item.op {
		case opLiteral, opNotLiteral, opAny, opIn, opAt:
			continue
		case opMaxRepeat, opMinRepeat:
			if insideRepeat {
				return 0, &PatternRefused{Reason: "unsafe_pattern"}
			}
			if item.high == maxRepeatLimit || item.high >= BigRepeat {
				unbounded++
			}
			n, err := checkShape(item.children, true)
			if err != nil {
				return 0, err
			}
			unbounded += n
		case opBranch:
			if insideRepeat {
				return 0, &PatternRefused{Reason: "unsafe_pattern"}
			}
			for _, br := range item.branches {
				n, err := checkShape(br, insideRepeat)
				if err != nil {
					return 0, err
				}
				unbounded += n
			}
		case opSubpattern:
			n, err := checkShape(item.children, insideRepeat)
			if err != nil {
				return 0, err
			}
			unbounded += n
		default:
			return 0, &PatternRefused{Reason: "unsafe_pattern"}
		}
	}
	return unbounded, nil
}

// --- Python Unicode / ASCII character matching & assertions ----------------------------------

func isASCIIWord(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func isUnicodeWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

func isWordRune(r rune, flags int) bool {
	if flags&reFlagASCII != 0 {
		return isASCIIWord(r)
	}
	return isUnicodeWord(r)
}

func isASCIISpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' || r == '\v'
}

func isUnicodeSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func matchCategory(r rune, cat int, ascii bool) bool {
	switch cat {
	case catDigit:
		if ascii {
			return r >= '0' && r <= '9'
		}
		return unicode.Is(unicode.Nd, r)
	case catNotDigit:
		if ascii {
			return !(r >= '0' && r <= '9')
		}
		return !unicode.Is(unicode.Nd, r)
	case catSpace:
		if ascii {
			return isASCIISpace(r)
		}
		return isUnicodeSpace(r)
	case catNotSpace:
		if ascii {
			return !isASCIISpace(r)
		}
		return !isUnicodeSpace(r)
	case catWord:
		if ascii {
			return isASCIIWord(r)
		}
		return isUnicodeWord(r)
	case catNotWord:
		if ascii {
			return !isASCIIWord(r)
		}
		return !isUnicodeWord(r)
	}
	return false
}

func asciiLower(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

func isTurkishIGroup(r rune) bool {
	return r == 'i' || r == 'I' || r == '\u0130' || r == '\u0131'
}

func isSharpSGroup(r rune) bool {
	return r == 'ß' || r == 'ẞ'
}

// reEquivRunes appends all runes in r's Python re.IGNORECASE equivalence class into buf.
func reEquivRunes(r rune, buf []rune) []rune {
	add := func(x rune) {
		for _, existing := range buf {
			if existing == x {
				return
			}
		}
		buf = append(buf, x)
	}
	add(r)
	if isTurkishIGroup(r) {
		add('i')
		add('I')
		add('\u0130')
		add('\u0131')
		return buf
	}
	if isSharpSGroup(r) {
		add('ß')
		add('ẞ')
		return buf
	}
	// Walk SimpleFold cycle and also include ToLower / ToUpper.
	f := unicode.SimpleFold(r)
	for f != r {
		add(f)
		f = unicode.SimpleFold(f)
	}
	if lo := unicode.ToLower(r); lo != r {
		add(lo)
		fl := unicode.SimpleFold(lo)
		for fl != lo {
			add(fl)
			fl = unicode.SimpleFold(fl)
		}
	}
	if up := unicode.ToUpper(r); up != r {
		add(up)
		fu := unicode.SimpleFold(up)
		for fu != up {
			add(fu)
			fu = unicode.SimpleFold(fu)
		}
	}
	return buf
}

func runeCaseEqual(a, b rune, ascii bool) bool {
	if a == b {
		return true
	}
	if ascii {
		return asciiLower(a) == asciiLower(b)
	}
	var stackBuf [8]rune
	equiv := reEquivRunes(a, stackBuf[:0])
	for _, x := range equiv {
		if x == b {
			return true
		}
	}
	return false
}

func runeInRangeFold(r, lo, hi rune, ascii bool) bool {
	if r >= lo && r <= hi {
		return true
	}
	if ascii {
		if r >= 'A' && r <= 'Z' {
			low := r + ('a' - 'A')
			return low >= lo && low <= hi
		}
		if r >= 'a' && r <= 'z' {
			up := r - ('a' - 'A')
			return up >= lo && up <= hi
		}
		return false
	}
	var stackBuf [8]rune
	equiv := reEquivRunes(r, stackBuf[:0])
	for _, x := range equiv {
		if x >= lo && x <= hi {
			return true
		}
	}
	return false
}

func holdsAssert(ad assertData, runes []rune, pos int) bool {
	size := len(runes)
	switch ad.at {
	case atBeginning:
		return pos == 0 || (ad.flags&reFlagMULTILINE != 0 && runes[pos-1] == '\n')
	case atBeginningString:
		return pos == 0
	case atEnd:
		if pos == size || (pos == size-1 && runes[pos] == '\n') {
			return true
		}
		return ad.flags&reFlagMULTILINE != 0 && pos < size && runes[pos] == '\n'
	case atEndString:
		return pos == size
	case atBoundary, atNonBoundary:
		before := pos > 0 && isWordRune(runes[pos-1], ad.flags)
		after := pos < size && isWordRune(runes[pos], ad.flags)
		return (before != after) == (ad.at == atBoundary)
	}
	return false
}

// --- Python re parser (sre_parse faithful subset + validity checks) --------------------------

type regexParser struct {
	runes      []rune
	pos        int
	flags      int
	groups     int // next group number (starts at 1)
	groupDict  map[string]int
	openGroups map[int]bool
}

func parseRegex(source string) ([]astNode, int, error) {
	p := &regexParser{
		runes:      []rune(source),
		flags:      reFlagUNICODE,
		groups:     1,
		groupDict:  map[string]int{},
		openGroups: map[int]bool{},
	}
	tree, err := p.parseSub(false, 0)
	if err != nil {
		return nil, 0, err
	}
	if p.pos < len(p.runes) {
		return nil, 0, &PatternRefused{Reason: "invalid_pattern"}
	}
	return tree, p.flags, nil
}

func (p *regexParser) peek() (rune, bool) {
	if p.pos >= len(p.runes) {
		return 0, false
	}
	return p.runes[p.pos], true
}

func (p *regexParser) next() (rune, bool) {
	if p.pos >= len(p.runes) {
		return 0, false
	}
	r := p.runes[p.pos]
	p.pos++
	return r, true
}

func (p *regexParser) matchRune(want rune) bool {
	if p.pos < len(p.runes) && p.runes[p.pos] == want {
		p.pos++
		return true
	}
	return false
}

func (p *regexParser) parseSub(verbose bool, nested int) ([]astNode, error) {
	var branches [][]astNode
	for {
		first := nested == 0 && len(branches) == 0
		br, err := p.parseBranch(verbose, nested+1, first)
		if err != nil {
			return nil, err
		}
		branches = append(branches, br)
		if !p.matchRune('|') {
			break
		}
		if nested == 0 {
			verbose = p.flags&reFlagVERBOSE != 0
		}
	}
	if len(branches) == 1 {
		return branches[0], nil
	}

	var out []astNode
	// Common prefix factoring (matching Python sre_parse._parse_sub).
	for {
		var prefix *astNode
		allMatch := true
		for _, br := range branches {
			if len(br) == 0 {
				allMatch = false
				break
			}
			if prefix == nil {
				c := br[0]
				prefix = &c
			} else if !astNodeEqual(br[0], *prefix) {
				allMatch = false
				break
			}
		}
		if !allMatch || prefix == nil {
			break
		}
		for i := range branches {
			branches[i] = branches[i][1:]
		}
		out = append(out, *prefix)
	}

	// Single-char / non-negated IN folding into IN (matching Python sre_parse._parse_sub).
	var setItems []classItem
	canFold := true
	for _, br := range branches {
		if len(br) != 1 {
			canFold = false
			break
		}
		n := br[0]
		if n.op == opLiteral {
			setItems = append(setItems, classItem{kind: clsLiteral, lo: n.lit})
		} else if n.op == opIn && !n.cls.negate {
			setItems = append(setItems, n.cls.items...)
		} else {
			canFold = false
			break
		}
	}
	if canFold {
		out = append(out, astNode{op: opIn, cls: charClass{negate: false, items: uniqClassItems(setItems)}})
		return out, nil
	}

	out = append(out, astNode{op: opBranch, branches: branches})
	return out, nil
}

func uniqClassItems(items []classItem) []classItem {
	out := make([]classItem, 0, len(items))
	for _, it := range items {
		dup := false
		for _, prev := range out {
			if prev == it {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, it)
		}
	}
	return out
}

func astNodeEqual(a, b astNode) bool {
	if a.op != b.op || a.lit != b.lit || a.at != b.at || a.addFlags != b.addFlags ||
		a.delFlags != b.delFlags || a.groupID != b.groupID || a.low != b.low ||
		a.high != b.high || a.dir != b.dir || a.cls.negate != b.cls.negate ||
		len(a.cls.items) != len(b.cls.items) || len(a.children) != len(b.children) ||
		len(a.branches) != len(b.branches) {
		return false
	}
	for i := range a.cls.items {
		if a.cls.items[i] != b.cls.items[i] {
			return false
		}
	}
	for i := range a.children {
		if !astNodeEqual(a.children[i], b.children[i]) {
			return false
		}
	}
	for i := range a.branches {
		if len(a.branches[i]) != len(b.branches[i]) {
			return false
		}
		for j := range a.branches[i] {
			if !astNodeEqual(a.branches[i][j], b.branches[i][j]) {
				return false
			}
		}
	}
	return true
}

func (p *regexParser) parseBranch(verbose bool, nested int, first bool) ([]astNode, error) {
	var sub []astNode
	for {
		ch, ok := p.peek()
		if !ok || ch == '|' || ch == ')' {
			break
		}
		p.pos++

		if verbose {
			if isASCIISpace(ch) {
				continue
			}
			if ch == '#' {
				for {
					c, ok := p.next()
					if !ok || c == '\n' {
						break
					}
				}
				continue
			}
		}

		switch ch {
		case '\\':
			node, err := p.parseEscape(false)
			if err != nil {
				return nil, err
			}
			sub = append(sub, node)

		case '[':
			node, err := p.parseCharClass()
			if err != nil {
				return nil, err
			}
			sub = append(sub, node)

		case '.':
			sub = append(sub, astNode{op: opAny})

		case '^':
			sub = append(sub, astNode{op: opAt, at: atBeginning})

		case '$':
			sub = append(sub, astNode{op: opAt, at: atEnd})

		case '*', '+', '?', '{':
			low, high, isRepeat, err := p.parseQuantifier(ch)
			if err != nil {
				return nil, err
			}
			if !isRepeat {
				sub = append(sub, astNode{op: opLiteral, lit: ch})
				continue
			}
			if len(sub) == 0 {
				return nil, &PatternRefused{Reason: "invalid_pattern"}
			}
			prev := sub[len(sub)-1]
			if prev.op == opMaxRepeat || prev.op == opMinRepeat || prev.op == opPossessiveRepeat || prev.op == opAt {
				return nil, &PatternRefused{Reason: "invalid_pattern"}
			}
			repOp := opMaxRepeat
			if p.matchRune('?') {
				repOp = opMinRepeat
			} else if p.matchRune('+') {
				repOp = opPossessiveRepeat
			}
			sub[len(sub)-1] = astNode{
				op:       repOp,
				low:      low,
				high:     high,
				children: []astNode{prev},
			}

		case '(':
			node, hasNode, newVerbose, err := p.parseGroup(verbose, nested, first && len(sub) == 0)
			if err != nil {
				return nil, err
			}
			verbose = newVerbose
			if hasNode {
				sub = append(sub, node)
			}

		default:
			sub = append(sub, astNode{op: opLiteral, lit: ch})
		}
	}
	return sub, nil
}

func (p *regexParser) parseQuantifier(ch rune) (uint64, uint64, bool, error) {
	switch ch {
	case '?':
		return 0, 1, true, nil
	case '*':
		return 0, maxRepeatLimit, true, nil
	case '+':
		return 1, maxRepeatLimit, true, nil
	case '{':
		// Look ahead to see if this is a valid {m}, {m,}, {,n}, {m,n} quantifier.
		// Note: {} is literal; {,} is {0, MAXREPEAT} in Python 3.12!
		save := p.pos
		loStr := p.readDigits()
		hasComma := p.matchRune(',')
		hiStr := ""
		if hasComma {
			hiStr = p.readDigits()
		}
		if !p.matchRune('}') || (loStr == "" && !hasComma) {
			p.pos = save
			return 0, 0, false, nil
		}
		var low, high uint64
		if loStr != "" {
			v, err := strconv.ParseUint(loStr, 10, 64)
			if err != nil || v >= maxRepeatLimit {
				return 0, 0, false, &PatternRefused{Reason: "invalid_pattern"}
			}
			low = v
		}
		if !hasComma {
			high = low
		} else if hiStr == "" {
			high = maxRepeatLimit
		} else {
			v, err := strconv.ParseUint(hiStr, 10, 64)
			if err != nil || v >= maxRepeatLimit {
				return 0, 0, false, &PatternRefused{Reason: "invalid_pattern"}
			}
			high = v
		}
		if high < low {
			return 0, 0, false, &PatternRefused{Reason: "invalid_pattern"}
		}
		return low, high, true, nil
	}
	return 0, 0, false, nil
}

func (p *regexParser) readDigits() string {
	start := p.pos
	for p.pos < len(p.runes) && p.runes[p.pos] >= '0' && p.runes[p.pos] <= '9' {
		p.pos++
	}
	return string(p.runes[start:p.pos])
}

func (p *regexParser) parseGroup(verbose bool, nested int, canGlobalFlags bool) (astNode, bool, bool, error) {
	if !p.matchRune('?') {
		gid := p.groups
		p.groups++
		p.openGroups[gid] = true
		inner, err := p.parseSub(verbose, nested+1)
		if err != nil {
			return astNode{}, false, verbose, err
		}
		if !p.matchRune(')') {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		delete(p.openGroups, gid)
		return astNode{op: opSubpattern, groupID: gid, children: inner}, true, verbose, nil
	}

	c, ok := p.next()
	if !ok {
		return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
	}

	switch c {
	case '#': // comment (?#...)
		for {
			ch, ok := p.next()
			if !ok {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			if ch == ')' {
				return astNode{}, false, verbose, nil
			}
		}

	case ':': // non-capturing (?:...)
		inner, err := p.parseSub(verbose, nested+1)
		if err != nil {
			return astNode{}, false, verbose, err
		}
		if !p.matchRune(')') {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: opSubpattern, groupID: 0, children: inner}, true, verbose, nil

	case '>': // atomic group (?>...)
		inner, err := p.parseSub(verbose, nested+1)
		if err != nil {
			return astNode{}, false, verbose, err
		}
		if !p.matchRune(')') {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: opAtomicGroup, children: inner}, true, verbose, nil

	case '=', '!': // positive/negative lookahead
		op := opAssert
		if c == '!' {
			op = opAssertNot
		}
		inner, err := p.parseSub(verbose, nested+1)
		if err != nil {
			return astNode{}, false, verbose, err
		}
		if !p.matchRune(')') {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: op, dir: 1, children: inner}, true, verbose, nil

	case '<': // lookbehind (?<=...) or (?<!...)
		c2, ok := p.next()
		if !ok || (c2 != '=' && c2 != '!') {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		op := opAssert
		if c2 == '!' {
			op = opAssertNot
		}
		inner, err := p.parseSub(verbose, nested+1)
		if err != nil {
			return astNode{}, false, verbose, err
		}
		if !p.matchRune(')') {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		// Python re.compile rejects variable-width lookbehind as re.error (invalid_pattern).
		lo, hi := seqWidth(inner)
		if lo != hi {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: op, dir: -1, children: inner}, true, verbose, nil

	case 'P': // (?P<name>...) or (?P=name)
		c2, ok := p.next()
		if !ok {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		if c2 == '<' {
			name, err := p.readUntil('>')
			if err != nil || !isPyIdentifier(name) {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			if _, dup := p.groupDict[name]; dup {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			gid := p.groups
			p.groups++
			p.groupDict[name] = gid
			p.openGroups[gid] = true
			inner, err := p.parseSub(verbose, nested+1)
			if err != nil {
				return astNode{}, false, verbose, err
			}
			if !p.matchRune(')') {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			delete(p.openGroups, gid)
			return astNode{op: opSubpattern, groupID: gid, children: inner}, true, verbose, nil
		}
		if c2 == '=' {
			name, err := p.readUntil(')')
			if err != nil || !isPyIdentifier(name) {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			gid, ok := p.groupDict[name]
			if !ok || p.openGroups[gid] {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			return astNode{op: opGroupRef, groupID: gid}, true, verbose, nil
		}
		return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}

	case '(': // conditional (?(id/name)yes|no)
		cond, err := p.readUntil(')')
		if err != nil || cond == "" {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		if isAllASCIIDigits(cond) {
			gid, err := strconv.Atoi(cond)
			if err != nil || gid <= 0 || gid >= p.groups || p.openGroups[gid] {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
		} else if isPyIdentifier(cond) {
			gid, ok := p.groupDict[cond]
			if !ok || p.openGroups[gid] {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
		} else {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		yes, err := p.parseBranch(verbose, nested+1, false)
		if err != nil {
			return astNode{}, false, verbose, err
		}
		var no []astNode
		if p.matchRune('|') {
			no, err = p.parseBranch(verbose, nested+1, false)
			if err != nil {
				return astNode{}, false, verbose, err
			}
			if p.matchRune('|') {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
		}
		if !p.matchRune(')') {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: opGroupRefExists, branches: [][]astNode{yes, no}}, true, verbose, nil

	case 'a', 'i', 'L', 'm', 's', 'u', 'x', '-':
		return p.parseFlags(c, verbose, nested, canGlobalFlags)

	default:
		return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
	}
}

func (p *regexParser) parseFlags(first rune, verbose bool, nested int, canGlobalFlags bool) (astNode, bool, bool, error) {
	addFlags := 0
	delFlags := 0
	hasTypeFlag := false
	neg := false
	cur := first

	flagBit := func(ch rune) (int, bool) {
		switch ch {
		case 'i':
			return reFlagIGNORECASE, true
		case 'm':
			return reFlagMULTILINE, true
		case 's':
			return reFlagDOTALL, true
		case 'x':
			return reFlagVERBOSE, true
		case 'a':
			return reFlagASCII, true
		case 'u':
			return reFlagUNICODE, true
		default:
			return 0, false
		}
	}

	if cur == '-' {
		neg = true
		var ok bool
		cur, ok = p.next()
		if !ok || cur == ')' || cur == ':' {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
	}

	for {
		if cur == ')' || cur == ':' {
			break
		}
		if cur == '-' {
			if neg {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			neg = true
			var ok bool
			cur, ok = p.next()
			if !ok || cur == ')' || cur == ':' {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			continue
		}
		if cur == 'L' {
			// Locale flag is never valid on str patterns.
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		bit, ok := flagBit(cur)
		if !ok {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		if neg {
			if bit == reFlagASCII || bit == reFlagUNICODE {
				return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
			}
			delFlags |= bit
		} else {
			if bit == reFlagASCII || bit == reFlagUNICODE {
				if hasTypeFlag {
					return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
				}
				hasTypeFlag = true
			}
			addFlags |= bit
		}
		cur, ok = p.next()
		if !ok {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
	}

	if cur == ')' {
		if neg || !canGlobalFlags {
			return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
		}
		if addFlags&reFlagASCII != 0 {
			p.flags &^= reFlagUNICODE
		}
		if addFlags&reFlagUNICODE != 0 {
			p.flags &^= reFlagASCII
		}
		p.flags |= addFlags
		if addFlags&reFlagVERBOSE != 0 {
			verbose = true
		}
		return astNode{}, false, verbose, nil
	}

	// Scoped flags (?flags:...)
	if (addFlags & delFlags) != 0 {
		// In Python re, (?i-i:...) is invalid: "bad inline flags: flag turned on and off"
		return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
	}
	subVerbose := verbose
	if addFlags&reFlagVERBOSE != 0 {
		subVerbose = true
	}
	if delFlags&reFlagVERBOSE != 0 {
		subVerbose = false
	}
	inner, err := p.parseSub(subVerbose, nested+1)
	if err != nil {
		return astNode{}, false, verbose, err
	}
	if !p.matchRune(')') {
		return astNode{}, false, verbose, &PatternRefused{Reason: "invalid_pattern"}
	}
	return astNode{
		op:       opSubpattern,
		groupID:  0,
		addFlags: addFlags,
		delFlags: delFlags,
		children: inner,
	}, true, verbose, nil
}

func (p *regexParser) readUntil(delim rune) (string, error) {
	start := p.pos
	for p.pos < len(p.runes) {
		if p.runes[p.pos] == delim {
			s := string(p.runes[start:p.pos])
			p.pos++
			return s, nil
		}
		p.pos++
	}
	return "", &PatternRefused{Reason: "invalid_pattern"}
}

func (p *regexParser) parseCharClass() (astNode, error) {
	negate := p.matchRune('^')
	var items []classItem
	first := true

	for {
		ch, ok := p.next()
		if !ok {
			return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
		}
		if ch == ']' && !first {
			break
		}
		first = false

		item, err := p.parseClassAtom(ch)
		if err != nil {
			return astNode{}, err
		}

		// Check for range a-b
		if nextCh, ok := p.peek(); ok && nextCh == '-' {
			if p.pos+1 < len(p.runes) && p.runes[p.pos+1] != ']' {
				p.pos++ // consume '-'
				hiCh, ok := p.next()
				if !ok {
					return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
				}
				hiItem, err := p.parseClassAtom(hiCh)
				if err != nil {
					return astNode{}, err
				}
				if item.kind != clsLiteral || hiItem.kind != clsLiteral || item.lo > hiItem.lo {
					return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
				}
				items = append(items, classItem{kind: clsRange, lo: item.lo, hi: hiItem.lo})
				continue
			}
		}
		items = append(items, item)
	}

	if len(items) == 1 && items[0].kind == clsLiteral {
		if negate {
			return astNode{op: opNotLiteral, lit: items[0].lo}, nil
		}
		return astNode{op: opLiteral, lit: items[0].lo}, nil
	}
	return astNode{op: opIn, cls: charClass{negate: negate, items: items}}, nil
}

func (p *regexParser) parseClassAtom(ch rune) (classItem, error) {
	if ch != '\\' {
		return classItem{kind: clsLiteral, lo: ch}, nil
	}
	node, err := p.parseEscape(true)
	if err != nil {
		return classItem{}, err
	}
	if node.op == opLiteral {
		return classItem{kind: clsLiteral, lo: node.lit}, nil
	}
	if node.op == opIn && len(node.cls.items) == 1 && node.cls.items[0].kind == clsCategory {
		return node.cls.items[0], nil
	}
	return classItem{}, &PatternRefused{Reason: "invalid_pattern"}
}

func (p *regexParser) parseEscape(inClass bool) (astNode, error) {
	ch, ok := p.next()
	if !ok {
		return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
	}
	switch ch {
	case 'a':
		return astNode{op: opLiteral, lit: '\a'}, nil
	case 'f':
		return astNode{op: opLiteral, lit: '\f'}, nil
	case 'n':
		return astNode{op: opLiteral, lit: '\n'}, nil
	case 'r':
		return astNode{op: opLiteral, lit: '\r'}, nil
	case 't':
		return astNode{op: opLiteral, lit: '\t'}, nil
	case 'v':
		return astNode{op: opLiteral, lit: '\v'}, nil
	case 'b':
		if inClass {
			return astNode{op: opLiteral, lit: '\b'}, nil
		}
		return astNode{op: opAt, at: atBoundary}, nil
	case 'B':
		if inClass {
			return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: opAt, at: atNonBoundary}, nil
	case 'A':
		if inClass {
			return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: opAt, at: atBeginningString}, nil
	case 'Z':
		if inClass {
			return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: opAt, at: atEndString}, nil
	case 'd':
		return astNode{op: opIn, cls: charClass{items: []classItem{{kind: clsCategory, cat: catDigit}}}}, nil
	case 'D':
		return astNode{op: opIn, cls: charClass{items: []classItem{{kind: clsCategory, cat: catNotDigit}}}}, nil
	case 's':
		return astNode{op: opIn, cls: charClass{items: []classItem{{kind: clsCategory, cat: catSpace}}}}, nil
	case 'S':
		return astNode{op: opIn, cls: charClass{items: []classItem{{kind: clsCategory, cat: catNotSpace}}}}, nil
	case 'w':
		return astNode{op: opIn, cls: charClass{items: []classItem{{kind: clsCategory, cat: catWord}}}}, nil
	case 'W':
		return astNode{op: opIn, cls: charClass{items: []classItem{{kind: clsCategory, cat: catNotWord}}}}, nil
	case 'x':
		r, err := p.readHexEscape(2)
		if err != nil {
			return astNode{}, err
		}
		return astNode{op: opLiteral, lit: r}, nil
	case 'u':
		r, err := p.readHexEscape(4)
		if err != nil {
			return astNode{}, err
		}
		return astNode{op: opLiteral, lit: r}, nil
	case 'U':
		r, err := p.readHexEscape(8)
		if err != nil {
			return astNode{}, err
		}
		return astNode{op: opLiteral, lit: r}, nil
	}

	if ch >= '0' && ch <= '9' {
		return p.parseNumericEscape(ch, inClass)
	}
	if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') {
		return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
	}
	return astNode{op: opLiteral, lit: ch}, nil
}

func (p *regexParser) readHexEscape(n int) (rune, error) {
	if p.pos+n > len(p.runes) {
		return 0, &PatternRefused{Reason: "invalid_pattern"}
	}
	var val uint64
	for i := 0; i < n; i++ {
		c := p.runes[p.pos+i]
		var d uint64
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint64(c-'A') + 10
		default:
			return 0, &PatternRefused{Reason: "invalid_pattern"}
		}
		val = (val << 4) | d
	}
	p.pos += n
	if val > unicode.MaxRune {
		return 0, &PatternRefused{Reason: "invalid_pattern"}
	}
	return rune(val), nil
}

func (p *regexParser) parseNumericEscape(first rune, inClass bool) (astNode, error) {
	isOct := func(r rune) bool { return r >= '0' && r <= '7' }
	if inClass {
		if !isOct(first) {
			return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
		}
		val := int(first - '0')
		for i := 0; i < 2; i++ {
			if c, ok := p.peek(); ok && isOct(c) {
				p.pos++
				val = val*8 + int(c-'0')
			} else {
				break
			}
		}
		if val > 0o377 {
			return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: opLiteral, lit: rune(val)}, nil
	}

	// Outside class: \0... is octal (up to 3 digits), 3 octal digits \100..\377 is octal,
	// otherwise 1-2 decimal digits \1..\99 is a backreference.
	if first == '0' {
		val := 0
		for i := 0; i < 2; i++ {
			if c, ok := p.peek(); ok && isOct(c) {
				p.pos++
				val = val*8 + int(c-'0')
			} else {
				break
			}
		}
		return astNode{op: opLiteral, lit: rune(val)}, nil
	}
	// Check for 3 octal digits.
	if isOct(first) && p.pos+1 < len(p.runes) && isOct(p.runes[p.pos]) && isOct(p.runes[p.pos+1]) {
		val := int(first-'0')*64 + int(p.runes[p.pos]-'0')*8 + int(p.runes[p.pos+1]-'0')
		p.pos += 2
		if val > 0o377 {
			return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
		}
		return astNode{op: opLiteral, lit: rune(val)}, nil
	}
	// Backreference \1..\99.
	gid := int(first - '0')
	if c, ok := p.peek(); ok && c >= '0' && c <= '9' {
		p.pos++
		gid = gid*10 + int(c-'0')
	}
	if gid <= 0 || gid >= p.groups || p.openGroups[gid] {
		return astNode{}, &PatternRefused{Reason: "invalid_pattern"}
	}
	return astNode{op: opGroupRef, groupID: gid}, nil
}

func isPyIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if r != '_' && !unicode.IsLetter(r) {
				return false
			}
		} else {
			if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func satAdd(a, b uint64) uint64 {
	if a >= maxRepeatLimit || b >= maxRepeatLimit || a > maxRepeatLimit-b {
		return maxRepeatLimit
	}
	return a + b
}

func satMul(a, b uint64) uint64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a >= maxRepeatLimit || b >= maxRepeatLimit || a > maxRepeatLimit/b {
		return maxRepeatLimit
	}
	return a * b
}

func seqWidth(nodes []astNode) (uint64, uint64) {
	var lo, hi uint64
	for _, n := range nodes {
		nlo, nhi := nodeWidth(n)
		lo = satAdd(lo, nlo)
		hi = satAdd(hi, nhi)
	}
	return lo, hi
}

func nodeWidth(n astNode) (uint64, uint64) {
	switch n.op {
	case opLiteral, opNotLiteral, opAny, opIn:
		return 1, 1
	case opAt, opAssert, opAssertNot:
		return 0, 0
	case opSubpattern, opAtomicGroup:
		return seqWidth(n.children)
	case opBranch:
		lo := uint64(maxRepeatLimit)
		hi := uint64(0)
		for _, br := range n.branches {
			blo, bhi := seqWidth(br)
			if blo < lo {
				lo = blo
			}
			if bhi > hi {
				hi = bhi
			}
		}
		if len(n.branches) == 0 {
			return 0, 0
		}
		return lo, hi
	case opMaxRepeat, opMinRepeat, opPossessiveRepeat:
		ilo, ihi := seqWidth(n.children)
		return satMul(ilo, n.low), satMul(ihi, n.high)
	case opGroupRef:
		return 0, maxRepeatLimit
	case opGroupRefExists:
		lo := uint64(maxRepeatLimit)
		hi := uint64(0)
		for _, br := range n.branches {
			blo, bhi := seqWidth(br)
			if blo < lo {
				lo = blo
			}
			if bhi > hi {
				hi = bhi
			}
		}
		return lo, hi
	}
	return 0, 0
}
