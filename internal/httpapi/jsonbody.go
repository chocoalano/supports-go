// A JSON body read as the baseline reads it (FastAPI, then CPython's json.loads): the same
// refusals, at the same character, and objects that remember the order of their keys, which is
// the order the baseline reports unwanted fields in.
package httpapi

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/pyjson"
)

const maxJSONDepth = 1000 // CPython gives up with a RecursionError at about this

type jsonObject struct {
	keys   []string
	values map[string]any
}

func (o *jsonObject) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			out.WriteByte(',')
		}
		name, err := pyjson.Marshal(k)
		if err != nil {
			return nil, err
		}
		value, err := pyjson.Marshal(o.values[k])
		if err != nil {
			return nil, err
		}
		out.Write(name)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

type jsonSyntax struct {
	msg string
	pos int // in characters, as Python counts
}

// pyJSON reads body as json.loads does. readable is false where the baseline fails before there
// is any JSON to speak of (not text in a Unicode encoding, or nested past what it follows).
func pyJSON(body []byte) (value any, bad *jsonSyntax, readable bool) {
	text, ok := decodeUnicode(body)
	if !ok {
		return nil, nil, false
	}
	p := &jsonParser{s: text}
	defer func() {
		switch r := recover().(type) {
		case nil:
		case jsonSyntax:
			value, bad, readable = nil, &r, true
		case tooDeep:
			value, bad, readable = nil, nil, false
		default:
			panic(r)
		}
	}()
	p.space()
	value = p.value(0)
	p.space()
	if p.at < len(p.s) {
		p.fail("Extra data", p.at)
	}
	return value, nil, true
}

// decodeUnicode is json.detect_encoding and the decode that follows it.
func decodeUnicode(b []byte) ([]rune, bool) {
	var order binary.ByteOrder
	width := 1
	switch {
	case bytes.HasPrefix(b, []byte{0, 0, 0xfe, 0xff}):
		order, width, b = binary.BigEndian, 4, b[4:]
	case bytes.HasPrefix(b, []byte{0xff, 0xfe, 0, 0}):
		order, width, b = binary.LittleEndian, 4, b[4:]
	case bytes.HasPrefix(b, []byte{0xfe, 0xff}):
		order, width, b = binary.BigEndian, 2, b[2:]
	case bytes.HasPrefix(b, []byte{0xff, 0xfe}):
		order, width, b = binary.LittleEndian, 2, b[2:]
	case bytes.HasPrefix(b, []byte{0xef, 0xbb, 0xbf}):
		b = b[3:]
	case len(b) >= 4 && b[0] == 0:
		order, width = binary.BigEndian, 2
		if b[1] == 0 {
			width = 4
		}
	case len(b) >= 4 && b[1] == 0:
		order, width = binary.LittleEndian, 2
		if b[2] == 0 && b[3] == 0 {
			width = 4
		}
	case len(b) == 2 && b[0] == 0:
		order, width = binary.BigEndian, 2
	case len(b) == 2 && b[1] == 0:
		order, width = binary.LittleEndian, 2
	}
	if len(b)%width != 0 {
		return nil, false
	}
	switch width {
	case 2:
		units := make([]uint16, len(b)/2)
		for i := range units {
			units[i] = order.Uint16(b[2*i:])
		}
		return utf16.Decode(units), true
	case 4:
		out := make([]rune, len(b)/4)
		for i := range out {
			r := order.Uint32(b[4*i:])
			if r > utf8.MaxRune {
				return nil, false
			}
			out[i] = rune(r)
		}
		return out, true
	}
	if !utf8.Valid(b) {
		return nil, false
	}
	return []rune(string(b)), true
}

type tooDeep struct{}

type jsonParser struct {
	s  []rune
	at int
}

func (p *jsonParser) fail(msg string, pos int) { panic(jsonSyntax{msg, pos}) }

func (p *jsonParser) peek() rune {
	if p.at < len(p.s) {
		return p.s[p.at]
	}
	return -1
}

func (p *jsonParser) space() {
	for strings.ContainsRune(" \t\n\r", p.peek()) {
		p.at++
	}
}

func (p *jsonParser) word(w string) bool {
	if p.at+len(w) <= len(p.s) && string(p.s[p.at:p.at+len(w)]) == w {
		p.at += len(w)
		return true
	}
	return false
}

func (p *jsonParser) value(depth int) any {
	if depth > maxJSONDepth {
		panic(tooDeep{})
	}
	switch c := p.peek(); {
	case c == '"':
		return p.text()
	case c == '{':
		return p.object(depth)
	case c == '[':
		return p.array(depth)
	case p.word("null"):
		return nil
	case p.word("true"):
		return true
	case p.word("false"):
		return false
	case p.word("NaN"), p.word("Infinity"), p.word("-Infinity"):
		return nil // JSON has no way to say these back
	case c == '-' || (c >= '0' && c <= '9'):
		if n, ok := p.number(); ok {
			return n
		}
	}
	p.fail("Expecting value", p.at)
	return nil
}

func (p *jsonParser) digits() bool {
	start := p.at
	for c := p.peek(); c >= '0' && c <= '9'; c = p.peek() {
		p.at++
	}
	return p.at > start
}

func (p *jsonParser) number() (json.Number, bool) {
	start := p.at
	if p.peek() == '-' {
		p.at++
	}
	if p.peek() == '0' {
		p.at++
	} else if !p.digits() {
		p.at = start
		return "", false
	}
	if mark := p.at; p.peek() == '.' {
		p.at++
		if !p.digits() {
			p.at = mark
		}
	}
	if mark := p.at; p.peek() == 'e' || p.peek() == 'E' {
		p.at++
		if p.peek() == '+' || p.peek() == '-' {
			p.at++
		}
		if !p.digits() {
			p.at = mark
		}
	}
	return json.Number(string(p.s[start:p.at])), true
}

func (p *jsonParser) hex4(u int) rune {
	if u+4 < len(p.s) {
		if n, err := strconv.ParseUint(string(p.s[u+1:u+5]), 16, 32); err == nil {
			return rune(n)
		}
	}
	p.fail(`Invalid \uXXXX escape`, u)
	return 0
}

// text reads a string. A surrogate with no partner becomes U+FFFD: Go has no way to hold it.
func (p *jsonParser) text() string {
	opened := p.at
	p.at++
	var out strings.Builder
	for {
		if p.at >= len(p.s) {
			p.fail("Unterminated string starting at", opened)
		}
		c := p.s[p.at]
		switch {
		case c == '"':
			p.at++
			return out.String()
		case c < 0x20:
			p.fail("Invalid control character at", p.at)
		case c != '\\':
			out.WriteRune(c)
			p.at++
			continue
		}
		if p.at+1 >= len(p.s) {
			p.fail("Unterminated string starting at", opened)
		}
		e := p.s[p.at+1]
		if e == 'u' {
			r := p.hex4(p.at + 1)
			p.at += 6
			if utf16.IsSurrogate(r) && p.at+1 < len(p.s) && p.s[p.at] == '\\' && p.s[p.at+1] == 'u' {
				if pair := utf16.DecodeRune(r, p.hex4(p.at+1)); pair != utf8.RuneError {
					r = pair
					p.at += 6
				}
			}
			out.WriteRune(r) // a lone surrogate is written as U+FFFD
			continue
		}
		plain := strings.IndexRune(`"\/bfnrt`, e)
		if plain < 0 {
			p.fail(`Invalid \escape`, p.at)
		}
		out.WriteByte("\"\\/\b\f\n\r\t"[plain])
		p.at += 2
	}
}

func (p *jsonParser) array(depth int) []any {
	p.at++
	out := []any{}
	p.space()
	if p.peek() == ']' {
		p.at++
		return out
	}
	for {
		out = append(out, p.value(depth+1))
		p.space()
		switch p.peek() {
		case ']':
			p.at++
			return out
		case ',':
			p.at++
			p.space()
		default:
			p.fail("Expecting ',' delimiter", p.at)
		}
	}
}

func (p *jsonParser) object(depth int) *jsonObject {
	p.at++
	out := &jsonObject{values: map[string]any{}}
	p.space()
	if p.peek() == '}' {
		p.at++
		return out
	}
	for {
		if p.peek() != '"' {
			p.fail("Expecting property name enclosed in double quotes", p.at)
		}
		key := p.text()
		p.space()
		if p.peek() != ':' {
			p.fail("Expecting ':' delimiter", p.at)
		}
		p.at++
		p.space()
		value := p.value(depth + 1)
		if _, seen := out.values[key]; !seen {
			out.keys = append(out.keys, key)
		}
		out.values[key] = value
		p.space()
		switch p.peek() {
		case '}':
			p.at++
			return out
		case ',':
			p.at++
			p.space()
		default:
			p.fail("Expecting ',' delimiter", p.at)
		}
	}
}

// jsonBody is what a route declaring a body model receives. present is false for no body at all
// (and for `null`); a body not declared as JSON arrives as its text.
type jsonBody struct {
	value   any
	present bool
}

// readJSONRequest reads the body. A body declared as JSON that is not is refused here, before
// the key is looked at, as the baseline does. limit is ours: the baseline has none.
func readJSONRequest(w http.ResponseWriter, r *http.Request, limit int64) (jsonBody, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		if _, tooLong := err.(*http.MaxBytesError); tooLong {
			writeError(w, apperr.PayloadTooLarge("upload"))
		} else {
			writeError(w, &detailError{Status: http.StatusBadRequest, Msg: "There was an error parsing the body"})
		}
		return jsonBody{}, false
	}
	if len(raw) == 0 {
		return jsonBody{}, true
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	main, sub, _ := strings.Cut(kind, "/")
	if main != "application" || (sub != "json" && !strings.HasSuffix(sub, "+json")) {
		return jsonBody{value: strings.ToValidUTF8(string(raw), "�"), present: true}, true
	}
	value, bad, readable := pyJSON(raw)
	switch {
	case !readable:
		writeError(w, &detailError{Status: http.StatusBadRequest, Msg: "There was an error parsing the body"})
		return jsonBody{}, false
	case bad != nil:
		writeValidation(w, []fieldError{{Type: "json_invalid", Loc: []any{"body", bad.pos}, Msg: "JSON decode error",
			Input: map[string]any{}, Ctx: map[string]any{"error": bad.msg}}})
		return jsonBody{}, false
	}
	return jsonBody{value: value, present: value != nil}, true
}
