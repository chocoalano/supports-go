package fields

import (
	"regexp"
	"strings"
)

// Port of app/services/ocr/fields/lexicon.py.

const (
	ModifierWeight = 0.3
	FuzzyMinLength = 5
)

// Groups defines the synonym concept groups in Indonesian and English.
// Each group's first element is its canonical concept name.
var Groups = [][]string{
	{"nama", "name", "nm"},
	{"tempat", "place", "tmp", "tmpt"},
	{"tanggal", "tgl", "date"},
	{"lahir", "kelahiran", "birth", "born"},
	{"umur", "usia", "age"},
	{"alamat", "address", "addr"},
	{"nomor", "no", "num", "number", "nr", "nmr", "nomer"},
	{
		"telepon",
		"telp",
		"tel",
		"phone",
		"telephone",
		"hp",
		"handphone",
		"ponsel",
		"mobile",
		"whatsapp",
		"wa",
		"faks",
		"fax",
	},
	{"email", "surel", "mail"},
	{"jumlah", "qty", "quantity", "kuantitas", "kuantiti", "jml", "banyaknya"},
	{"total", "jumlah", "jml"},
	{"harga", "price", "tarif", "hrg"},
	{"satuan", "unit", "uom"},
	{"pajak", "tax", "ppn", "vat"},
	{"diskon", "discount", "potongan"},
	{"pemasok", "supplier", "vendor", "penjual", "seller"},
	{"pelanggan", "customer", "pembeli", "buyer", "client", "klien", "konsumen"},
	{"pekerjaan", "occupation", "job", "profesi", "profession"},
	{"kelamin", "gender", "sex"},
	{"agama", "religion"},
	{"perkawinan", "marital", "kawin"},
	{"kewarganegaraan", "nationality", "citizenship"},
	{"berlaku", "valid", "validity", "expiry", "expire", "expiration", "kadaluarsa", "kedaluwarsa"},
	{"produk", "product", "barang", "item", "goods"},
	{"deskripsi", "description", "uraian", "keterangan"},
	{"faktur", "invoice"},
	{"tagihan", "bill", "billing"},
	{"perusahaan", "company", "firm", "instansi", "organisasi", "organization"},
	{"jabatan", "position", "title", "role"},
	{"pendidikan", "education"},
	{"institusi", "institution", "universitas", "university", "sekolah", "school", "kampus"},
	{"tahun", "year", "thn"},
	{"bulan", "month", "bln"},
	{"hari", "day"},
	{"dari", "from"},
	{"kepada", "to", "yth"},
	{"jenis", "type", "kind", "tipe"},
	{"kode", "code"},
	{"penandatangan", "signer", "signatory"},
	{"penerima", "recipient", "receiver", "consignee", "to"},
	{"pengirim", "sender", "shipper", "consignor", "from"},
	{"pengiriman", "delivery", "shipping", "shipment"},
	{"pembayaran", "payment"},
	{"pesanan", "order"},
	{"batch", "lot"},
	{"berat", "weight"},
	{"panjang", "length"},
	{"lebar", "width"},
	{"tinggi", "height"},
	{"mulai", "start", "begin", "from", "awal"},
	{"selesai", "end", "finish", "to", "until", "sampai", "hingga", "akhir"},
	{"kota", "city"},
	{"provinsi", "province"},
	{"negara", "country"},
	{"kodepos", "postal", "zip", "postcode"},
	{"catatan", "note", "notes", "memo"},
	{"serial", "seri"},
	{"merk", "brand", "merek", "make"},
	{"hasil", "result"},
	{"tujuan", "purpose", "destination"},
	{"periode", "period"},
}

// Expansions maps one written form that stands for several words.
var Expansions = map[string][]string{
	"ttl": {"tempat", "tanggal", "lahir"},
	"dob": {"tanggal", "lahir"},
}

// Stopwords are filler words dropped from phrases.
var Stopwords = map[string]bool{
	"yang":   true,
	"dan":    true,
	"atau":   true,
	"and":    true,
	"or":     true,
	"of":     true,
	"the":    true,
	"a":      true,
	"an":     true,
	"di":     true,
	"pada":   true,
	"in":     true,
	"on":     true,
	"at":     true,
	"untuk":  true,
	"for":    true,
	"dengan": true,
	"with":   true,
	"by":     true,
	"is":     true,
	"adalah": true,
}

// Modifiers qualify a name without changing what it names ("Nama Lengkap" is "Nama").
var Modifiers = map[string]bool{
	"lengkap":  true,
	"full":     true,
	"complete": true,
	"resmi":    true,
	"official": true,
}

var (
	lexConcepts map[string][]string
	lexMembers  map[string][]string
)

func init() {
	lexConcepts = make(map[string][]string, 256)
	lexMembers = make(map[string][]string, len(Groups))
	for _, group := range Groups {
		head := group[0]
		lexMembers[head] = group
		for _, word := range group {
			lexConcepts[word] = append(lexConcepts[word], head)
		}
	}
}

// pySpaceClass matches Python's Unicode-aware \s (all 29 code points where str.isspace() is true).
const pySpaceClass = `[\t\n\x0b\f\r\x1c-\x1f \x85\p{Z}]`

var (
	prepareSubtotalRE = regexp.MustCompile(`(?i)sub(?:` + pySpaceClass + `|[\-_])+total`)
	prepareEmailRE    = regexp.MustCompile(`(?i)e(?:` + pySpaceClass + `|-)+mail`)
	prepareRateRE     = regexp.MustCompile(`\(?` + pySpaceClass + `*\p{Nd}+(?:[.,]\p{Nd}+)?` + pySpaceClass + `*%` + pySpaceClass + `*\)?`)
	alternativesRE    = regexp.MustCompile(pySpaceClass + `+/` + pySpaceClass + `+`)
	wordRE            = regexp.MustCompile(`[a-z0-9]+`)
)

// Token represents one normalized word in a phrase with its synonym concepts and Dice weight.
// Port of app/services/ocr/fields/lexicon.py:Token.
type Token struct {
	Text     string
	Concepts []string
	Weight   float64
}

// Words returns the set of all words in this token's synonym groups plus its own text.
func (t Token) Words() map[string]bool {
	out := map[string]bool{t.Text: true}
	for _, concept := range t.Concepts {
		for _, member := range lexMembers[concept] {
			out[member] = true
		}
	}
	return out
}

func plainText(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r < 0x80 {
			b.WriteByte(byte(r))
			continue
		}
		if isNFKDEmpty(r) {
			continue
		}
		if mapped, ok := lookupNFKDRun(r); ok {
			b.WriteRune(mapped)
			continue
		}
		if s, ok := nfkdSingles[r]; ok {
			b.WriteString(s)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// splitCamel reproduces Python's re.compile(r"(?<=[a-z0-9])(?=[A-Z])").sub(" ", text).
func splitCamel(text string) string {
	var b strings.Builder
	b.Grow(len(text) + 8)
	var prev rune
	hasPrev := false
	for _, r := range text {
		if hasPrev && isASCIILowerOrDigit(prev) && r >= 'A' && r <= 'Z' {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		prev = r
		hasPrev = true
	}
	return b.String()
}

func isASCIILowerOrDigit(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
}

// casefoldForASCIIWords folds uppercase ASCII and the two non-ASCII code points
// whose Unicode casefold produces ASCII after NFKD ('ß' and 'ẞ' -> "ss").
func casefoldForASCIIWords(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteByte(byte(r - 'A' + 'a'))
		case r == 'ß' || r == 'ẞ':
			b.WriteString("ss")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// PhraseTokens tokenizes a field name or label: NFKD plain text, rate/compound prep,
// camelCase split, stopword removal, abbreviation expansion, and concept lookup.
// Port of app/services/ocr/fields/lexicon.py:phrase_tokens.
func PhraseTokens(phrase string) []Token {
	text := plainText(phrase)
	text = prepareSubtotalRE.ReplaceAllString(text, "subtotal")
	text = prepareEmailRE.ReplaceAllString(text, "email")
	text = prepareRateRE.ReplaceAllString(text, " ")
	text = splitCamel(text)
	folded := casefoldForASCIIWords(text)

	matches := wordRE.FindAllString(folded, -1)
	tokens := make([]Token, 0, len(matches))
	for _, word := range matches {
		if Stopwords[word] {
			continue
		}
		parts, ok := Expansions[word]
		if !ok {
			parts = []string{word}
		}
		for _, part := range parts {
			weight := 1.0
			if Modifiers[part] {
				weight = ModifierWeight
			}
			concepts, ok := lexConcepts[part]
			if !ok {
				concepts = []string{part}
			} else {
				cp := make([]string, len(concepts))
				copy(cp, concepts)
				concepts = cp
			}
			tokens = append(tokens, Token{
				Text:     part,
				Concepts: concepts,
				Weight:   weight,
			})
		}
	}
	return tokens
}

// editOK reports whether strings a and b are equal or within the fuzzy Levenshtein limit
// (1 for max length < 8, 2 for >= 8) when both have length >= FuzzyMinLength.
// Uses banded DP (|i-j| <= limit) which is mathematically identical to full DP for dist <= limit
// while remaining O(n) even on untrusted huge strings.
func editOK(a, b string) bool {
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if min(la, lb) < FuzzyMinLength {
		return false
	}
	limit := 1
	if max(la, lb) >= 8 {
		limit = 2
	}
	diff := la - lb
	if diff < 0 {
		diff = -diff
	}
	if diff > limit {
		return false
	}

	// Banded Levenshtein: only columns j in [i-limit, i+limit] can lie on a path of cost <= limit.
	// Width of band is at most 2*limit + 1 <= 5.
	const inf = 100
	prev := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		if j <= limit {
			prev[j] = j
		} else {
			prev[j] = inf
		}
	}
	curr := make([]int, lb+1)
	for i := 1; i <= la; i++ {
		lo := max(1, i-limit)
		hi := min(lb, i+limit)
		if i <= limit {
			curr[0] = i
		} else {
			curr[0] = inf
		}
		if lo > 1 {
			curr[lo-1] = inf
		}
		rowMin := curr[0]
		for j := lo; j <= hi; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			v := min(del, min(ins, sub))
			curr[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if hi < lb {
			curr[hi+1] = inf
		}
		if rowMin > limit {
			return false
		}
		prev, curr = curr, prev
	}
	return prev[lb] <= limit
}

func tokenMatch(a, b Token) bool {
	for _, ca := range a.Concepts {
		for _, cb := range b.Concepts {
			if ca == cb {
				return true
			}
		}
	}
	for word := range a.Words() {
		if editOK(word, b.Text) {
			return true
		}
	}
	return false
}

func tokenPairs(field, label []Token) (float64, float64) {
	used := make([]bool, len(label))
	var fieldWeight, labelWeight float64
	for _, tok := range field {
		for pos, other := range label {
			if !used[pos] && tokenMatch(tok, other) {
				used[pos] = true
				fieldWeight += tok.Weight
				labelWeight += other.Weight
				break
			}
		}
	}
	return fieldWeight, labelWeight
}

func sumWeights(tokens []Token) float64 {
	var total float64
	for _, t := range tokens {
		total += t.Weight
	}
	return total
}

// IsTelephoneField reports whether fieldName refers to a telephone number concept.
// Port of app/services/ocr/fields/lexicon.py:is_telephone_field.
func IsTelephoneField(fieldName string) bool {
	for _, tok := range PhraseTokens(strings.ReplaceAll(fieldName, "_", " ")) {
		for _, c := range tok.Concepts {
			if c == "telepon" {
				return true
			}
		}
	}
	return false
}

// Alternatives returns labelText, followed by each trimmed half if it is separated by ` / `.
// Port of app/services/ocr/fields/lexicon.py:alternatives.
func Alternatives(labelText string) []string {
	rawParts := alternativesRE.Split(labelText, -1)
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if s := pyStrip(p); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) > 1 {
		out := make([]string, 0, 1+len(parts))
		out = append(out, labelText)
		out = append(out, parts...)
		return out
	}
	return []string{labelText}
}

func similarityOne(fieldPhrase, labelText string) float64 {
	field, label := PhraseTokens(fieldPhrase), PhraseTokens(labelText)
	if len(field) == 0 || len(label) == 0 {
		return 0.0
	}
	sharedField, sharedLabel := tokenPairs(field, label)
	total := sumWeights(field) + sumWeights(label)
	return (sharedField + sharedLabel) / total
}

// Similarity returns the maximum weighted Dice similarity over all alternatives of labelText.
// Port of app/services/ocr/fields/lexicon.py:similarity.
func Similarity(fieldPhrase, labelText string) float64 {
	best := 0.0
	for i, alt := range Alternatives(labelText) {
		s := similarityOne(fieldPhrase, alt)
		if i == 0 || s > best {
			best = s
		}
	}
	return best
}

// Coverage returns the share of fieldPhrase's token weight found in text.
// Port of app/services/ocr/fields/lexicon.py:coverage.
func Coverage(fieldPhrase, text string) float64 {
	field, other := PhraseTokens(fieldPhrase), PhraseTokens(text)
	if len(field) == 0 {
		return 0.0
	}
	shared, _ := tokenPairs(field, other)
	return shared / sumWeights(field)
}

// LabelCoverage returns the share of labelText's token weight also present in fieldPhrase,
// maximized over Alternatives(labelText).
// Port of app/services/ocr/fields/lexicon.py:label_coverage.
func LabelCoverage(fieldPhrase, labelText string) float64 {
	one := func(text string) float64 {
		field, label := PhraseTokens(fieldPhrase), PhraseTokens(text)
		if len(field) == 0 || len(label) == 0 {
			return 0.0
		}
		_, shared := tokenPairs(field, label)
		return shared / sumWeights(label)
	}
	best := 0.0
	for i, alt := range Alternatives(labelText) {
		s := one(alt)
		if i == 0 || s > best {
			best = s
		}
	}
	return best
}

// CoveredBy reports whether every token of small is matched by a token in big.
// Port of app/services/ocr/fields/lexicon.py:covered_by.
func CoveredBy(small, big string) bool {
	first, second := PhraseTokens(small), PhraseTokens(big)
	if len(first) == 0 || len(second) == 0 {
		return false
	}
	shared, _ := tokenPairs(first, second)
	return shared >= sumWeights(first)
}

// Remainder returns the space-joined tokens of fieldPhrase not matched by labelText.
// Port of app/services/ocr/fields/lexicon.py:remainder.
func Remainder(fieldPhrase, labelText string) string {
	field, label := PhraseTokens(fieldPhrase), PhraseTokens(labelText)
	used := make([]bool, len(label))
	left := make([]string, 0, len(field))
	for _, tok := range field {
		matched := false
		for pos, other := range label {
			if !used[pos] && tokenMatch(tok, other) {
				used[pos] = true
				matched = true
				break
			}
		}
		if !matched {
			left = append(left, tok.Text)
		}
	}
	return strings.Join(left, " ")
}
