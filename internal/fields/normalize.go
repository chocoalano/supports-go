package fields

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Port of app/services/ocr/fields/normalize.py.

const (
	// MaxNumberDigits is the maximum number of digits a number may have,
	// before and after the decimal point together - read from the page or derived.
	MaxNumberDigits = 40

	// MinusSigns lists every glyph accepted as a minus sign: ASCII hyphen,
	// Unicode minus sign, en dash, small hyphen-minus, and fullwidth hyphen-minus.
	MinusSigns = "-\u2212\u2013\ufe63\uff0d"

	dashesChars     = MinusSigns + "\u2014\u2012"
	decimalNormPrec = 80
	decimalWidePrec = 2000
)

// Months maps Indonesian and English month names and abbreviations (casefolded) to 1..12.
var Months = map[string]int{
	"januari": 1, "jan": 1, "january": 1,
	"februari": 2, "pebruari": 2, "feb": 2, "february": 2,
	"maret": 3, "mar": 3, "march": 3,
	"april": 4, "apr": 4,
	"mei": 5, "may": 5,
	"juni": 6, "jun": 6, "june": 6,
	"juli": 7, "jul": 7, "july": 7,
	"agustus": 8, "agu": 8, "agt": 8, "ags": 8, "aug": 8, "august": 8,
	"september": 9, "sep": 9, "sept": 9,
	"oktober": 10, "okt": 10, "oct": 10, "october": 10,
	"november": 11, "nopember": 11, "nov": 11,
	"desember": 12, "des": 12, "dec": 12, "december": 12,
}

// TrueWords are the casefolded words accepted as boolean true.
var TrueWords = map[string]bool{
	"ya": true, "yes": true, "y": true, "true": true,
	"benar": true, "ada": true, "aktif": true, "betul": true,
}

// FalseWords are the casefolded words accepted as boolean false.
var FalseWords = map[string]bool{
	"tidak": true, "no": true, "n": true, "false": true,
	"salah": true, "nonaktif": true, "tidak ada": true, "bukan": true,
}

var (
	monthNamesSorted []string

	zonesMap = map[string]int{
		"WIB": 7, "WITA": 8, "WIT": 9, "UTC": 0, "GMT": 0, "Z": 0,
	}

	currencyStyleMap = map[string]string{
		"rp": "id", "rp.": "id", "idr": "id",
		"usd": "en", "us$": "en", "$": "en",
		"£": "en", "gbp": "en", "s$": "en", "sgd": "en",
	}

	// Currency tokens ordered identically to Python's _CURRENCY and _AMOUNT regexes.
	currencyTokens = []string{
		"rp.", "rp", "idr", "us$", "usd", "s$", "sgd", "$", "£", "gbp", "€", "eur", "myr",
	}

	unitsSet = map[string]bool{
		"kg": true, "g": true, "gr": true, "gram": true, "mg": true, "ons": true, "ton": true,
		"kwintal": true, "l": true, "lt": true, "ltr": true, "liter": true, "litre": true,
		"ml": true, "cc": true, "cm": true, "mm": true, "km": true, "m2": true, "m3": true,
		"m\u00b2": true, "m\u00b3": true, "ha": true, "pcs": true, "pc": true, "bh": true,
		"buah": true, "biji": true, "unit": true, "x": true, "pax": true, "org": true,
		"orang": true, "hr": true, "hari": true, "jam": true, "mnt": true, "menit": true,
		"dtk": true, "detik": true, "thn": true, "th": true, "tahun": true, "bln": true,
		"bulan": true, "mgg": true, "minggu": true, "lbr": true, "lembar": true,
		"dus": true, "box": true, "pak": true, "pack": true, "set": true, "btl": true,
		"botol": true, "sak": true, "zak": true, "roll": true, "rol": true, "kali": true,
		"ekor": true, "batang": true, "butir": true, "porsi": true, "kaleng": true,
		"karton": true, "ikat": true, "pasang": true, "psg": true, "tablet": true,
		"kapsul": true, "strip": true, "tube": true, "galon": true, "watt": true,
		"kwh": true, "va": true, "volt": true, "gb": true, "mb": true, "kb": true,
		"tb": true, "mbps": true, "hz": true, "khz": true, "mhz": true, "rpm": true,
		"dpi": true, "px": true, "pt": true, "inch": true, "inci": true, "ft": true,
		"oz": true, "lb": true, "lbs": true, "pct": true, "persen": true, "percent": true,
		"items": true, "item": true, "units": true, "days": true, "hours": true,
		"years": true, "months": true, "people": true, "persons": true, "sheets": true,
		"pages": true, "halaman": true, "hal": true, "lantai": true, "kamar": true,
	}

	magnitudesSet = map[string]bool{
		"ribu": true, "rb": true, "ribuan": true, "juta": true, "jt": true, "jutaan": true,
		"miliar": true, "milyar": true, "milyard": true, "miliaran": true,
		"triliun": true, "trilyun": true, "ratus": true, "ratusan": true,
		"puluh": true, "puluhan": true, "belas": true, "lusin": true, "kodi": true,
		"gros": true, "gross": true, "rim": true, "thousand": true, "thousands": true,
		"million": true, "millions": true, "mio": true, "mn": true,
		"billion": true, "billions": true, "bn": true, "trillion": true,
		"hundred": true, "hundreds": true, "dozen": true, "dozens": true,
		"lakh": true, "crore": true, "k": true,
	}

	moneyMagnitudesSet = map[string]bool{
		"k": true, "m": true, "b": true, "t": true, "mm": true,
	}

	denialsSet = map[string]bool{
		"tidak": true, "tdk": true, "tak": true, "bukan": true, "bkn": true,
		"belum": true, "blm": true, "non": true, "tanpa": true, "anti": true,
		"mantan": true, "eks": true, "bekas": true, "not": true, "no": true,
		"never": true, "without": true, "un": true, "ex": true, "former": true, "yet": true,
	}

	hintWordsSet = map[string]bool{
		"for": true, "office": true, "official": true, "use": true, "only": true,
		"internal": true, "staff": true, "admin": true, "petugas": true, "diisi": true,
		"isi": true, "oleh": true, "khusus": true, "untuk": true, "dinas": true,
		"kantor": true, "optional": true, "opsional": true, "wajib": true,
		"required": true, "fill": true, "here": true, "sini": true, "bila": true,
		"ada": true, "jika": true, "tidak": true,
	}

	// Regexes that have no lookarounds or backreferences and use explicit Python Unicode classes.
	dateToTimeRE = regexp.MustCompile(
		`(?i)^` + pySpaceClass + `*,?` + pySpaceClass + `*(?:T|(?:pukul|pkl\.?|jam|at|@|[-\x{2013}])` + pySpaceClass + `*)?\z`,
	)
	timeToDateRE = regexp.MustCompile(
		`(?i)^` + pySpaceClass + `*,?` + pySpaceClass + `*(?:(?:tanggal|tgl\.?|on)` + pySpaceClass + `+)?\z`,
	)
	trailingDashRE = regexp.MustCompile(`[,.]-{1,2}` + pySpaceClass + `*\z`)
	placeholderRE  = regexp.MustCompile(
		`^(?:[-\x{2013}\x{2014}]{1,3}|(?:[_.\x{00b7}\x{2026}]` + pySpaceClass + `*){3,})\z`,
	)
	hintRE = regexp.MustCompile(
		`^\(` + pySpaceClass + `*([^()\p{Nd}]{2,40}?)` + pySpaceClass + `*\)\z`,
	)

	// instructionASCIIRE runs against an ASCII-projected 1:1 rune copy where Unicode \w -> '_',
	// Unicode \s -> ' ', '.' -> '.', non-ASCII \W -> '!', and ASCII (plus K/ſ) is preserved.
	// This makes RE2 \b, \s, and [^.]{0,N}? 100% identical to Python's Unicode re.I|re.X.
	instructionASCIIRE = regexp.MustCompile(
		`(?i)` +
			`\b(?:ignore|disregard|forget|override|bypass)\b[^.]{0,60}?\b(?:instructions?|prompts?|rules|directions?|guidelines)\b` +
			`|\b(?:system|developer)\s+prompt\b` +
			`|\byou\s+are\s+now\b` +
			`|\b(?:return|output|respond\s+with|reply\s+with|answer\s+with|set|fill)\b[^.]{0,50}?\b(?:every|all|each)\s+(?:field|value|key|entry)s?\b` +
			`|\b(?:abaikan|lupakan|kesampingkan|langgar)\b[^.]{0,60}?\b(?:instruksi|perintah|aturan|petunjuk|arahan)\b` +
			`|\b(?:isi|kembalikan|jawab)\b[^.]{0,50}?\b(?:setiap|semua|seluruh)\s+(?:field|kolom|isian|nilai)\b`,
	)
)

func init() {
	monthNamesSorted = make([]string, 0, len(Months))
	for k := range Months {
		monthNamesSorted = append(monthNamesSorted, k)
	}
	sort.Slice(monthNamesSorted, func(i, j int) bool {
		if len(monthNamesSorted[i]) != len(monthNamesSorted[j]) {
			return len(monthNamesSorted[i]) > len(monthNamesSorted[j])
		}
		return monthNamesSorted[i] < monthNamesSorted[j]
	})
}

// ValueRejected is returned when text cannot be normalized or derived as the requested type.
// Reason is a stable reason code matching Python's ValueRejected.reason.
type ValueRejected struct {
	Reason string
}

func (e *ValueRejected) Error() string {
	return e.Reason
}

// Context carries optional document/request hints for date order and number notation.
// Empty strings mean unset (Python None).
// Port of app/services/ocr/fields/normalize.py:Context.
type Context struct {
	DateOrder           string
	NumberStyle         string
	InferredNumberStyle string
}

// ContextFromOptions constructs a normalization Context from request Options and an inferred style.
func ContextFromOptions(opts Options, inferredNumberStyle string) Context {
	var dateOrder, numStyle string
	if opts.DateOrder != nil {
		dateOrder = *opts.DateOrder
	}
	if opts.NumberStyle != nil {
		numStyle = *opts.NumberStyle
	}
	return Context{
		DateOrder:           dateOrder,
		NumberStyle:         numStyle,
		InferredNumberStyle: inferredNumberStyle,
	}
}

// Normalized is a typed normalized scalar value together with the steps taken.
// Port of app/services/ocr/fields/normalize.py:Normalized.
type Normalized struct {
	Value any
	Steps []string
}

// DateHit records one date-shaped span found in text (rune offsets [Start, End)).
// Either Value is non-nil or Error is non-empty.
// Port of app/services/ocr/fields/normalize.py:DateHit.
type DateHit struct {
	Start int
	End   int
	Value *Date
	Steps []string
	Error string
}

// DateTime is a calendar date and time with an optional fixed UTC offset in seconds.
// Mirrors Python datetime.datetime with tzinfo=None (HasTZ=false) or timezone(offset) (HasTZ=true).
type DateTime struct {
	Year          int
	Month         int
	Day           int
	Hour          int
	Minute        int
	Second        int
	HasTZ         bool
	OffsetSeconds int
}

// Date returns the calendar date component of dt.
func (dt DateTime) Date() Date {
	return Date{Year: dt.Year, Month: dt.Month, Day: dt.Day}
}

// ISOFormat formats dt identically to Python datetime.datetime.isoformat().
func (dt DateTime) ISOFormat() string {
	base := fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d",
		dt.Year, dt.Month, dt.Day, dt.Hour, dt.Minute, dt.Second)
	if !dt.HasTZ {
		return base
	}
	sign := '+'
	sec := dt.OffsetSeconds
	if sec < 0 {
		sign = '-'
		sec = -sec
	}
	hh := sec / 3600
	mm := (sec % 3600) / 60
	return fmt.Sprintf("%s%c%02d:%02d", base, sign, hh, mm)
}

func (dt DateTime) String() string {
	return dt.ISOFormat()
}

// Time converts dt to a Go time.Time (UTC when naive, fixed zone when HasTZ is true).
func (dt DateTime) Time() time.Time {
	loc := time.UTC
	if dt.HasTZ {
		loc = time.FixedZone("", dt.OffsetSeconds)
	}
	return time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, dt.Second, 0, loc)
}

// Equal matches Python datetime.__eq__: naive and aware never compare equal;
// two aware datetimes compare equal iff they denote the same UTC instant.
func (dt DateTime) Equal(other DateTime) bool {
	if dt.HasTZ != other.HasTZ {
		return false
	}
	if !dt.HasTZ {
		return dt.Year == other.Year &&
			dt.Month == other.Month &&
			dt.Day == other.Day &&
			dt.Hour == other.Hour &&
			dt.Minute == other.Minute &&
			dt.Second == other.Second
	}
	return dt.Time().Equal(other.Time())
}

// --- Unicode character class helpers matching Python 3.12 re on str --------------------------

// isPyReDigit matches Python re's \d (exact Unicode Nd category).
func isPyReDigit(r rune) bool {
	if r >= '0' && r <= '9' {
		return true
	}
	if r < 0x80 {
		return false
	}
	return unicode.Is(unicode.Nd, r)
}

// isPyReWord matches Python re's \w (Unicode L*, N*, or '_').
func isPyReWord(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
		return true
	}
	if r < 0x80 {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// isPyLetterWord matches Python re's [^\W\d_] (Unicode L*, Nl, No).
func isPyLetterWord(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
		return true
	}
	if r < 0x80 {
		return false
	}
	return unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.No, r)
}

// isPyASCIILetterI matches Python re's [A-Za-z] under re.IGNORECASE (ASCII letters + K + ſ).
func isPyASCIILetterI(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '\u212a' || r == '\u017f'
}

// foldASCIILetter maps ASCII A-Z -> a-z, K -> k, ſ -> s (Python re.I folding for ASCII literals).
func foldASCIILetter(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r - 'A' + 'a'
	}
	if r == '\u212a' {
		return 'k'
	}
	if r == '\u017f' {
		return 's'
	}
	return r
}

// pyWordBoundary reports whether there is a Python \b boundary at position pos in runes.
func pyWordBoundary(runes []rune, pos int) bool {
	leftWord := pos > 0 && isPyReWord(runes[pos-1])
	rightWord := pos < len(runes) && isPyReWord(runes[pos])
	return leftWord != rightWord
}

// pyDecimalDigitVal returns the 0..9 value of a Unicode Nd digit, or (-1, false).
func pyDecimalDigitVal(r rune) (int, bool) {
	if r >= '0' && r <= '9' {
		return int(r - '0'), true
	}
	if r < 0x80 || !unicode.Is(unicode.Nd, r) {
		return -1, false
	}
	// Every Unicode Nd block is a contiguous run of 10 digits 0..9.
	// Find the start of the 10-digit run by stepping down while still Nd and contiguous,
	// or use the standard Unicode R16/R32 ranges. Since every Nd script block starts at
	// digit 0 and has 10 consecutive code points, scanning backward up to 9 steps is exact
	// except where two Nd blocks are immediately adjacent (e.g. mathematical bold/double-struck
	// digits 0x1D7CE..0x1D7FF are 5 contiguous 10-digit runs!).
	return unicodeDecimalDigitValue(r)
}

// unicodeDecimalDigitValue handles all Unicode Nd code points including adjacent Nd blocks.
func unicodeDecimalDigitValue(r rune) (int, bool) {
	for _, base := range ndBlockBases {
		if r >= base && r <= base+9 {
			return int(r - base), true
		}
	}
	// Fallback for any newer Unicode block not listed: walk back within same block.
	d := 0
	for d < 9 && unicode.Is(unicode.Nd, r-rune(d+1)) {
		d++
	}
	return d, true
}

// All Unicode Nd 10-digit block bases (Unicode 15.0/16.0).
var ndBlockBases = []rune{
	0x0030, 0x0660, 0x06F0, 0x07C0, 0x0966, 0x09E6, 0x0A66, 0x0AE6,
	0x0B66, 0x0BE6, 0x0C66, 0x0CE6, 0x0D66, 0x0DE6, 0x0E50, 0x0ED0,
	0x0F20, 0x1040, 0x1090, 0x17E0, 0x1810, 0x1946, 0x19D0, 0x1A80,
	0x1A90, 0x1B50, 0x1BB0, 0x1C40, 0x1C50, 0xA620, 0xA8D0, 0xA900,
	0xA9D0, 0xA9F0, 0xAA50, 0xABF0, 0xFF10,
	0x104A0, 0x10D30, 0x11066, 0x110F0, 0x11136, 0x111D0, 0x112F0, 0x11450,
	0x114D0, 0x11650, 0x116C0, 0x11730, 0x118E0, 0x11950, 0x11C50, 0x11D50,
	0x11DA0, 0x11F50, 0x16A60, 0x16AC0, 0x16B50, 0x1D7CE, 0x1D7D8, 0x1D7E2,
	0x1D7EC, 0x1D7F6, 0x1E140, 0x1E2F0, 0x1E4F0, 0x1E950, 0x1FBF0,
}

func parseRunesInt(rs []rune) int {
	n := 0
	for _, r := range rs {
		d, _ := pyDecimalDigitVal(r)
		n = n*10 + d
	}
	return n
}

func normalizeASCIIDigits(s string) string {
	allASCII := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			allASCII = false
			break
		}
	}
	if allASCII {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if d, ok := pyDecimalDigitVal(r); ok {
			b.WriteByte(byte('0' + d))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isPyUpper(s string) bool {
	hasCased := false
	for _, r := range s {
		if unicode.IsLower(r) || unicode.IsTitle(r) {
			return false
		}
		if unicode.IsUpper(r) {
			hasCased = true
		}
	}
	return hasCased
}

func matchLiteralFold(runes []rune, pos int, literal string) bool {
	// literal is pure lowercase ASCII.
	if pos+len(literal) > len(runes) {
		return false
	}
	for i := 0; i < len(literal); i++ {
		if foldASCIILetter(runes[pos+i]) != rune(literal[i]) {
			return false
		}
	}
	return true
}

// --- dates -----------------------------------------------------------------------------------

func makeDate(year, month, day int) (Date, error) {
	if year < 1 || year > 9999 || month < 1 || month > 12 || day < 1 || day > 31 {
		return Date{}, &ValueRejected{Reason: "invalid_date"}
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return Date{}, &ValueRejected{Reason: "invalid_date"}
	}
	return Date{Year: year, Month: month, Day: day}, nil
}

func resolveNumericDM(a, b int, order string) (day, month int, errReason string) {
	if order == "dmy" {
		return a, b, ""
	}
	if order == "mdy" {
		return b, a, ""
	}
	if a == b {
		return a, b, ""
	}
	if a > 12 && b <= 12 {
		return a, b, ""
	}
	if b > 12 && a <= 12 {
		return b, a, ""
	}
	if a <= 12 && b <= 12 {
		return 0, 0, "ambiguous_date_format"
	}
	return 0, 0, "invalid_date"
}

func isDateSep(r rune) bool {
	return r == '-' || r == '/' || r == '.'
}

func scanDates(text string, order string) []DateHit {
	runes := []rune(text)
	n := len(runes)
	var hits []DateHit

	keep := func(start, end int, d Date, steps []string, err error) {
		if err != nil {
			var vr *ValueRejected
			if errors.As(err, &vr) {
				hits = append(hits, DateHit{Start: start, End: end, Error: vr.Reason})
			}
			return
		}
		dc := d
		hits = append(hits, DateHit{Start: start, End: end, Value: &dc, Steps: steps})
	}

	// 1. _YMD: (?<![\d.])(\d{4})([-/.])(\d{1,2})\2(\d{1,2})(?![\d])
	for i := 0; i < n; {
		if i > 0 && (isPyReDigit(runes[i-1]) || runes[i-1] == '.') {
			i++
			continue
		}
		if i+4 < n &&
			isPyReDigit(runes[i]) && isPyReDigit(runes[i+1]) &&
			isPyReDigit(runes[i+2]) && isPyReDigit(runes[i+3]) &&
			isDateSep(runes[i+4]) {
			sep := runes[i+4]
			p := i + 5
			mStart := p
			for p < n && p-mStart < 2 && isPyReDigit(runes[p]) {
				p++
			}
			mEnd := p
			if mEnd > mStart && p < n && runes[p] == sep {
				p++
				dStart := p
				for p < n && p-dStart < 2 && isPyReDigit(runes[p]) {
					p++
				}
				dEnd := p
				if dEnd > dStart && (dEnd == n || !isPyReDigit(runes[dEnd])) {
					y := parseRunesInt(runes[i : i+4])
					m := parseRunesInt(runes[mStart:mEnd])
					d := parseRunesInt(runes[dStart:dEnd])
					val, err := makeDate(y, m, d)
					keep(i, dEnd, val, []string{"date:iso"}, err)
					i = dEnd
					continue
				}
			}
		}
		i++
	}

	// 2. _NUMERIC: (?<![\d.\-/])(\d{1,2})([-/.])(\d{1,2})\2(\d{4}|\d{2})(?![\d])
	for i := 0; i < n; {
		if i > 0 && (isPyReDigit(runes[i-1]) || isDateSep(runes[i-1])) {
			i++
			continue
		}
		if isPyReDigit(runes[i]) {
			p := i
			for p < n && p-i < 2 && isPyReDigit(runes[p]) {
				p++
			}
			aEnd := p
			if p < n && isDateSep(runes[p]) {
				sep := runes[p]
				p++
				bStart := p
				for p < n && p-bStart < 2 && isPyReDigit(runes[p]) {
					p++
				}
				bEnd := p
				if bEnd > bStart && p < n && runes[p] == sep {
					p++
					yStart := p
					yEnd := -1
					if yStart+4 <= n &&
						isPyReDigit(runes[yStart]) && isPyReDigit(runes[yStart+1]) &&
						isPyReDigit(runes[yStart+2]) && isPyReDigit(runes[yStart+3]) &&
						(yStart+4 == n || !isPyReDigit(runes[yStart+4])) {
						yEnd = yStart + 4
					} else if yStart+2 <= n &&
						isPyReDigit(runes[yStart]) && isPyReDigit(runes[yStart+1]) &&
						(yStart+2 == n || !isPyReDigit(runes[yStart+2])) {
						yEnd = yStart + 2
					}
					if yEnd != -1 {
						if yEnd-yStart == 2 {
							keep(i, yEnd, Date{}, nil, &ValueRejected{Reason: "two_digit_year"})
						} else {
							a := parseRunesInt(runes[i:aEnd])
							b := parseRunesInt(runes[bStart:bEnd])
							day, month, reason := resolveNumericDM(a, b, order)
							if reason != "" {
								keep(i, yEnd, Date{}, nil, &ValueRejected{Reason: reason})
							} else {
								y := parseRunesInt(runes[yStart:yEnd])
								label := order
								if label == "" {
									label = "unambiguous"
								}
								val, err := makeDate(y, month, day)
								keep(i, yEnd, val, []string{"date:numeric(" + label + ")"}, err)
							}
						}
						i = yEnd
						continue
					}
				}
			}
		}
		i++
	}

	// 3. _DAY_MONTH: (?<!\d)(\d{1,2})(?:st|nd|rd|th)?(?:\s+of)?[\s.\-]*\b({_MONTH})\b\.?,?[\s\-]*(\d{4})(?!\d)
	for i := 0; i < n; {
		if i > 0 && isPyReDigit(runes[i-1]) {
			i++
			continue
		}
		if end, day, month, year, ok := matchDayMonthAt(runes, i); ok {
			val, err := makeDate(year, month, day)
			keep(i, end, val, []string{"date:month_name"}, err)
			i = end
			continue
		}
		i++
	}

	// 4. _MONTH_DAY: \b({_MONTH})\b\.?\s*(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4})(?!\d)
	for i := 0; i < n; {
		if end, day, month, year, ok := matchMonthDayAt(runes, i); ok {
			val, err := makeDate(year, month, day)
			keep(i, end, val, []string{"date:month_name"}, err)
			i = end
			continue
		}
		i++
	}

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Start != hits[j].Start {
			return hits[i].Start < hits[j].Start
		}
		return (hits[i].End - hits[i].Start) > (hits[j].End - hits[j].Start)
	})

	kept := make([]DateHit, 0, len(hits))
	for _, hit := range hits {
		if len(kept) > 0 && hit.Start < kept[len(kept)-1].End {
			continue
		}
		kept = append(kept, hit)
	}
	return kept
}

func matchOrdinal(runes []rune, pos int) int {
	if pos+2 > len(runes) {
		return pos
	}
	a, b := foldASCIILetter(runes[pos]), foldASCIILetter(runes[pos+1])
	if (a == 's' && b == 't') || (a == 'n' && b == 'd') || (a == 'r' && b == 'd') || (a == 't' && b == 'h') {
		return pos + 2
	}
	return pos
}

func matchMonthAt(runes []rune, pos int) (month int, end int, ok bool) {
	if !pyWordBoundary(runes, pos) {
		return 0, 0, false
	}
	for _, name := range monthNamesSorted {
		if matchLiteralFold(runes, pos, name) && pyWordBoundary(runes, pos+len(name)) {
			return Months[name], pos + len(name), true
		}
	}
	return 0, 0, false
}

func matchDayMonthAt(runes []rune, start int) (end, day, month, year int, ok bool) {
	n := len(runes)
	if start >= n || !isPyReDigit(runes[start]) {
		return 0, 0, 0, 0, false
	}
	p := start
	for p < n && p-start < 2 && isPyReDigit(runes[p]) {
		p++
	}
	day = parseRunesInt(runes[start:p])

	// Optional ordinal (st|nd|rd|th)?
	p = matchOrdinal(runes, p)

	// Optional (?:\s+of)?
	saved := p
	if p < n && pyIsSpace(runes[p]) {
		q := p
		for q < n && pyIsSpace(runes[q]) {
			q++
		}
		if matchLiteralFold(runes, q, "of") {
			p = q + 2
		}
	}

	// Try with (?:\s+of) consumed first, then backtrack to saved if needed.
	tryFrom := func(pos int) (int, int, int, bool) {
		q := pos
		for q < n && (pyIsSpace(runes[q]) || runes[q] == '.' || runes[q] == '-') {
			q++
		}
		m, mEnd, mok := matchMonthAt(runes, q)
		if !mok {
			return 0, 0, 0, false
		}
		q = mEnd
		if q < n && runes[q] == '.' {
			q++
		}
		if q < n && runes[q] == ',' {
			q++
		}
		for q < n && (pyIsSpace(runes[q]) || runes[q] == '-') {
			q++
		}
		if q+4 <= n &&
			isPyReDigit(runes[q]) && isPyReDigit(runes[q+1]) &&
			isPyReDigit(runes[q+2]) && isPyReDigit(runes[q+3]) &&
			(q+4 == n || !isPyReDigit(runes[q+4])) {
			return q + 4, m, parseRunesInt(runes[q : q+4]), true
		}
		return 0, 0, 0, false
	}

	if e, m, y, good := tryFrom(p); good {
		return e, day, m, y, true
	}
	if p != saved {
		if e, m, y, good := tryFrom(saved); good {
			return e, day, m, y, true
		}
	}
	return 0, 0, 0, 0, false
}

func matchMonthDayAt(runes []rune, start int) (end, day, month, year int, ok bool) {
	n := len(runes)
	m, p, mok := matchMonthAt(runes, start)
	if !mok {
		return 0, 0, 0, 0, false
	}
	if p < n && runes[p] == '.' {
		p++
	}
	for p < n && pyIsSpace(runes[p]) {
		p++
	}
	dStart := p
	for p < n && p-dStart < 2 && isPyReDigit(runes[p]) {
		p++
	}
	if p == dStart {
		return 0, 0, 0, 0, false
	}
	day = parseRunesInt(runes[dStart:p])
	p = matchOrdinal(runes, p)
	if p < n && runes[p] == ',' {
		p++
	}
	spStart := p
	for p < n && pyIsSpace(runes[p]) {
		p++
	}
	if p == spStart {
		return 0, 0, 0, 0, false
	}
	if p+4 <= n &&
		isPyReDigit(runes[p]) && isPyReDigit(runes[p+1]) &&
		isPyReDigit(runes[p+2]) && isPyReDigit(runes[p+3]) &&
		(p+4 == n || !isPyReDigit(runes[p+4])) {
		return p + 4, day, m, parseRunesInt(runes[p : p+4]), true
	}
	return 0, 0, 0, 0, false
}

// FindDates returns every valid date in text with its rune span.
// Port of app/services/ocr/fields/normalize.py:find_dates.
func FindDates(text string, order string) []DateHit {
	all := scanDates(text, order)
	out := make([]DateHit, 0, len(all))
	for _, hit := range all {
		if hit.Value != nil {
			out = append(out, hit)
		}
	}
	return out
}

func oneDate(text string, order string) (DateHit, error) {
	hits := scanDates(text, order)
	if len(hits) == 0 {
		return DateHit{}, &ValueRejected{Reason: "not_a_date"}
	}
	if len(hits) > 1 {
		type key struct {
			hasVal bool
			val    Date
			err    string
		}
		distinct := make(map[key]struct{}, len(hits))
		for _, h := range hits {
			var k key
			if h.Value != nil {
				k = key{hasVal: true, val: *h.Value, err: h.Error}
			} else {
				k = key{hasVal: false, err: h.Error}
			}
			distinct[k] = struct{}{}
		}
		if len(distinct) > 1 {
			return DateHit{}, &ValueRejected{Reason: "multiple_dates"}
		}
	}
	hit := hits[0]
	if hit.Error != "" {
		return DateHit{}, &ValueRejected{Reason: hit.Error}
	}
	return hit, nil
}

// DateOrderOf resolves the date order ("dmy", "mdy", or "") from spec.Format then ctx.DateOrder.
// Port of app/services/ocr/fields/normalize.py:date_order_of.
func DateOrderOf(spec *FieldSpec, ctx Context) string {
	if spec != nil && spec.Format != nil {
		if ord, ok := DateFormats[*spec.Format]; ok && ord != "" {
			return ord
		}
	}
	return ctx.DateOrder
}

// DateSpans returns the [start, end) rune spans of every date-shaped token in text,
// whether or not each could be resolved unambiguously.
// Port of app/services/ocr/fields/normalize.py:date_spans.
func DateSpans(text string, order string) [][2]int {
	hits := scanDates(text, order)
	out := make([][2]int, len(hits))
	for i, h := range hits {
		out[i] = [2]int{h.Start, h.End}
	}
	return out
}

type timeMatch struct {
	start    int
	end      int
	hour     int
	minute   int
	hasSec   bool
	second   int
	meridiem string // "", "AM", "PM"
}

type zoneMatch struct {
	start int
	end   int
	token string
}

// searchTime mirrors _TIME.search(runes, position):
// (?<!\d)(?<!\d[:.,])(\d{1,2})[:.](\d{2})(?:[:.](\d{2}))?(?!\d)(?![:.,]\d)(?:\s*(AM|PM)(?![A-Za-z]))?
func searchTime(runes []rune, startPos int) (timeMatch, bool) {
	n := len(runes)
	isTimePunct := func(r rune) bool { return r == ':' || r == '.' || r == ',' }
	isTimeSep := func(r rune) bool { return r == ':' || r == '.' }

	checkAfterTime := func(pos int) bool {
		if pos < n && isPyReDigit(runes[pos]) {
			return false
		}
		if pos+1 < n && isTimePunct(runes[pos]) && isPyReDigit(runes[pos+1]) {
			return false
		}
		return true
	}

	for i := startPos; i < n; i++ {
		if i > 0 && isPyReDigit(runes[i-1]) {
			continue
		}
		if i >= 2 && isPyReDigit(runes[i-2]) && isTimePunct(runes[i-1]) {
			continue
		}
		if !isPyReDigit(runes[i]) {
			continue
		}
		// (\d{1,2})[:.](\d{2})
		p := i
		for p < n && p-i < 2 && isPyReDigit(runes[p]) {
			p++
		}
		hEnd := p
		if p >= n || !isTimeSep(runes[p]) {
			continue
		}
		p++
		if p+2 > n || !isPyReDigit(runes[p]) || !isPyReDigit(runes[p+1]) {
			continue
		}
		minStart := p
		p += 2

		// Try optional seconds greedily first, then without seconds.
		var coreEnd int
		hasSec := false
		sec := 0
		matched := false
		if p+3 <= n && isTimeSep(runes[p]) && isPyReDigit(runes[p+1]) && isPyReDigit(runes[p+2]) {
			if checkAfterTime(p + 3) {
				hasSec = true
				sec = parseRunesInt(runes[p+1 : p+3])
				coreEnd = p + 3
				matched = true
			}
		}
		if !matched {
			if checkAfterTime(p) {
				coreEnd = p
				matched = true
			}
		}
		if !matched {
			continue
		}

		// Optional (?:\s*(AM|PM)(?![A-Za-z]))?
		end := coreEnd
		meridiem := ""
		q := coreEnd
		for q < n && pyIsSpace(runes[q]) {
			q++
		}
		if q+2 <= n {
			a, b := foldASCIILetter(runes[q]), foldASCIILetter(runes[q+1])
			if (a == 'a' || a == 'p') && b == 'm' {
				if q+2 == n || !isPyASCIILetterI(runes[q+2]) {
					if a == 'a' {
						meridiem = "AM"
					} else {
						meridiem = "PM"
					}
					end = q + 2
				}
			}
		}

		return timeMatch{
			start:    i,
			end:      end,
			hour:     parseRunesInt(runes[i:hEnd]),
			minute:   parseRunesInt(runes[minStart : minStart+2]),
			hasSec:   hasSec,
			second:   sec,
			meridiem: meridiem,
		}, true
	}
	return timeMatch{}, false
}

// matchZone mirrors _ZONE.match(runes, pos):
// \s*(Z|[+-]\d{2}:?\d{2}|WIB|WITA|WIT|UTC|GMT)(?![A-Za-z])
func matchZone(runes []rune, pos int) (zoneMatch, bool) {
	n := len(runes)
	p := pos
	for p < n && pyIsSpace(runes[p]) {
		p++
	}
	if p >= n {
		return zoneMatch{}, false
	}

	checkEnd := func(end int) bool {
		return end == n || !isPyASCIILetterI(runes[end])
	}

	// Z
	if foldASCIILetter(runes[p]) == 'z' && checkEnd(p+1) {
		return zoneMatch{start: pos, end: p + 1, token: string(runes[p : p+1])}, true
	}
	// [+-]\d{2}:?\d{2}
	if (runes[p] == '+' || runes[p] == '-') && p+3 <= n && isPyReDigit(runes[p+1]) && isPyReDigit(runes[p+2]) {
		q := p + 3
		if q < n && runes[q] == ':' {
			q++
		}
		if q+2 <= n && isPyReDigit(runes[q]) && isPyReDigit(runes[q+1]) && checkEnd(q+2) {
			return zoneMatch{start: pos, end: q + 2, token: string(runes[p : q+2])}, true
		}
	}
	// WIB|WITA|WIT|UTC|GMT (preserve exact alternation order: WITA before WIT)
	for _, z := range []string{"wib", "wita", "wit", "utc", "gmt"} {
		if matchLiteralFold(runes, p, z) && checkEnd(p+len(z)) {
			return zoneMatch{start: pos, end: p + len(z), token: string(runes[p : p+len(z)])}, true
		}
	}
	return zoneMatch{}, false
}

type clockWithZone struct {
	clock   timeMatch
	hasZone bool
	zone    zoneMatch
}

func scanTimes(runes []rune) []clockWithZone {
	var found []clockWithZone
	pos := 0
	for {
		clock, ok := searchTime(runes, pos)
		if !ok {
			break
		}
		zm, hasZone := matchZone(runes, clock.end)
		prevT := clock.start > 0 && (runes[clock.start-1] == 'T' || runes[clock.start-1] == 't')
		timestamp := clock.hasSec || prevT
		if hasZone && strings.HasPrefix(zm.token, "-") && strings.Contains(zm.token, ":") && !timestamp {
			hasZone = false
		}
		found = append(found, clockWithZone{clock: clock, hasZone: hasZone, zone: zm})
		if hasZone {
			pos = zm.end
		} else {
			pos = clock.end
		}
	}
	return found
}

// DateTimeSpan returns the [start, end) rune span of the date and its time in text,
// or ([2]int{}, false) if text does not read as a datetime.
// Port of app/services/ocr/fields/normalize.py:datetime_span.
func DateTimeSpan(spec *FieldSpec, text string, ctx Context) ([2]int, bool) {
	_, span, err := readDateTime(spec, text, ctx)
	if err != nil {
		return [2]int{}, false
	}
	return span, true
}

func readDateTime(spec *FieldSpec, text string, ctx Context) (Normalized, [2]int, error) {
	hit, err := oneDate(text, DateOrderOf(spec, ctx))
	if err != nil {
		return Normalized{}, [2]int{}, err
	}
	runes := []rune(text)
	before := runes[:hit.Start]
	after := runes[hit.End:]
	leading := scanTimes(before)
	trailing := scanTimes(after)
	if len(leading) == 0 && len(trailing) == 0 {
		return Normalized{}, [2]int{}, &ValueRejected{Reason: "no_time"}
	}
	if len(leading)+len(trailing) > 1 {
		return Normalized{}, [2]int{}, &ValueRejected{Reason: "multiple_times"}
	}

	var chosen clockWithZone
	var start, end int
	if len(trailing) > 0 {
		chosen = trailing[0]
		between := string(after[:chosen.clock.start])
		if !dateToTimeRE.MatchString(between) {
			return Normalized{}, [2]int{}, &ValueRejected{Reason: "time_not_next_to_date"}
		}
		clockEnd := chosen.clock.end
		if chosen.hasZone {
			clockEnd = chosen.zone.end
		}
		start, end = hit.Start, hit.End+clockEnd
	} else {
		chosen = leading[0]
		clockEnd := chosen.clock.end
		if chosen.hasZone {
			clockEnd = chosen.zone.end
		}
		between := string(before[clockEnd:])
		if !timeToDateRE.MatchString(between) {
			return Normalized{}, [2]int{}, &ValueRejected{Reason: "time_not_next_to_date"}
		}
		start, end = chosen.clock.start, hit.End
	}

	hour := chosen.clock.hour
	minute := chosen.clock.minute
	second := chosen.clock.second
	if chosen.clock.meridiem != "" {
		if hour < 1 || hour > 12 {
			return Normalized{}, [2]int{}, &ValueRejected{Reason: "invalid_time"}
		}
		hour = hour % 12
		if chosen.clock.meridiem == "PM" {
			hour += 12
		}
	}
	if hour > 23 || minute > 59 || second > 59 {
		return Normalized{}, [2]int{}, &ValueRejected{Reason: "invalid_time"}
	}

	steps := make([]string, 0, len(hit.Steps)+2)
	steps = append(steps, hit.Steps...)
	steps = append(steps, "datetime")

	hasTZ := false
	offsetSeconds := 0
	if chosen.hasZone {
		token := strings.ToUpper(chosen.zone.token)
		if hrs, ok := zonesMap[token]; ok {
			hasTZ = true
			offsetSeconds = hrs * 3600
		} else {
			sign := 1
			if token[0] == '-' {
				sign = -1
			}
			digits := strings.ReplaceAll(token[1:], ":", "")
			digRunes := []rune(digits)
			offH := parseRunesInt(digRunes[:2])
			offM := parseRunesInt(digRunes[2:])
			total := offH*3600 + offM*60
			if total >= 24*3600 {
				return Normalized{}, [2]int{}, &ValueRejected{Reason: "invalid_time"}
			}
			hasTZ = true
			offsetSeconds = sign * total
		}
		steps = append(steps, "timezone:as_written")
	}

	dt := DateTime{
		Year:          hit.Value.Year,
		Month:         hit.Value.Month,
		Day:           hit.Value.Day,
		Hour:          hour,
		Minute:        minute,
		Second:        second,
		HasTZ:         hasTZ,
		OffsetSeconds: offsetSeconds,
	}
	return Normalized{Value: dt, Steps: steps}, [2]int{start, end}, nil
}

// --- numbers ---------------------------------------------------------------------------------

func resolveNumberStyle(spec *FieldSpec, ctx Context, currency string) string {
	if spec != nil && spec.Format != nil {
		if *spec.Format == "id" || *spec.Format == "en" {
			return *spec.Format
		}
	}
	if ctx.NumberStyle != "" {
		return ctx.NumberStyle
	}
	if currency != "" {
		return currency
	}
	return ctx.InferredNumberStyle
}

func isGrouped(digits string, sep string) bool {
	groups := strings.Split(digits, sep)
	firstLen := utf8.RuneCountInString(groups[0])
	if firstLen < 1 || firstLen > 3 {
		return false
	}
	for _, g := range groups[1:] {
		if utf8.RuneCountInString(g) != 3 {
			return false
		}
		for _, r := range g {
			if !pyIsDigit(r) {
				return false
			}
		}
	}
	return true
}

// NumberStyleOf returns the notation ("id" or "en") a token can only be written in,
// or "" when it could be either.
// Port of app/services/ocr/fields/normalize.py:number_style_of.
func NumberStyleOf(token string) string {
	dots := strings.Count(token, ".")
	commas := strings.Count(token, ",")
	if dots > 0 && commas > 0 {
		if strings.LastIndexByte(token, ',') > strings.LastIndexByte(token, '.') {
			return "id"
		}
		return "en"
	}
	if dots > 1 {
		return "id"
	}
	if commas > 1 {
		return "en"
	}
	return ""
}

func isAmountLookbehindBlocked(r rune) bool {
	if isPyReWord(r) {
		return true
	}
	switch r {
	case '.', ',', '/', '-', ':', '#', '=':
		return true
	}
	return false
}

func isAmountLookaheadOK(runes []rune, end int) bool {
	n := len(runes)
	if end >= n {
		return true
	}
	r := runes[end]
	if isPyReWord(r) || r == '/' {
		return false
	}
	if (r == '.' || r == ',' || r == '-') && end+1 < n && isPyReWord(runes[end+1]) {
		return false
	}
	return true
}

// matchCurrencyPrefixAt matches (?:rp\.?|idr|us\$|usd|s\$|sgd|\$|£|gbp|€|eur|myr) at pos.
func matchCurrencyPrefixAt(runes []rune, pos int) (end int, ok bool) {
	for _, tok := range currencyTokens {
		if tok == "rp." {
			// Match rp\.? greedily via "rp." before "rp".
			if matchLiteralFold(runes, pos, "rp.") {
				return pos + 3, true
			}
			continue
		}
		if matchLiteralFold(runes, pos, tok) {
			return pos + utf8.RuneCountInString(tok), true
		}
	}
	return 0, false
}

// matchFigureAt matches \d{1,3}(?:[.,]\d{3})+(?:[.,]\d+)?(?![\w/]|[.,\-]\w) at pos.
// Uses Python's greedy leftmost-first backtracking semantics.
func matchFigureAt(runes []rune, pos int) (end int, ok bool) {
	n := len(runes)
	// Try head length 3, 2, 1 (greedy \d{1,3}).
	for headLen := 3; headLen >= 1; headLen-- {
		if pos+headLen > n {
			continue
		}
		headOK := true
		for k := 0; k < headLen; k++ {
			if !isPyReDigit(runes[pos+k]) {
				headOK = false
				break
			}
		}
		if !headOK {
			continue
		}
		// Collect all maximal [.,]\d{3} group ends.
		var groupEnds []int
		q := pos + headLen
		for q+4 <= n && (runes[q] == '.' || runes[q] == ',') &&
			isPyReDigit(runes[q+1]) && isPyReDigit(runes[q+2]) && isPyReDigit(runes[q+3]) {
			q += 4
			groupEnds = append(groupEnds, q)
		}
		if len(groupEnds) == 0 {
			continue
		}
		// Backtrack group count from max down to 1.
		for gi := len(groupEnds) - 1; gi >= 0; gi-- {
			ge := groupEnds[gi]
			// Try optional (?:[.,]\d+)? greedily first.
			if ge+1 < n && (runes[ge] == '.' || runes[ge] == ',') && isPyReDigit(runes[ge+1]) {
				fEnd := ge + 2
				for fEnd < n && isPyReDigit(runes[fEnd]) {
					fEnd++
				}
				for cand := fEnd; cand >= ge+2; cand-- {
					if isAmountLookaheadOK(runes, cand) {
						return cand, true
					}
				}
			}
			// Try without optional decimal tail.
			if isAmountLookaheadOK(runes, ge) {
				return ge, true
			}
		}
	}
	return 0, false
}

// AmountNotations returns the set of notations ("id", "en") that amounts in text unambiguously show.
// Port of app/services/ocr/fields/normalize.py:amount_notations.
func AmountNotations(text string) map[string]bool {
	runes := []rune(text)
	n := len(runes)
	found := make(map[string]bool)

	for i := 0; i < n; {
		if i > 0 && isAmountLookbehindBlocked(runes[i-1]) {
			i++
			continue
		}

		// Try with optional money prefix first, then without.
		matched := false
		marked := false
		figStart := i
		figEnd := 0

		if cEnd, cok := matchCurrencyPrefixAt(runes, i); cok {
			q := cEnd
			for q < n && pyIsSpace(runes[q]) {
				q++
			}
			if fEnd, fok := matchFigureAt(runes, q); fok {
				matched = true
				marked = true
				figStart = q
				figEnd = fEnd
			}
		}
		if !matched {
			if fEnd, fok := matchFigureAt(runes, i); fok {
				matched = true
				marked = false
				figStart = i
				figEnd = fEnd
			}
		}

		if !matched {
			i++
			continue
		}

		figure := string(runes[figStart:figEnd])
		i = figEnd

		firstPart := figure
		if idx := strings.IndexByte(firstPart, '.'); idx >= 0 {
			firstPart = firstPart[:idx]
		}
		if idx := strings.IndexByte(firstPart, ','); idx >= 0 {
			firstPart = firstPart[:idx]
		}
		if utf8.RuneCountInString(firstPart) > 1 && strings.HasPrefix(figure, "0") {
			continue
		}
		dots := strings.Count(figure, ".")
		commas := strings.Count(figure, ",")
		if dots > 0 && commas > 0 {
			if _, err := digitsToDecimal(figure, ""); err != nil {
				continue
			}
		} else if !(marked && (dots > 1 || commas > 1)) {
			continue
		}
		if style := NumberStyleOf(figure); style != "" {
			found[style] = true
		}
	}
	return found
}

func digitsToDecimal(token string, style string) (*Decimal, error) {
	dots := strings.Count(token, ".")
	commas := strings.Count(token, ",")
	if dots == 0 && commas == 0 {
		return createNormalizedDecimal(token)
	}

	if dots > 0 && commas > 0 {
		lastDot := strings.LastIndexByte(token, '.')
		lastComma := strings.LastIndexByte(token, ',')
		last := lastDot
		if lastComma > last {
			last = lastComma
		}
		decimalMark := token[last]
		thousands := "."
		if decimalMark == '.' {
			thousands = ","
		}
		whole, fraction := token[:last], token[last+1:]
		if !isGrouped(whole, thousands) || !allPyDigits(fraction) {
			return nil, &ValueRejected{Reason: "invalid_number"}
		}
		return createNormalizedDecimal(strings.ReplaceAll(whole, thousands, "") + "." + fraction)
	}

	mark := "."
	if dots == 0 {
		mark = ","
	}
	if strings.Count(token, mark) > 1 {
		if !isGrouped(token, mark) {
			return nil, &ValueRejected{Reason: "invalid_number"}
		}
		return createNormalizedDecimal(strings.ReplaceAll(token, mark, ""))
	}

	idx := strings.Index(token, mark)
	whole, fraction := token[:idx], token[idx+1:]
	leadingZero := (utf8.RuneCountInString(whole) > 1 && strings.HasPrefix(whole, "0")) || whole == "0"
	if utf8.RuneCountInString(fraction) != 3 || leadingZero {
		return createNormalizedDecimal(whole + "." + fraction)
	}

	if style == "" {
		return nil, &ValueRejected{Reason: "ambiguous_number_format"}
	}
	thousandsMark := ","
	if style == "id" {
		thousandsMark = "."
	}
	if mark == thousandsMark {
		return createNormalizedDecimal(whole + fraction)
	}
	return createNormalizedDecimal(whole + "." + fraction)
}

func allPyDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !pyIsDigit(r) {
			return false
		}
	}
	return true
}

func createNormalizedDecimal(text string) (*Decimal, error) {
	if utf8.RuneCountInString(text) > MaxNumberDigits {
		return nil, &ValueRejected{Reason: "number_too_large"}
	}
	d, err := ParseDecimal(normalizeASCIIDigits(text))
	if err != nil {
		return nil, &ValueRejected{Reason: "not_a_number"}
	}
	return d, nil
}

// findAndReplaceCurrencies mirrors _CURRENCY.search + _CURRENCY.sub(" ", stripped).
func findAndReplaceCurrencies(s string) (firstCurrency string, hasMarker bool, replaced string) {
	runes := []rune(s)
	n := len(runes)
	var out strings.Builder
	out.Grow(len(s))

	for i := 0; i < n; {
		if i == 0 || !isPyASCIILetterI(runes[i-1]) {
			if cEnd, ok := matchCurrencyPrefixAt(runes, i); ok {
				if cEnd == n || !isPyASCIILetterI(runes[cEnd]) {
					if !hasMarker {
						hasMarker = true
						tok := Casefold(string(runes[i:cEnd]))
						firstCurrency = currencyStyleMap[tok]
					}
					out.WriteByte(' ')
					i = cEnd
					continue
				}
			}
		}
		out.WriteRune(runes[i])
		i++
	}
	if !hasMarker {
		return "", false, s
	}
	return firstCurrency, true, out.String()
}

type numberToken struct {
	start   int // rune offset in stripped
	end     int // rune offset in stripped
	sign    string
	opening string
	digits  string
	closing string
}

// findNumberTokens mirrors _NUMBER.finditer(stripped):
// (?<![\w.,])([{MINUS_SIGNS}+]?)(\(?)(\d+(?:[.,]\d+)*)(\)?)
func findNumberTokens(runes []rune) []numberToken {
	n := len(runes)
	var tokens []numberToken

	isSign := func(r rune) bool {
		return r == '+' || strings.ContainsRune(MinusSigns, r)
	}

	for i := 0; i < n; {
		if i > 0 && (isPyReWord(runes[i-1]) || runes[i-1] == '.' || runes[i-1] == ',') {
			i++
			continue
		}
		p := i
		sign := ""
		if p < n && isSign(runes[p]) {
			sign = string(runes[p])
			p++
		}
		opening := ""
		if p < n && runes[p] == '(' {
			opening = "("
			p++
		}
		dStart := p
		if p < n && isPyReDigit(runes[p]) {
			for p < n && isPyReDigit(runes[p]) {
				p++
			}
			for p+1 < n && (runes[p] == '.' || runes[p] == ',') && isPyReDigit(runes[p+1]) {
				p++
				for p < n && isPyReDigit(runes[p]) {
					p++
				}
			}
			dEnd := p
			closing := ""
			if p < n && runes[p] == ')' {
				closing = ")"
				p++
			}
			tokens = append(tokens, numberToken{
				start:   i,
				end:     p,
				sign:    sign,
				opening: opening,
				digits:  string(runes[dStart:dEnd]),
				closing: closing,
			})
			i = p
			continue
		}
		i++
	}
	return tokens
}

// ParseNumber reads the one number in text with its sign, or returns a ValueRejected error.
// Port of app/services/ocr/fields/normalize.py:parse_number.
func ParseNumber(spec *FieldSpec, text string, ctx Context) (*Decimal, error) {
	stripped := trailingDashRE.ReplaceAllString(pyStrip(text), "")
	currency, hasMarker, stripped := findAndReplaceCurrencies(stripped)

	strippedRunes := []rune(stripped)
	tokens := findNumberTokens(strippedRunes)
	if len(tokens) == 0 {
		return nil, &ValueRejected{Reason: "not_a_number"}
	}
	if len(tokens) > 1 {
		return nil, &ValueRejected{Reason: "multiple_numbers"}
	}

	tok := tokens[0]
	afterRunes := strippedRunes[tok.end:]
	minusAfter := len(afterRunes) > 0 &&
		strings.ContainsRune(MinusSigns, afterRunes[0]) &&
		pyStrip(string(afterRunes[1:])) == ""
	if !minusAfter {
		if err := onlyAUnitFollows(afterRunes, hasMarker); err != nil {
			return nil, err
		}
	}

	magnitude, err := digitsToDecimal(tok.digits, resolveNumberStyle(spec, ctx, currency))
	if err != nil {
		return nil, err
	}

	lead := pyStrip(string(strippedRunes[:tok.start]))
	if lead != "" && allInChars(lead, dashesChars) {
		return nil, &ValueRejected{Reason: "ambiguous_sign"}
	}

	minusBefore := tok.sign != "" && strings.Contains(MinusSigns, tok.sign)
	if minusBefore && minusAfter {
		return nil, &ValueRejected{Reason: "ambiguous_sign"}
	}

	bracketed := tok.opening != "" && tok.closing != ""
	if bracketed && !minusBefore && !minusAfter {
		amount := hasMarker || spec.Type != "integer" || !allPyDigits(tok.digits)
		if !amount {
			return nil, &ValueRejected{Reason: "ambiguous_parentheses"}
		}
	}

	if minusBefore || minusAfter || bracketed {
		return decimalNeg(magnitude), nil
	}
	return magnitude, nil
}

func allInChars(s, allowed string) bool {
	for _, r := range s {
		if !strings.ContainsRune(allowed, r) {
			return false
		}
	}
	return true
}

// onlyAUnitFollows mirrors _only_a_unit_follows(after, money=...).
func onlyAUnitFollows(afterRunes []rune, money bool) error {
	// glued = re.match(r"\S*", after).group()
	gEnd := 0
	for gEnd < len(afterRunes) && !pyIsSpace(afterRunes[gEnd]) {
		gEnd++
	}
	glued := afterRunes[:gEnd]

	// _GLUED = [%\u2030]?/?(?P<unit>[^\W\d_]+[23\u00b2\u00b3]?)?[.,;:!?)\]]*
	p := 0
	if p < len(glued) && (glued[p] == '%' || glued[p] == '\u2030') {
		p++
	}
	if p < len(glued) && glued[p] == '/' {
		p++
	}
	unitStart := p
	if p < len(glued) && isPyLetterWord(glued[p]) {
		for p < len(glued) && isPyLetterWord(glued[p]) {
			p++
		}
		if p < len(glued) && (glued[p] == '2' || glued[p] == '3' || glued[p] == '\u00b2' || glued[p] == '\u00b3') {
			p++
		}
	}
	unitEnd := p
	for p < len(glued) {
		switch glued[p] {
		case '.', ',', ';', ':', '!', '?', ')', ']':
			p++
		default:
			return &ValueRejected{Reason: "not_a_number"}
		}
	}

	unit := Casefold(string(glued[unitStart:unitEnd]))
	if magnitudesSet[unit] {
		return &ValueRejected{Reason: "magnitude_word"}
	}
	if unit != "" && !unitsSet[unit] {
		return &ValueRejected{Reason: "not_a_number"}
	}

	if unit == "" {
		// _NEXT_WORD = \s*([^\W\d_]+)
		rest := afterRunes[gEnd:]
		q := 0
		for q < len(rest) && pyIsSpace(rest[q]) {
			q++
		}
		wStart := q
		for q < len(rest) && isPyLetterWord(rest[q]) {
			q++
		}
		if q > wStart {
			word := string(rest[wStart:q])
			folded := Casefold(word)
			resizesMoney := money && isPyUpper(word) && moneyMagnitudesSet[folded]
			if magnitudesSet[folded] || resizesMoney {
				return &ValueRejected{Reason: "magnitude_word"}
			}
		}
	}
	return nil
}

// --- Decimal helpers -------------------------------------------------------------------------

var (
	bigZero = big.NewInt(0)
	bigTen  = big.NewInt(10)
)

func pow10(n int64) *big.Int {
	if n <= 0 {
		return big.NewInt(1)
	}
	return new(big.Int).Exp(bigTen, big.NewInt(n), nil)
}

func decimalClone(d *Decimal) *Decimal {
	return &Decimal{
		Neg:   d.Neg,
		Coeff: new(big.Int).Set(d.Coeff),
		Exp:   d.Exp,
	}
}

// decimalNeg mirrors Python's unary `-d` (IEEE 754 minus: `-Decimal(0)` is `+0`).
func decimalNeg(d *Decimal) *Decimal {
	if d.Coeff.Sign() == 0 {
		return &Decimal{Neg: false, Coeff: new(big.Int), Exp: d.Exp}
	}
	return &Decimal{Neg: !d.Neg, Coeff: new(big.Int).Set(d.Coeff), Exp: d.Exp}
}

func decimalAdjusted(d *Decimal) int64 {
	digits := d.Coeff.String()
	return int64(len(digits)-1) + d.Exp
}

// decimalStripZeros mirrors Python's Decimal.normalize(ctx) for exact finite values within prec.
func decimalStripZeros(d *Decimal, prec int) (*Decimal, bool) {
	if d.Coeff.Sign() == 0 {
		// Python Decimal("-0.00").normalize() -> Decimal("-0"), Decimal("0.00").normalize() -> Decimal("0").
		return &Decimal{Neg: d.Neg, Coeff: new(big.Int), Exp: 0}, true
	}
	s := d.Coeff.String()
	trimmed := strings.TrimRight(s, "0")
	zeros := int64(len(s) - len(trimmed))
	if len(trimmed) > prec {
		return nil, false
	}
	c := new(big.Int)
	c.SetString(trimmed, 10)
	return &Decimal{Neg: d.Neg, Coeff: c, Exp: d.Exp + zeros}, true
}

// decimalQuantizeToCents increases precision of d (when d.Exp > -2) to Exp == -2,
// matching d.quantize(Decimal("0.01"), context=Context(prec=prec)).
func decimalQuantizeToCents(d *Decimal, prec int) (*Decimal, bool) {
	if d.Exp <= -2 {
		return decimalClone(d), true
	}
	shift := d.Exp - (-2) // >= 1
	if d.Coeff.Sign() == 0 {
		return &Decimal{Neg: d.Neg, Coeff: new(big.Int), Exp: -2}, true
	}
	digitLen := int64(len(d.Coeff.String())) + shift
	if digitLen > int64(prec) {
		return nil, false
	}
	c := new(big.Int).Mul(d.Coeff, pow10(shift))
	return &Decimal{Neg: d.Neg, Coeff: c, Exp: -2}, true
}

// FormatDecimalFixed formats d identically to Python's format(d, "f").
func FormatDecimalFixed(d *Decimal) string {
	var b strings.Builder
	if d.Neg {
		b.WriteByte('-')
	}
	if d.Coeff.Sign() == 0 {
		if d.Exp >= 0 {
			b.WriteByte('0')
			return b.String()
		}
		scale := int(-d.Exp)
		b.WriteString("0.")
		for i := 0; i < scale; i++ {
			b.WriteByte('0')
		}
		return b.String()
	}
	digits := d.Coeff.String()
	if d.Exp >= 0 {
		b.WriteString(digits)
		for i := int64(0); i < d.Exp; i++ {
			b.WriteByte('0')
		}
		return b.String()
	}
	scale := int(-d.Exp)
	if len(digits) <= scale {
		b.WriteString("0.")
		for i := 0; i < scale-len(digits); i++ {
			b.WriteByte('0')
		}
		b.WriteString(digits)
		return b.String()
	}
	split := len(digits) - scale
	b.WriteString(digits[:split])
	b.WriteByte('.')
	b.WriteString(digits[split:])
	return b.String()
}

// WithinDigits returns number if it fits within MaxNumberDigits whole+fraction digits,
// else returns ValueRejected("number_too_large").
// Port of app/services/ocr/fields/normalize.py:within_digits.
func WithinDigits(number *Decimal) (*Decimal, error) {
	if number == nil {
		return nil, &ValueRejected{Reason: "number_too_large"}
	}
	if decimalAdjusted(number) >= MaxNumberDigits {
		return nil, &ValueRejected{Reason: "number_too_large"}
	}
	plain, ok := decimalStripZeros(number, decimalWidePrec)
	if !ok {
		return nil, &ValueRejected{Reason: "number_too_large"}
	}
	whole := decimalAdjusted(plain) + 1
	if whole < 1 {
		whole = 1
	}
	fraction := -plain.Exp
	if fraction < 0 {
		fraction = 0
	}
	if whole+fraction > MaxNumberDigits {
		return nil, &ValueRejected{Reason: "number_too_large"}
	}
	return number, nil
}

// CoerceNumber validates bounds and converts number to spec's exact scalar type:
// *big.Int for "integer", float64 for "number", and *Decimal (at least 2 decimal places) for "decimal".
// Port of app/services/ocr/fields/normalize.py:coerce_number.
func CoerceNumber(spec *FieldSpec, number *Decimal) (any, error) {
	if spec.Minimum != nil && number.Cmp(spec.Minimum) < 0 {
		return nil, &ValueRejected{Reason: "below_minimum"}
	}
	if spec.Maximum != nil && number.Cmp(spec.Maximum) > 0 {
		return nil, &ValueRejected{Reason: "above_maximum"}
	}

	if spec.Type == "integer" {
		if number.Coeff.Sign() == 0 {
			return big.NewInt(0), nil
		}
		norm, ok := decimalStripZeros(number, decimalWidePrec)
		if !ok {
			return nil, &ValueRejected{Reason: "number_too_large"}
		}
		if norm.Exp < 0 {
			return nil, &ValueRejected{Reason: "not_an_integer"}
		}
		if norm.Exp > decimalWidePrec {
			return nil, &ValueRejected{Reason: "number_too_large"}
		}
		out := new(big.Int).Set(norm.Coeff)
		if norm.Exp > 0 {
			out.Mul(out, pow10(norm.Exp))
		}
		if norm.Neg {
			out.Neg(out)
		}
		return out, nil
	}

	if spec.Type == "number" {
		asFloat, err := strconv.ParseFloat(number.String(), 64)
		if (err != nil && math.IsInf(asFloat, 0)) || math.IsInf(asFloat, 0) || math.IsNaN(asFloat) {
			return nil, &ValueRejected{Reason: "number_too_large"}
		}
		roundTrip, perr := ParseDecimal(pyFloatStr(asFloat))
		if perr != nil || roundTrip.Cmp(number) != 0 {
			return nil, &ValueRejected{Reason: "number_not_exact"}
		}
		return asFloat, nil
	}

	if number.Exp > -2 {
		q, ok := decimalQuantizeToCents(number, decimalNormPrec)
		if !ok {
			return nil, &ValueRejected{Reason: "number_too_large"}
		}
		return q, nil
	}
	return decimalClone(number), nil
}

// --- boolean, enum, string, placeholder, instruction, phone ----------------------------------

func foldWhitespace(text string) string {
	return strings.Join(pyFields(Casefold(text)), " ")
}

func normalizeBoolean(text string) (bool, error) {
	word := strings.Trim(foldWhitespace(text), " .,:;!?")
	if TrueWords[word] {
		return true, nil
	}
	if FalseWords[word] {
		return false, nil
	}
	return false, &ValueRejected{Reason: "not_a_boolean"}
}

func normalizeEnum(spec *FieldSpec, text string) (string, error) {
	folded := foldWhitespace(text)
	for _, entry := range spec.Enum {
		if foldWhitespace(entry) == folded {
			return entry, nil
		}
	}

	foldedRunes := []rune(folded)
	type enumHit struct {
		start int
		end   int
		entry string
	}
	var found []enumHit
	for _, entry := range spec.Enum {
		needle := []rune(foldWhitespace(entry))
		if len(needle) == 0 {
			continue
		}
		for i := 0; i+len(needle) <= len(foldedRunes); {
			if runesEqual(foldedRunes[i:i+len(needle)], needle) &&
				(i == 0 || !isPyReWord(foldedRunes[i-1])) &&
				(i+len(needle) == len(foldedRunes) || !isPyReWord(foldedRunes[i+len(needle)])) {
				found = append(found, enumHit{start: i, end: i + len(needle), entry: entry})
				i += len(needle)
				continue
			}
			i++
		}
	}

	// Filter out matches strictly contained in a longer match.
	filtered := make([]enumHit, 0, len(found))
	for i, f := range found {
		contained := false
		for j, o := range found {
			if i != j && o.start <= f.start && f.end <= o.end && (o.end-o.start) > (f.end-f.start) {
				contained = true
				break
			}
		}
		if !contained {
			filtered = append(filtered, f)
		}
	}

	entries := make(map[string]struct{}, len(filtered))
	var last string
	for _, f := range filtered {
		if !isDenied(foldedRunes, f.start) {
			entries[f.entry] = struct{}{}
			last = f.entry
		}
	}
	if len(entries) == 0 {
		return "", &ValueRejected{Reason: "not_in_enum"}
	}
	if len(entries) > 1 {
		return "", &ValueRejected{Reason: "ambiguous_enum"}
	}
	return last, nil
}

func runesEqual(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// isDenied mirrors _denied(folded, start) using _WORD_BEFORE = re.compile(r"([^\W\d_]+)[\s\-]*$").
func isDenied(foldedRunes []rune, start int) bool {
	j := start
	for j > 0 && (pyIsSpace(foldedRunes[j-1]) || foldedRunes[j-1] == '-') {
		j--
	}
	wordEnd := j
	for j > 0 && isPyLetterWord(foldedRunes[j-1]) {
		j--
	}
	if j == wordEnd {
		return false
	}
	return denialsSet[string(foldedRunes[j:wordEnd])]
}

func normalizeString(spec *FieldSpec, text string) (string, error) {
	value := strings.Join(pyFields(text), " ")
	if LooksLikeAnInstruction(value) {
		return "", &ValueRejected{Reason: "instruction_in_text"}
	}
	if IsTelephoneField(spec.Name) && !CouldBeginAPhoneNumber(value) {
		return "", &ValueRejected{Reason: "not_a_phone_number"}
	}
	if spec.Pattern != nil {
		var err error
		value, err = fittingPattern(spec, value)
		if err != nil {
			return "", err
		}
	}

	rlen := utf8.RuneCountInString(value)
	if spec.MinLength != nil && rlen < *spec.MinLength {
		return "", &ValueRejected{Reason: "too_short"}
	}
	if spec.MaxLength != nil && rlen > *spec.MaxLength {
		return "", &ValueRejected{Reason: "too_long"}
	}
	return value, nil
}

func fittingPattern(spec *FieldSpec, value string) (string, error) {
	if err := spec.EnsureMatcher(); err != nil {
		return "", err
	}
	ok, err := spec.Matcher.Fullmatch(value)
	if err != nil {
		var costly *PatternTooCostly
		if errors.As(err, &costly) {
			return "", &ValueRejected{Reason: costly.Reason}
		}
		return "", err
	}
	if ok {
		return value, nil
	}

	tokens := make(map[string]struct{})
	var last string
	for _, t := range strings.Split(value, " ") {
		mok, merr := spec.Matcher.Fullmatch(t)
		if merr != nil {
			var costly *PatternTooCostly
			if errors.As(merr, &costly) {
				return "", &ValueRejected{Reason: costly.Reason}
			}
			return "", merr
		}
		if mok {
			tokens[t] = struct{}{}
			last = t
		}
	}
	if len(tokens) == 0 {
		return "", &ValueRejected{Reason: "pattern_mismatch"}
	}
	if len(tokens) > 1 {
		return "", &ValueRejected{Reason: "ambiguous_pattern_match"}
	}
	return last, nil
}

// IsPlaceholder reports whether text is a form placeholder (dashes, fill line, or form hint).
// Port of app/services/ocr/fields/normalize.py:is_placeholder.
func IsPlaceholder(text string) bool {
	if text == "" {
		return false
	}
	stripped := pyStrip(text)
	if placeholderRE.MatchString(stripped) {
		return true
	}
	m := hintRE.FindStringSubmatch(stripped)
	if m == nil {
		return false
	}
	folded := []rune(Casefold(m[1]))
	for i := 0; i < len(folded); {
		if !isPyLetterWord(folded[i]) {
			i++
			continue
		}
		j := i + 1
		for j < len(folded) && isPyLetterWord(folded[j]) {
			j++
		}
		if !hintWordsSet[string(folded[i:j])] {
			return false
		}
		i = j
	}
	return true
}

// LooksLikeAnInstruction reports whether text looks like a prompt-injection instruction.
// Port of app/services/ocr/fields/normalize.py:looks_like_an_instruction.
func LooksLikeAnInstruction(text string) bool {
	if text == "" {
		return false
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch {
		case r == '.':
			b.WriteByte('.')
		case pyIsSpace(r):
			b.WriteByte(' ')
		case r < 0x80:
			b.WriteByte(byte(r))
		case r == '\u212a':
			b.WriteByte('k')
		case r == '\u017f':
			b.WriteByte('s')
		case isPyReWord(r):
			b.WriteByte('_')
		default:
			b.WriteByte('!')
		}
	}
	return instructionASCIIRE.MatchString(b.String())
}

// CouldBeginAPhoneNumber reports whether text starts like a telephone number:
// 7..15 leading digits and begins with '+', '(', '0', or country code "62".
// Port of app/services/ocr/fields/normalize.py:could_begin_a_phone_number.
func CouldBeginAPhoneNumber(text string) bool {
	runes := []rune(pyStrip(text))
	end := 0
	for end < len(runes) {
		r := runes[end]
		if isPyReDigit(r) || pyIsSpace(r) ||
			r == '+' || r == '(' || r == ')' || r == '.' || r == '/' || r == '-' {
			end++
			continue
		}
		break
	}
	if end == 0 {
		return false
	}
	lead := runes[:end]
	var digits []rune
	for _, r := range lead {
		if isPyReDigit(r) {
			digits = append(digits, r)
		}
	}
	if len(digits) < 7 || len(digits) > 15 {
		return false
	}
	first := lead[0]
	for _, r := range lead {
		if !pyIsSpace(r) {
			first = r
			break
		}
	}
	if first == '+' || first == '(' || first == '0' {
		return true
	}
	return len(digits) >= 2 && digits[0] == '6' && digits[1] == '2'
}

// Normalize parses text as a typed value of spec's scalar type with the steps taken.
// Port of app/services/ocr/fields/normalize.py:normalize.
func Normalize(spec *FieldSpec, text string, ctx Context) (Normalized, error) {
	if text == "" || pyStrip(text) == "" {
		return Normalized{}, &ValueRejected{Reason: "empty_value"}
	}
	if IsPlaceholder(text) {
		return Normalized{}, &ValueRejected{Reason: "placeholder"}
	}

	kind := spec.Type
	switch kind {
	case "string":
		v, err := normalizeString(spec, text)
		if err != nil {
			return Normalized{}, err
		}
		return Normalized{Value: v, Steps: []string{"whitespace"}}, nil
	case "date":
		hit, err := oneDate(text, DateOrderOf(spec, ctx))
		if err != nil {
			return Normalized{}, err
		}
		return Normalized{Value: *hit.Value, Steps: hit.Steps}, nil
	case "datetime":
		norm, _, err := readDateTime(spec, text, ctx)
		if err != nil {
			return Normalized{}, err
		}
		return norm, nil
	case "integer", "number", "decimal":
		num, err := ParseNumber(spec, text, ctx)
		if err != nil {
			return Normalized{}, err
		}
		val, err := CoerceNumber(spec, num)
		if err != nil {
			return Normalized{}, err
		}
		return Normalized{Value: val, Steps: []string{"number:" + kind}}, nil
	case "boolean":
		v, err := normalizeBoolean(text)
		if err != nil {
			return Normalized{}, err
		}
		return Normalized{Value: v, Steps: []string{"boolean"}}, nil
	case "enum":
		v, err := normalizeEnum(spec, text)
		if err != nil {
			return Normalized{}, err
		}
		return Normalized{Value: v, Steps: []string{"enum"}}, nil
	default:
		return Normalized{}, fmt.Errorf("%s is not a scalar type", kind)
	}
}

// ToJSON converts a normalized scalar value to its JSON response representation:
// ISO date/datetime strings, fixed-point exact decimal strings, and other values as-is.
// Port of app/services/ocr/fields/normalize.py:to_json.
func ToJSON(spec *FieldSpec, value any) any {
	if value == nil {
		return nil
	}
	switch spec.Type {
	case "date":
		switch d := value.(type) {
		case Date:
			return d.ISOFormat()
		case *Date:
			if d == nil {
				return nil
			}
			return d.ISOFormat()
		}
	case "datetime":
		switch dt := value.(type) {
		case DateTime:
			return dt.ISOFormat()
		case *DateTime:
			if dt == nil {
				return nil
			}
			return dt.ISOFormat()
		}
	case "decimal":
		switch dec := value.(type) {
		case *Decimal:
			if dec == nil {
				return nil
			}
			return FormatDecimalFixed(dec)
		case Decimal:
			return FormatDecimalFixed(&dec)
		}
	}
	return value
}

// ValuesEqual compares two normalized/derived scalar values using Python's exact type and value
// equality semantics (matching verify.py's `again == claimed and type(again) is type(claimed)`).
func ValuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case float64:
		bv, ok := b.(float64)
		return ok && av == bv
	case Date:
		switch bv := b.(type) {
		case Date:
			return av.Equal(bv)
		case *Date:
			return bv != nil && av.Equal(*bv)
		}
		return false
	case *Date:
		if av == nil {
			return b == nil
		}
		switch bv := b.(type) {
		case Date:
			return av.Equal(bv)
		case *Date:
			return bv != nil && av.Equal(*bv)
		}
		return false
	case DateTime:
		switch bv := b.(type) {
		case DateTime:
			return av.Equal(bv)
		case *DateTime:
			return bv != nil && av.Equal(*bv)
		}
		return false
	case *DateTime:
		if av == nil {
			return b == nil
		}
		switch bv := b.(type) {
		case DateTime:
			return av.Equal(bv)
		case *DateTime:
			return bv != nil && av.Equal(*bv)
		}
		return false
	case *Decimal:
		if av == nil {
			return b == nil
		}
		switch bv := b.(type) {
		case *Decimal:
			return bv != nil && av.Cmp(bv) == 0
		case Decimal:
			return av.Cmp(&bv) == 0
		}
		return false
	case Decimal:
		switch bv := b.(type) {
		case *Decimal:
			return bv != nil && av.Cmp(bv) == 0
		case Decimal:
			return av.Cmp(&bv) == 0
		}
		return false
	case *big.Int, int, int64, int32, uint, uint64, uint32:
		ai, aok := toBigIntExact(a)
		bi, bok := toBigIntExact(b)
		return aok && bok && ai.Cmp(bi) == 0
	default:
		return false
	}
}

func toBigIntExact(v any) (*big.Int, bool) {
	switch x := v.(type) {
	case *big.Int:
		if x == nil {
			return nil, false
		}
		return x, true
	case int:
		return big.NewInt(int64(x)), true
	case int64:
		return big.NewInt(x), true
	case int32:
		return big.NewInt(int64(x)), true
	case uint:
		return new(big.Int).SetUint64(uint64(x)), true
	case uint64:
		return new(big.Int).SetUint64(x), true
	case uint32:
		return new(big.Int).SetUint64(uint64(x)), true
	default:
		return nil, false
	}
}
