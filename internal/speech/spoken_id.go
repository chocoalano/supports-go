package speech

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// spokenIndonesian writes amounts, dates, times and numbers out as Indonesian words
// before the offline model sees them. Everything else is left as it was sent.
func spokenIndonesian(text string) string {
	text = slashDateRE.ReplaceAllStringFunc(text, func(m string) string {
		g := slashDateRE.FindStringSubmatch(m)
		return spokenDate(m, g[1], g[2], g[3])
	})
	text = isoDateRE.ReplaceAllStringFunc(text, func(m string) string {
		g := isoDateRE.FindStringSubmatch(m)
		return spokenDate(m, g[3], g[2], g[1])
	})
	text = rupiahRE.ReplaceAllStringFunc(text, func(m string) string {
		g := rupiahRE.FindStringSubmatch(m)
		out := spokenNumber(g[1])
		if g[2] != "" && strings.Trim(g[2], "0") != "" {
			out += " koma " + spokenDigits(g[2])
		}
		return out + " rupiah"
	})
	text = colonTimeRE.ReplaceAllStringFunc(text, func(m string) string {
		g := colonTimeRE.FindStringSubmatch(m)
		return spokenTime(m, g[1], g[2])
	})
	text = clockWordTimeRE.ReplaceAllStringFunc(text, func(m string) string {
		g := clockWordTimeRE.FindStringSubmatch(m)
		return g[1] + spokenTime(g[2]+"."+g[3], g[2], g[3])
	})
	text = ordinalRE.ReplaceAllStringFunc(text, func(m string) string {
		g := ordinalRE.FindStringSubmatch(m)
		return g[1] + spokenNumber(g[2])
	})

	// Remaining numbers, keeping them apart from letters they touch ("A4", "2kg").
	var out strings.Builder
	last := 0
	for _, loc := range numberRE.FindAllStringSubmatchIndex(text, -1) {
		out.WriteString(text[last:loc[0]])
		if r, _ := utf8.DecodeLastRuneInString(text[:loc[0]]); unicode.IsLetter(r) {
			out.WriteByte(' ')
		}
		out.WriteString(spokenNumber(text[loc[2]:loc[3]]))
		if loc[4] >= 0 {
			out.WriteString(" koma " + spokenDigits(text[loc[4]:loc[5]]))
		}
		if r, _ := utf8.DecodeRuneInString(text[loc[1]:]); unicode.IsLetter(r) {
			out.WriteByte(' ')
		}
		last = loc[1]
	}
	out.WriteString(text[last:])
	return strings.ReplaceAll(out.String(), "%", " persen")
}

var (
	slashDateRE     = regexp.MustCompile(`\b(\d{1,2})/(\d{1,2})/(\d{4})\b`)
	isoDateRE       = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	rupiahRE        = regexp.MustCompile(`(?i)\b(?:rp\.?|idr)[ \x{a0}]*(\d{1,3}(?:\.\d{3})+|\d+)(?:,(\d{1,2}))?`)
	colonTimeRE     = regexp.MustCompile(`\b(\d{1,2}):(\d{2})\b`)
	clockWordTimeRE = regexp.MustCompile(`(?i)\b((?:pukul|jam)\s+)(\d{1,2})\.(\d{2})\b`)
	ordinalRE       = regexp.MustCompile(`(?i)\b(ke)-(\d+)`)
	numberRE        = regexp.MustCompile(`(\d{1,3}(?:\.\d{3})+\b|\d+)(?:,(\d+))?`)
)

var monthsID = [...]string{"Januari", "Februari", "Maret", "April", "Mei", "Juni",
	"Juli", "Agustus", "September", "Oktober", "November", "Desember"}

var unitsID = [...]string{"nol", "satu", "dua", "tiga", "empat", "lima",
	"enam", "tujuh", "delapan", "sembilan", "sepuluh", "sebelas"}

func spokenDate(original, day, month, year string) string {
	d, _ := strconv.Atoi(day)
	m, _ := strconv.Atoi(month)
	if d < 1 || d > 31 || m < 1 || m > 12 {
		return original
	}
	return spokenNumber(strconv.Itoa(d)) + " " + monthsID[m-1] + " " + spokenNumber(year)
}

func spokenTime(original, hour, minute string) string {
	h, _ := strconv.Atoi(hour)
	m, _ := strconv.Atoi(minute)
	if h > 23 || m > 59 {
		return original
	}
	out := spokenCardinal(int64(h))
	switch {
	case m == 0:
	case m < 10:
		out += " nol " + unitsID[m]
	default:
		out += " " + spokenCardinal(int64(m))
	}
	return out
}

// spokenNumber reads a whole number, optionally grouped with dots. Codes (a leading
// zero) and long identifiers (phone, ID card) are read digit by digit.
func spokenNumber(s string) string {
	grouped := strings.Contains(s, ".")
	s = strings.ReplaceAll(s, ".", "")
	if len(s) > 15 || (len(s) > 1 && s[0] == '0') || (!grouped && len(s) >= 10) {
		return spokenDigits(s)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return spokenDigits(s)
	}
	return spokenCardinal(n)
}

func spokenDigits(s string) string {
	words := make([]string, 0, len(s))
	for _, c := range s {
		if c >= '0' && c <= '9' {
			words = append(words, unitsID[c-'0'])
		}
	}
	return strings.Join(words, " ")
}

func spokenCardinal(n int64) string {
	join := func(head string, rest int64) string {
		if rest == 0 {
			return head
		}
		return head + " " + spokenCardinal(rest)
	}
	switch {
	case n < 12:
		return unitsID[n]
	case n < 20:
		return unitsID[n-10] + " belas"
	case n < 100:
		return join(unitsID[n/10]+" puluh", n%10)
	case n < 200:
		return join("seratus", n-100)
	case n < 1_000:
		return join(unitsID[n/100]+" ratus", n%100)
	case n < 2_000:
		return join("seribu", n-1_000)
	case n < 1_000_000:
		return join(spokenCardinal(n/1_000)+" ribu", n%1_000)
	case n < 1_000_000_000:
		return join(spokenCardinal(n/1_000_000)+" juta", n%1_000_000)
	case n < 1_000_000_000_000:
		return join(spokenCardinal(n/1_000_000_000)+" miliar", n%1_000_000_000)
	default:
		return join(spokenCardinal(n/1_000_000_000_000)+" triliun", n%1_000_000_000_000)
	}
}
