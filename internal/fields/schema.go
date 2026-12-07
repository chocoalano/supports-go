package fields

import (
	"fmt"
	"math"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
)

// Vocabulary and limits matching app/services/ocr/fields/schema.py.
var (
	TypeNames = map[string]string{
		"string":   "string",
		"int":      "integer",
		"integer":  "integer",
		"float":    "number",
		"number":   "number",
		"decimal":  "decimal",
		"bool":     "boolean",
		"boolean":  "boolean",
		"date":     "date",
		"datetime": "datetime",
		"enum":     "enum",
		"object":   "object",
		"array":    "array",
	}

	Scalars = map[string]bool{
		"string":   true,
		"integer":  true,
		"number":   true,
		"decimal":  true,
		"boolean":  true,
		"date":     true,
		"datetime": true,
		"enum":     true,
	}

	Numeric = map[string]bool{
		"integer": true,
		"number":  true,
		"decimal": true,
	}

	DescriptorKeywords = map[string]bool{
		"type":        true,
		"description": true,
		"aliases":     true,
		"required":    true,
		"format":      true,
		"enum":        true,
		"pattern":     true,
		"minimum":     true,
		"maximum":     true,
		"min_length":  true,
		"max_length":  true,
		"derive":      true,
		"properties":  true,
		"items":       true,
	}

	ForeignKeywords = map[string]bool{
		"$ref":                 true,
		"$schema":              true,
		"$id":                  true,
		"$defs":                true,
		"definitions":          true,
		"oneOf":                true,
		"anyOf":                true,
		"allOf":                true,
		"not":                  true,
		"if":                   true,
		"then":                 true,
		"else":                 true,
		"default":              true,
		"const":                true,
		"examples":             true,
		"title":                true,
		"additionalProperties": true,
		"patternProperties":    true,
		"dependencies":         true,
		"multipleOf":           true,
		"exclusiveMinimum":     true,
		"exclusiveMaximum":     true,
		"minItems":             true,
		"maxItems":             true,
		"uniqueItems":          true,
		"minLength":            true,
		"maxLength":            true,
		"nullable":             true,
		"contentEncoding":      true,
		"contentMediaType":     true,
	}

	Applicable = map[string]map[string]bool{
		"string":   {"pattern": true, "min_length": true, "max_length": true},
		"integer":  {"minimum": true, "maximum": true, "format": true, "derive": true},
		"number":   {"minimum": true, "maximum": true, "format": true, "derive": true},
		"decimal":  {"minimum": true, "maximum": true, "format": true, "derive": true},
		"boolean":  {},
		"date":     {"format": true},
		"datetime": {"format": true},
		"enum":     {"enum": true},
		"object":   {"properties": true},
		"array":    {"items": true},
	}

	// DateFormats maps accepted date format names to their day/month order ("dmy", "mdy", or "" for ISO).
	DateFormats = map[string]string{
		"YYYY-MM-DD": "",
		"DD-MM-YYYY": "dmy",
		"DD/MM/YYYY": "dmy",
		"DD.MM.YYYY": "dmy",
		"MM/DD/YYYY": "mdy",
		"MM-DD-YYYY": "mdy",
	}

	NumberFormats = map[string]string{
		"id": "id",
		"en": "en",
	}

	DeriveOperations = map[string]DeriveOperationSpec{
		"age_in_years":    {InputKind: "date", ProducedTypes: map[string]bool{"integer": true}},
		"duration_days":   {InputKind: "date", ProducedTypes: map[string]bool{"integer": true}},
		"duration_months": {InputKind: "date", ProducedTypes: map[string]bool{"integer": true}},
		"duration_years":  {InputKind: "date", ProducedTypes: map[string]bool{"integer": true}},
		"sum":             {InputKind: "numeric", ProducedTypes: Numeric},
		"difference":      {InputKind: "numeric", ProducedTypes: Numeric},
		"product":         {InputKind: "numeric", ProducedTypes: Numeric},
	}

	DeriveKeywords = map[string]bool{
		"operation": true,
		"from":      true,
		"to":        true,
		"operands":  true,
		"as_of":     true,
	}

	OptionKeys = map[string]bool{
		"evidence":       true,
		"semantic":       true,
		"date_order":     true,
		"number_style":   true,
		"reference_date": true,
	}
)

// DeriveOperationSpec describes input and output types of a derive operation.
type DeriveOperationSpec struct {
	InputKind     string
	ProducedTypes map[string]bool
}

const (
	MaxDeriveDepth = 8
	MaxEnumValues  = 100
	MaxAliasLength = 100
	MaxEnumLength  = 100
	MaxEcho        = 200

	maxJSONNestingDepth = 1000
)

// --- Typed domain errors (Wave D maps these to HTTP responses) -------------------------------

// InvalidSchemaError corresponds to Python app.core.errors.InvalidSchemaError (422 invalid_schema).
type InvalidSchemaError struct {
	Code       string
	StatusCode int
	Message    string
	Reason     string
	Path       string
	Details    map[string]any
}

func (e *InvalidSchemaError) Error() string {
	return fmt.Sprintf("%s (%s at %q): %s", e.Code, e.Reason, e.Path, e.Message)
}

func (e *InvalidSchemaError) ToAppError() *apperr.Error {
	err := apperr.New(http.StatusUnprocessableEntity, "invalid_schema", e.Message)
	for k, v := range e.Details {
		err = err.With(k, v)
	}
	return err
}

// InvalidOptionsError corresponds to Python app.core.errors.InvalidOptionsError (422 invalid_options).
type InvalidOptionsError struct {
	Code       string
	StatusCode int
	Message    string
	Reason     string
	Option     string
	Details    map[string]any
}

func (e *InvalidOptionsError) Error() string {
	return fmt.Sprintf("%s (%s): %s", e.Code, e.Reason, e.Message)
}

func (e *InvalidOptionsError) ToAppError() *apperr.Error {
	err := apperr.New(http.StatusUnprocessableEntity, "invalid_options", e.Message)
	for k, v := range e.Details {
		err = err.With(k, v)
	}
	return err
}

// SemanticUnavailableError corresponds to Python app.core.errors.SemanticUnavailableError (503 ocr_semantic_unavailable).
type SemanticUnavailableError struct {
	Code       string
	StatusCode int
	Message    string
	Reason     string
	Details    map[string]any
}

func NewSemanticUnavailableError(message, reason string) *SemanticUnavailableError {
	details := map[string]any{}
	if reason != "" {
		details["reason"] = reason
	}
	return &SemanticUnavailableError{
		Code:       "ocr_semantic_unavailable",
		StatusCode: http.StatusServiceUnavailable,
		Message:    message,
		Reason:     reason,
		Details:    details,
	}
}

func (e *SemanticUnavailableError) Error() string {
	return fmt.Sprintf("%s (%s): %s", e.Code, e.Reason, e.Message)
}

func (e *SemanticUnavailableError) ToAppError() *apperr.Error {
	err := apperr.New(http.StatusServiceUnavailable, "ocr_semantic_unavailable", e.Message)
	for k, v := range e.Details {
		err = err.With(k, v)
	}
	return err
}

func refuseSchema(reason, path, message string) *InvalidSchemaError {
	if message == "" {
		message = "The field schema is outside what this service reads."
	}
	p := printable(path, MaxEcho)
	return &InvalidSchemaError{
		Code:       "invalid_schema",
		StatusCode: http.StatusUnprocessableEntity,
		Message:    message,
		Reason:     reason,
		Path:       p,
		Details:    map[string]any{"reason": reason, "path": p},
	}
}

func refuseOptions(message, reason, option string) *InvalidOptionsError {
	details := map[string]any{"reason": reason}
	if option != "" {
		details["option"] = option
	}
	return &InvalidOptionsError{
		Code:       "invalid_options",
		StatusCode: http.StatusUnprocessableEntity,
		Message:    message,
		Reason:     reason,
		Option:     option,
		Details:    details,
	}
}

// --- Value types: Date, Decimal, Limits, Derive, FieldSpec, SchemaSpec, Options --------------

// Date is a calendar date without timezone (mirrors Python datetime.date).
type Date struct {
	Year  int
	Month int
	Day   int
}

func (d Date) String() string    { return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day) }
func (d Date) ISOFormat() string { return d.String() }
func (d Date) Time() time.Time {
	return time.Date(d.Year, time.Month(d.Month), d.Day, 0, 0, 0, 0, time.UTC)
}
func (d Date) Equal(other Date) bool {
	return d.Year == other.Year && d.Month == other.Month && d.Day == other.Day
}

// ParseISODate parses strict YYYY-MM-DD (ASCII digits, Gregorian calendar year 1..9999).
func ParseISODate(s string) (Date, bool) {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return Date{}, false
	}
	for i := 0; i < 10; i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return Date{}, false
		}
	}
	y, _ := strconv.Atoi(s[0:4])
	m, _ := strconv.Atoi(s[5:7])
	d, _ := strconv.Atoi(s[8:10])
	if y < 1 || y > 9999 || m < 1 || m > 12 || d < 1 || d > 31 {
		return Date{}, false
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != m || t.Day() != d {
		return Date{}, false
	}
	return Date{Year: y, Month: m, Day: d}, true
}

// Decimal is an exact finite base-10 number: (-1)^Neg * Coeff * 10^Exp, where Coeff >= 0.
type Decimal struct {
	Neg   bool
	Coeff *big.Int // always non-negative
	Exp   int64
}

// ParseDecimal parses a finite decimal string matching Python decimal.Decimal syntax.
func ParseDecimal(raw string) (*Decimal, error) {
	s := trimUnicodeSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty decimal")
	}
	neg := false
	switch s[0] {
	case '+':
		s = s[1:]
	case '-':
		neg = true
		s = s[1:]
	}
	if s == "" {
		return nil, fmt.Errorf("missing digits")
	}

	// Split optional exponent.
	var mant, expPart string
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mant = s[:idx]
		expPart = s[idx+1:]
		if expPart == "" {
			return nil, fmt.Errorf("empty exponent")
		}
	} else {
		mant = s
	}

	var intPart, fracPart string
	if dot := strings.IndexByte(mant, '.'); dot >= 0 {
		intPart = mant[:dot]
		fracPart = mant[dot+1:]
		if strings.IndexByte(fracPart, '.') >= 0 {
			return nil, fmt.Errorf("multiple decimal points")
		}
	} else {
		intPart = mant
	}

	if intPart == "" && fracPart == "" {
		return nil, fmt.Errorf("no digits")
	}
	for i := 0; i < len(intPart); i++ {
		if intPart[i] < '0' || intPart[i] > '9' {
			return nil, fmt.Errorf("invalid digit")
		}
	}
	for i := 0; i < len(fracPart); i++ {
		if fracPart[i] < '0' || fracPart[i] > '9' {
			return nil, fmt.Errorf("invalid digit")
		}
	}

	var exp int64
	if expPart != "" {
		expNeg := false
		switch expPart[0] {
		case '+':
			expPart = expPart[1:]
		case '-':
			expNeg = true
			expPart = expPart[1:]
		}
		if expPart == "" {
			return nil, fmt.Errorf("missing exponent digits")
		}
		for i := 0; i < len(expPart); i++ {
			if expPart[i] < '0' || expPart[i] > '9' {
				return nil, fmt.Errorf("invalid exponent digit")
			}
		}
		v, err := strconv.ParseInt(expPart, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("exponent overflow")
		}
		if expNeg {
			v = -v
		}
		exp = v
	}
	exp -= int64(len(fracPart))

	digits := strings.TrimLeft(intPart+fracPart, "0")
	coeff := new(big.Int)
	if digits != "" {
		if _, ok := coeff.SetString(digits, 10); !ok {
			return nil, fmt.Errorf("invalid coefficient")
		}
	}
	return &Decimal{Neg: neg, Coeff: coeff, Exp: exp}, nil
}

// Sign returns -1, 0, or +1.
func (d *Decimal) Sign() int {
	if d.Coeff.Sign() == 0 {
		return 0
	}
	if d.Neg {
		return -1
	}
	return 1
}

// Cmp compares d and other exactly without allocating huge powers of 10.
func (d *Decimal) Cmp(other *Decimal) int {
	sd, so := d.Sign(), other.Sign()
	if sd != so {
		if sd < so {
			return -1
		}
		return 1
	}
	if sd == 0 {
		return 0
	}

	// Same non-zero sign: compare magnitudes via adjusted exponent first.
	dDigits := d.Coeff.String()
	oDigits := other.Coeff.String()
	dAdj := int64(len(dDigits)-1) + d.Exp
	oAdj := int64(len(oDigits)-1) + other.Exp

	var magCmp int
	if dAdj != oAdj {
		if dAdj < oAdj {
			magCmp = -1
		} else {
			magCmp = 1
		}
	} else {
		// Adjusted exponents match, so compare digit strings lexicographically with trailing zero padding.
		maxLen := len(dDigits)
		if len(oDigits) > maxLen {
			maxLen = len(oDigits)
		}
		for i := 0; i < maxLen; i++ {
			var dc, oc byte = '0', '0'
			if i < len(dDigits) {
				dc = dDigits[i]
			}
			if i < len(oDigits) {
				oc = oDigits[i]
			}
			if dc != oc {
				if dc < oc {
					magCmp = -1
				} else {
					magCmp = 1
				}
				break
			}
		}
	}

	if sd < 0 {
		return -magCmp
	}
	return magCmp
}

// String formats d identically to Python decimal.Decimal.__str__.
func (d *Decimal) String() string {
	digits := d.Coeff.String()
	adj := int64(len(digits)-1) + d.Exp

	var b strings.Builder
	if d.Neg {
		b.WriteByte('-')
	}
	if d.Exp <= 0 && adj >= -6 {
		if d.Exp == 0 {
			b.WriteString(digits)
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

	// Scientific notation matching Python Decimal.__str__.
	b.WriteByte(digits[0])
	if len(digits) > 1 {
		b.WriteByte('.')
		b.WriteString(digits[1:])
	}
	b.WriteByte('E')
	if adj >= 0 {
		b.WriteByte('+')
		b.WriteString(strconv.FormatInt(adj, 10))
	} else {
		b.WriteString(strconv.FormatInt(adj, 10))
	}
	return b.String()
}

// Limits mirrors schema.Limits.
type Limits struct {
	MaxBytes              int
	MaxFields             int
	MaxDepth              int
	MaxArrayItems         int
	MaxDeriveDependencies int
	MaxNameLength         int
	MaxDescriptionLength  int
	MaxAliases            int
}

// LimitsFromSettings builds Limits from config.OCRSettings.
func LimitsFromSettings(settings config.OCRSettings) Limits {
	return Limits{
		MaxBytes:              int(settings.SchemaMaxBytes),
		MaxFields:             settings.SchemaMaxFields,
		MaxDepth:              settings.SchemaMaxDepth,
		MaxArrayItems:         settings.SchemaMaxArrayItems,
		MaxDeriveDependencies: settings.SchemaMaxDeriveDeps,
		MaxNameLength:         settings.SchemaMaxNameLen,
		MaxDescriptionLength:  settings.SchemaMaxDescLen,
		MaxAliases:            settings.SchemaMaxAliases,
	}
}

// Derive mirrors schema.Derive.
type Derive struct {
	Operation string
	Sources   []string
	AsOf      *Date
}

// FieldSpec mirrors schema.FieldSpec.
type FieldSpec struct {
	Name        string
	Path        string
	Type        string
	Description *string
	Aliases     []string
	Required    bool
	Format      *string
	Enum        []string
	Pattern     *string
	Minimum     *Decimal
	Maximum     *Decimal
	MinLength   *int
	MaxLength   *int
	Derive      *Derive
	Children    []*FieldSpec
	Item        *FieldSpec
	Matcher     *CompiledPattern
}

// IsScalar reports whether the field's canonical type is a scalar.
func (f *FieldSpec) IsScalar() bool {
	return Scalars[f.Type]
}

// EnsureMatcher compiles f.Pattern into f.Matcher if Pattern is set and Matcher is nil
// (mirrors FieldSpec.__post_init__ for manually constructed specs).
func (f *FieldSpec) EnsureMatcher() error {
	if f.Pattern != nil && f.Matcher == nil {
		m, err := CompilePattern(*f.Pattern)
		if err != nil {
			return err
		}
		f.Matcher = m
	}
	return nil
}

// SchemaSpec mirrors schema.SchemaSpec.
type SchemaSpec struct {
	Root       *FieldSpec
	FieldCount int
}

// Walk returns every field, parents before children, in the caller's order.
func (s *SchemaSpec) Walk() []*FieldSpec {
	var out []*FieldSpec
	if s == nil || s.Root == nil {
		return out
	}
	stack := make([]*FieldSpec, 0, len(s.Root.Children))
	for i := len(s.Root.Children) - 1; i >= 0; i-- {
		stack = append(stack, s.Root.Children[i])
	}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		out = append(out, cur)
		if cur.Item != nil {
			stack = append(stack, cur.Item)
		}
		for i := len(cur.Children) - 1; i >= 0; i-- {
			stack = append(stack, cur.Children[i])
		}
	}
	return out
}

// Options mirrors schema.Options.
type Options struct {
	Evidence      string
	Semantic      string
	DateOrder     *string
	NumberStyle   *string
	ReferenceDate *Date
}

// DefaultOptions returns Options with the safe defaults ("standard", "auto", nil, nil, nil).
func DefaultOptions() Options {
	return Options{
		Evidence: "standard",
		Semantic: "auto",
	}
}

// --- Entry points ----------------------------------------------------------------------------

// ParseSchema parses and validates a JSON field schema string.
func ParseSchema(raw string, limits Limits) (*SchemaSpec, error) {
	return ParseSchemaBytes([]byte(raw), limits)
}

// ParseSchemaBytes parses and validates a JSON field schema byte slice.
func ParseSchemaBytes(data []byte, limits Limits) (*SchemaSpec, error) {
	if len(data) > limits.MaxBytes {
		return nil, refuseSchema("schema_too_large", "", "")
	}
	if !utf8.Valid(data) {
		return nil, refuseSchema("not_json", "", "")
	}

	val, hasLoneSurrogate, jerr := parseStrictJSON(data)
	if jerr != nil {
		return nil, refuseSchema(jerr.reason, jerr.path, "")
	}
	if val.kind != jObject {
		return nil, refuseSchema("root_not_object", "", "")
	}
	if len(val.obj.keys) == 0 {
		return nil, refuseSchema("empty_schema", "", "")
	}
	if hasLoneSurrogate {
		return nil, refuseSchema("invalid_text", "", "")
	}

	counter := &fieldCounter{limits: limits}
	children, err := parseObjectFields(val.obj, "", 0, counter)
	if err != nil {
		return nil, err
	}
	root := &FieldSpec{Name: "", Path: "", Type: "object", Children: children}
	if err := checkDerivations(root, limits); err != nil {
		return nil, err
	}
	return &SchemaSpec{Root: root, FieldCount: counter.fields}, nil
}

// ParseOptions parses and validates the optional JSON options string.
// An empty or whitespace-only string returns DefaultOptions().
func ParseOptions(raw string) (Options, error) {
	if trimUnicodeSpace(raw) == "" {
		return DefaultOptions(), nil
	}
	if !utf8.ValidString(raw) {
		return Options{}, refuseOptions("options must be a JSON object.", "not_json", "")
	}

	val, _, jerr := parseStrictJSON([]byte(raw))
	if jerr != nil {
		return Options{}, refuseOptions("options must be a JSON object.", "not_json", "")
	}
	if val.kind != jObject {
		return Options{}, refuseOptions("options must be a JSON object.", "not_object", "")
	}

	// Check for unknown option keys (sorted to match Python `sorted(set(data) - OPTION_KEYS)`).
	var unknown []string
	for _, k := range val.obj.keys {
		if !OptionKeys[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return Options{}, refuseOptions(
			"options contains a key this service does not read.",
			"unknown_option",
			printable(unknown[0], 40),
		)
	}

	choice := func(key string, allowed []string, def *string) (*string, error) {
		v, ok := val.obj.vals[key]
		if !ok {
			return def, nil
		}
		if v.kind == jNull && def == nil {
			return nil, nil
		}
		if v.kind == jString {
			for _, a := range allowed {
				if v.str == a {
					s := v.str
					return &s, nil
				}
			}
		}
		return nil, refuseOptions(
			fmt.Sprintf("%s is not one of %s.", key, pyStringList(allowed)),
			"invalid_option",
			key,
		)
	}

	var refDate *Date
	if rv, ok := val.obj.vals["reference_date"]; ok && rv.kind != jNull {
		if rv.kind != jString {
			return Options{}, refuseOptions(
				"reference_date must be an ISO date, YYYY-MM-DD.",
				"invalid_option",
				"reference_date",
			)
		}
		d, ok := ParseISODate(rv.str)
		if !ok {
			return Options{}, refuseOptions(
				"reference_date must be an ISO date, YYYY-MM-DD.",
				"invalid_option",
				"reference_date",
			)
		}
		refDate = &d
	}

	defStd := "standard"
	ev, err := choice("evidence", []string{"detailed", "minimal", "standard"}, &defStd)
	if err != nil {
		return Options{}, err
	}
	defAuto := "auto"
	sem, err := choice("semantic", []string{"auto", "off", "required"}, &defAuto)
	if err != nil {
		return Options{}, err
	}
	dateOrder, err := choice("date_order", []string{"dmy", "mdy"}, nil)
	if err != nil {
		return Options{}, err
	}
	numStyle, err := choice("number_style", []string{"en", "id"}, nil)
	if err != nil {
		return Options{}, err
	}

	return Options{
		Evidence:      *ev,
		Semantic:      *sem,
		DateOrder:     dateOrder,
		NumberStyle:   numStyle,
		ReferenceDate: refDate,
	}, nil
}

// RequireReferenceDates validates that every date derivation counting to a reference date
// has either Derive.AsOf or Options.ReferenceDate set.
func RequireReferenceDates(spec *FieldSpec, options Options) error {
	if spec == nil {
		return nil
	}
	nodes := make([]*FieldSpec, 0, len(spec.Children))
	nodes = append(nodes, spec.Children...)
	for i := 0; i < len(nodes); i++ {
		node := nodes[i]
		if node.Type == "object" {
			nodes = append(nodes, node.Children...)
		} else if node.Type == "array" && node.Item != nil && node.Item.Type == "object" {
			nodes = append(nodes, node.Item.Children...)
		}
		if node.Derive == nil {
			continue
		}
		needsDate := node.Derive.Operation == "age_in_years" ||
			(strings.HasPrefix(node.Derive.Operation, "duration_") && len(node.Derive.Sources) == 1)
		if needsDate && node.Derive.AsOf == nil && options.ReferenceDate == nil {
			return refuseSchema(
				"reference_date_required",
				node.Path,
				"A derivation counts to a reference date; give as_of in the schema or reference_date in the options.",
			)
		}
	}
	return nil
}

// --- Tree construction & validation ----------------------------------------------------------

type fieldCounter struct {
	limits Limits
	fields int
}

func (c *fieldCounter) add(path string) error {
	c.fields++
	if c.fields > c.limits.MaxFields {
		return refuseSchema("too_many_fields", path, "")
	}
	return nil
}

func joinPath(parent, name string) string {
	if parent != "" {
		return parent + "." + name
	}
	return name
}

func isValidFieldName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
				return false
			}
		} else {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
				return false
			}
		}
	}
	return true
}

func parseObjectFields(obj *jObjectVal, parentPath string, depth int, counter *fieldCounter) ([]*FieldSpec, error) {
	out := make([]*FieldSpec, 0, len(obj.keys))
	for _, name := range obj.keys {
		path := joinPath(parentPath, name)
		if utf8.RuneCountInString(name) > counter.limits.MaxNameLength || !isValidFieldName(name) {
			errPath := path
			if name == "" {
				errPath = ""
			}
			return nil, refuseSchema("invalid_field_name", errPath, "")
		}
		f, err := parseField(obj.vals[name], name, path, depth+1, counter)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func parseField(node jVal, name, path string, depth int, counter *fieldCounter) (*FieldSpec, error) {
	if err := counter.add(path); err != nil {
		return nil, err
	}
	if depth > counter.limits.MaxDepth {
		return nil, refuseSchema("schema_too_deep", path, "")
	}

	switch node.kind {
	case jString:
		return scalarFromName(node.str, name, path)

	case jArray:
		if len(node.arr) != 1 {
			return nil, refuseSchema("invalid_array", path, "")
		}
		item, err := parseItem(node.arr[0], name, path, depth, counter)
		if err != nil {
			return nil, err
		}
		return &FieldSpec{
			Name: name,
			Path: path,
			Type: "array",
			Item: item,
		}, nil

	case jObject:
		if isDescriptor(node.obj) {
			return parseDescriptor(node.obj, name, path, depth, counter)
		}
		children, err := parseObjectFields(node.obj, path, depth, counter)
		if err != nil {
			return nil, err
		}
		return &FieldSpec{
			Name:     name,
			Path:     path,
			Type:     "object",
			Children: children,
		}, nil

	default:
		return nil, refuseSchema("invalid_field", path, "")
	}
}

func parseItem(node jVal, name, path string, depth int, counter *fieldCounter) (*FieldSpec, error) {
	itemPath := path + "[]"
	if node.kind == jArray {
		return nil, refuseSchema("nested_array", itemPath, "")
	}
	if node.kind == jObject && isDescriptor(node.obj) {
		if tv, ok := node.obj.vals["type"]; ok && tv.kind == jString && tv.str == "array" {
			return nil, refuseSchema("nested_array", itemPath, "")
		}
	}

	counter.fields--
	item, err := parseField(node, name, itemPath, depth, counter)
	if err != nil {
		return nil, err
	}
	if item.IsScalar() && item.Derive != nil {
		return nil, refuseSchema("keyword_not_applicable", itemPath, "")
	}

	names := flattenedNames(item, "")
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if seen[n] {
			return nil, refuseSchema("item_name_collision", itemPath, "")
		}
		seen[n] = true
	}
	return item, nil
}

func flattenedNames(item *FieldSpec, prefix string) []string {
	var names []string
	for _, child := range item.Children {
		if child.IsScalar() {
			names = append(names, prefix+child.Name)
		} else if child.Type == "object" {
			names = append(names, flattenedNames(child, prefix+child.Name+"_")...)
		}
	}
	return names
}

func isDescriptor(obj *jObjectVal) bool {
	tv, ok := obj.vals["type"]
	if !ok || tv.kind != jString {
		return false
	}
	if _, valid := TypeNames[tv.str]; !valid && tv.str != "null" {
		return false
	}
	allDescriptor := true
	hasForeign := false
	for _, k := range obj.keys {
		if !DescriptorKeywords[k] {
			allDescriptor = false
		}
		if ForeignKeywords[k] {
			hasForeign = true
		}
	}
	return allDescriptor || hasForeign
}

func scalarFromName(typeName, name, path string) (*FieldSpec, error) {
	canonical, ok := TypeNames[typeName]
	if !ok {
		return nil, refuseSchema("unsupported_type", path, "")
	}
	if canonical == "object" {
		return nil, refuseSchema("properties_required", path, "")
	}
	if canonical == "array" {
		return nil, refuseSchema("items_required", path, "")
	}
	if canonical == "enum" {
		return nil, refuseSchema("enum_required", path, "")
	}
	return &FieldSpec{Name: name, Path: path, Type: canonical}, nil
}

func parseDescriptor(obj *jObjectVal, name, path string, depth int, counter *fieldCounter) (*FieldSpec, error) {
	limits := counter.limits
	for _, k := range obj.keys {
		if !DescriptorKeywords[k] {
			return nil, refuseSchema("unsupported_keyword", path, "")
		}
	}

	canonical, ok := TypeNames[obj.vals["type"].str]
	if !ok {
		return nil, refuseSchema("unsupported_type", path, "")
	}

	applicable := Applicable[canonical]
	for _, k := range obj.keys {
		if k == "type" || k == "description" || k == "aliases" || k == "required" {
			continue
		}
		if !applicable[k] {
			return nil, refuseSchema("keyword_not_applicable", path, "")
		}
	}

	var description *string
	if dv, ok := obj.vals["description"]; ok && dv.kind != jNull {
		if dv.kind != jString {
			return nil, refuseSchema("invalid_keyword_value", path, "")
		}
		if utf8.RuneCountInString(dv.str) > limits.MaxDescriptionLength {
			return nil, refuseSchema("description_too_long", path, "")
		}
		s := dv.str
		description = &s
	}

	var aliases []string
	if av, ok := obj.vals["aliases"]; ok {
		if av.kind != jArray {
			return nil, refuseSchema("invalid_keyword_value", path, "")
		}
		for _, elem := range av.arr {
			if elem.kind != jString {
				return nil, refuseSchema("invalid_keyword_value", path, "")
			}
		}
		if len(av.arr) > limits.MaxAliases {
			return nil, refuseSchema("too_many_aliases", path, "")
		}
		aliases = make([]string, 0, len(av.arr))
		for _, elem := range av.arr {
			if trimUnicodeSpace(elem.str) == "" || utf8.RuneCountInString(elem.str) > MaxAliasLength {
				return nil, refuseSchema("invalid_keyword_value", path, "")
			}
			aliases = append(aliases, elem.str)
		}
	}

	required := false
	if rv, ok := obj.vals["required"]; ok {
		if rv.kind != jBool {
			return nil, refuseSchema("invalid_keyword_value", path, "")
		}
		required = rv.b
	}

	spec := &FieldSpec{
		Name:        name,
		Path:        path,
		Type:        canonical,
		Description: description,
		Aliases:     aliases,
		Required:    required,
	}

	if canonical == "object" {
		pv, ok := obj.vals["properties"]
		if !ok || pv.kind != jObject || len(pv.obj.keys) == 0 {
			return nil, refuseSchema("properties_required", path, "")
		}
		children, err := parseObjectFields(pv.obj, path, depth, counter)
		if err != nil {
			return nil, err
		}
		spec.Children = children
		return spec, nil
	}

	if canonical == "array" {
		iv, ok := obj.vals["items"]
		if !ok {
			return nil, refuseSchema("items_required", path, "")
		}
		item, err := parseItem(iv, name, path, depth, counter)
		if err != nil {
			return nil, err
		}
		spec.Item = item
		return spec, nil
	}

	if canonical == "enum" {
		ev, ok := obj.vals["enum"]
		if !ok || ev.kind != jArray || len(ev.arr) == 0 {
			return nil, refuseSchema("enum_required", path, "")
		}
		if len(ev.arr) > MaxEnumValues {
			return nil, refuseSchema("enum_too_large", path, "")
		}
		values := make([]string, 0, len(ev.arr))
		seenFold := make(map[string]bool, len(ev.arr))
		for _, elem := range ev.arr {
			if elem.kind != jString || trimUnicodeSpace(elem.str) == "" || utf8.RuneCountInString(elem.str) > MaxEnumLength {
				return nil, refuseSchema("invalid_keyword_value", path, "")
			}
			values = append(values, elem.str)
		}
		for _, v := range values {
			cf := Casefold(v)
			if seenFold[cf] {
				return nil, refuseSchema("invalid_keyword_value", path, "")
			}
			seenFold[cf] = true
		}
		spec.Enum = values
	}

	if fv, ok := obj.vals["format"]; ok {
		fmtVal, err := parseFormat(canonical, fv, path)
		if err != nil {
			return nil, err
		}
		spec.Format = &fmtVal
	}

	if canonical == "string" {
		if err := applyStringRules(spec, obj, path); err != nil {
			return nil, err
		}
	}

	if Numeric[canonical] {
		if err := applyNumericRules(spec, obj, path); err != nil {
			return nil, err
		}
	}

	if dv, ok := obj.vals["derive"]; ok {
		d, err := parseDerive(dv, path)
		if err != nil {
			return nil, err
		}
		spec.Derive = d
	}

	return spec, nil
}

func parseFormat(canonical string, val jVal, path string) (string, error) {
	if val.kind != jString {
		return "", refuseSchema("unsupported_format", path, "")
	}
	if canonical == "date" || canonical == "datetime" {
		if _, ok := DateFormats[val.str]; !ok {
			return "", refuseSchema("unsupported_format", path, "")
		}
	} else {
		if _, ok := NumberFormats[val.str]; !ok {
			return "", refuseSchema("unsupported_format", path, "")
		}
	}
	return val.str, nil
}

func applyStringRules(spec *FieldSpec, obj *jObjectVal, path string) error {
	for _, key := range []string{"min_length", "max_length"} {
		v, ok := obj.vals[key]
		if !ok {
			continue
		}
		if v.kind != jInt {
			return refuseSchema("invalid_keyword_value", path, "")
		}
		n, err := strconv.Atoi(v.num)
		if err != nil || n < 0 {
			return refuseSchema("invalid_keyword_value", path, "")
		}
		if key == "min_length" {
			spec.MinLength = &n
		} else {
			spec.MaxLength = &n
		}
	}
	if spec.MinLength != nil && spec.MaxLength != nil && *spec.MinLength > *spec.MaxLength {
		return refuseSchema("invalid_range", path, "")
	}

	if pv, ok := obj.vals["pattern"]; ok {
		if pv.kind != jString {
			return refuseSchema("invalid_keyword_value", path, "")
		}
		matcher, err := CompilePattern(pv.str)
		if err != nil {
			if pr, ok := err.(*PatternRefused); ok {
				return refuseSchema(pr.Reason, path, "")
			}
			return refuseSchema("invalid_pattern", path, "")
		}
		s := pv.str
		spec.Pattern = &s
		spec.Matcher = matcher
	}
	return nil
}

func applyNumericRules(spec *FieldSpec, obj *jObjectVal, path string) error {
	for _, key := range []string{"minimum", "maximum"} {
		v, ok := obj.vals[key]
		if !ok {
			continue
		}
		var decStr string
		switch v.kind {
		case jInt:
			decStr = v.num
		case jFloat:
			f, err := strconv.ParseFloat(v.num, 64)
			if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
				return refuseSchema("invalid_keyword_value", path, "")
			}
			decStr = pyFloatStr(f)
		case jString:
			decStr = v.str
		default:
			return refuseSchema("invalid_keyword_value", path, "")
		}
		dec, err := ParseDecimal(decStr)
		if err != nil {
			return refuseSchema("invalid_keyword_value", path, "")
		}
		if key == "minimum" {
			spec.Minimum = dec
		} else {
			spec.Maximum = dec
		}
	}
	if spec.Minimum != nil && spec.Maximum != nil && spec.Minimum.Cmp(spec.Maximum) > 0 {
		return refuseSchema("invalid_range", path, "")
	}
	return nil
}

// pyFloatStr formats a finite float64 like Python's str(float) so Decimal(str(f)) matches.
func pyFloatStr(f float64) string {
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	abs := math.Abs(f)
	if abs >= 1e16 || abs < 1e-4 {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		// Go emits "1e+05" / "1e-05", matching Python.
		return s
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.ContainsRune(s, '.') {
		s += ".0"
	}
	return s
}

func parseDerive(node jVal, path string) (*Derive, error) {
	if node.kind != jObject {
		return nil, refuseSchema("invalid_keyword_value", path, "")
	}
	obj := node.obj
	for _, k := range obj.keys {
		if !DeriveKeywords[k] {
			return nil, refuseSchema("unsupported_keyword", path, "")
		}
	}

	opVal, hasOp := obj.vals["operation"]
	if !hasOp || opVal.kind != jString {
		return nil, refuseSchema("unsupported_operation", path, "")
	}
	operation := opVal.str
	if _, ok := DeriveOperations[operation]; !ok {
		return nil, refuseSchema("unsupported_operation", path, "")
	}

	hasNonNull := func(key string) (jVal, bool) {
		v, ok := obj.vals[key]
		if !ok || v.kind == jNull {
			return jVal{}, false
		}
		return v, true
	}

	var rawSources []jVal
	hasNullSource := false
	switch {
	case strings.HasPrefix(operation, "duration_"):
		fromV, fromOK := hasNonNull("from")
		toV, toOK := hasNonNull("to")
		_, asOfOK := hasNonNull("as_of")
		if !toOK && asOfOK {
			if !fromOK {
				hasNullSource = true
			} else {
				rawSources = []jVal{fromV}
			}
		} else {
			if !fromOK || !toOK {
				hasNullSource = true
			} else {
				rawSources = []jVal{fromV, toV}
			}
		}
	case operation == "sum" || operation == "difference" || operation == "product":
		opds, ok := obj.vals["operands"]
		if !ok || opds.kind != jArray {
			return nil, refuseSchema("derive_source_required", path, "")
		}
		rawSources = opds.arr
		for _, el := range rawSources {
			if el.kind == jNull {
				hasNullSource = true
				break
			}
		}
	default:
		fromV, fromOK := hasNonNull("from")
		if !fromOK {
			hasNullSource = true
		} else {
			rawSources = []jVal{fromV}
		}
	}

	if len(rawSources) == 0 || hasNullSource {
		return nil, refuseSchema("derive_source_required", path, "")
	}
	sources := make([]string, 0, len(rawSources))
	for _, sv := range rawSources {
		if sv.kind != jString || !isValidFieldName(sv.str) {
			return nil, refuseSchema("invalid_keyword_value", path, "")
		}
		sources = append(sources, sv.str)
	}

	uses := map[string]bool{"operands": true}
	if strings.HasPrefix(operation, "duration_") {
		uses = map[string]bool{"from": true, "to": true, "as_of": true}
	} else if operation == "age_in_years" {
		uses = map[string]bool{"from": true, "as_of": true}
	}
	for _, k := range obj.keys {
		if k != "operation" && !uses[k] {
			return nil, refuseSchema("derive_arity", path, "")
		}
	}
	_, asOfNotNull := hasNonNull("as_of")
	if strings.HasPrefix(operation, "duration_") && len(sources) == 2 && asOfNotNull {
		return nil, refuseSchema("derive_arity", path, "")
	}
	if strings.HasPrefix(operation, "duration_") && len(sources) > 2 {
		return nil, refuseSchema("derive_arity", path, "")
	}
	if (operation == "sum" || operation == "difference" || operation == "product") && len(sources) < 2 {
		return nil, refuseSchema("derive_arity", path, "")
	}
	if operation == "difference" && len(sources) != 2 {
		return nil, refuseSchema("derive_arity", path, "")
	}

	var asOf *Date
	if av, ok := hasNonNull("as_of"); ok {
		if av.kind != jString {
			return nil, refuseSchema("invalid_keyword_value", path, "")
		}
		d, ok := ParseISODate(av.str)
		if !ok {
			return nil, refuseSchema("invalid_keyword_value", path, "")
		}
		asOf = &d
	}

	return &Derive{Operation: operation, Sources: sources, AsOf: asOf}, nil
}

func checkDerivations(parent *FieldSpec, limits Limits) error {
	siblings := make(map[string]*FieldSpec, len(parent.Children))
	for _, child := range parent.Children {
		siblings[child.Name] = child
	}
	graph := make(map[string][]string)
	var graphOrder []string

	for _, child := range parent.Children {
		if child.Derive != nil {
			d := child.Derive
			if len(d.Sources) > limits.MaxDeriveDependencies {
				return refuseSchema("too_many_derive_dependencies", child.Path, "")
			}
			opSpec := DeriveOperations[d.Operation]
			if !opSpec.ProducedTypes[child.Type] {
				return refuseSchema("derive_type_mismatch", child.Path, "")
			}
			for _, src := range d.Sources {
				target, ok := siblings[src]
				if !ok {
					return refuseSchema("derive_unknown_field", child.Path, "")
				}
				if src == child.Name {
					return refuseSchema("derive_cycle", child.Path, "")
				}
				if opSpec.InputKind == "date" && target.Type != "date" && target.Type != "datetime" {
					return refuseSchema("derive_type_mismatch", child.Path, "")
				}
				if opSpec.InputKind == "numeric" && !Numeric[target.Type] {
					return refuseSchema("derive_type_mismatch", child.Path, "")
				}
			}
			graph[child.Name] = d.Sources
			graphOrder = append(graphOrder, child.Name)
		}

		if child.Type == "object" {
			if err := checkDerivations(child, limits); err != nil {
				return err
			}
		} else if child.Type == "array" && child.Item != nil && child.Item.Type == "object" {
			if err := checkDerivations(child.Item, limits); err != nil {
				return err
			}
		}
	}

	return checkNoCycleAndDepth(graph, graphOrder, parent.Path)
}

func checkNoCycleAndDepth(graph map[string][]string, order []string, path string) error {
	state := make(map[string]int, len(graph))
	var visit func(node string) error
	visit = func(node string) error {
		if state[node] == 1 {
			return refuseSchema("derive_cycle", path, "")
		}
		if state[node] == 2 {
			return nil
		}
		state[node] = 1
		for _, nxt := range graph[node] {
			if _, ok := graph[nxt]; ok {
				if err := visit(nxt); err != nil {
					return err
				}
			}
		}
		state[node] = 2
		return nil
	}
	for _, node := range order {
		if err := visit(node); err != nil {
			return err
		}
	}

	depths := make(map[string]int, len(graph))
	var depthOf func(node string) int
	depthOf = func(node string) int {
		if d, ok := depths[node]; ok {
			return d
		}
		best := 0
		for _, nxt := range graph[node] {
			if _, ok := graph[nxt]; ok {
				if d := depthOf(nxt); d > best {
					best = d
				}
			}
		}
		depths[node] = 1 + best
		return 1 + best
	}
	for _, node := range order {
		if depthOf(node) > MaxDeriveDepth {
			return refuseSchema("derive_chain_too_deep", joinPath(path, node), "")
		}
	}
	return nil
}

// --- Strict JSON parser (order-preserving, duplicate-rejecting, lone-surrogate-detecting) ----

type jKind int

const (
	jNull jKind = iota
	jBool
	jInt
	jFloat
	jString
	jArray
	jObject
)

type jObjectVal struct {
	keys []string
	vals map[string]jVal
}

type jVal struct {
	kind jKind
	b    bool
	num  string
	str  string
	arr  []jVal
	obj  *jObjectVal
}

type jsonParseErr struct {
	reason string
	path   string
}

type strictJSONParser struct {
	data             []byte
	pos              int
	hasLoneSurrogate bool
}

func parseStrictJSON(data []byte) (jVal, bool, *jsonParseErr) {
	p := &strictJSONParser{data: data}
	p.skipWS()
	v, err := p.parseValue(0)
	if err != nil {
		return jVal{}, p.hasLoneSurrogate, err
	}
	p.skipWS()
	if p.pos != len(p.data) {
		return jVal{}, p.hasLoneSurrogate, &jsonParseErr{reason: "not_json"}
	}
	return v, p.hasLoneSurrogate, nil
}

func (p *strictJSONParser) skipWS() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func (p *strictJSONParser) parseValue(depth int) (jVal, *jsonParseErr) {
	if depth > maxJSONNestingDepth {
		return jVal{}, &jsonParseErr{reason: "not_json"}
	}
	p.skipWS()
	if p.pos >= len(p.data) {
		return jVal{}, &jsonParseErr{reason: "not_json"}
	}
	switch p.data[p.pos] {
	case '{':
		return p.parseObject(depth + 1)
	case '[':
		return p.parseArray(depth + 1)
	case '"':
		s, _, err := p.parseString()
		if err != nil {
			return jVal{}, err
		}
		return jVal{kind: jString, str: s}, nil
	case 't':
		if p.consumeLiteral("true") {
			return jVal{kind: jBool, b: true}, nil
		}
		return jVal{}, &jsonParseErr{reason: "not_json"}
	case 'f':
		if p.consumeLiteral("false") {
			return jVal{kind: jBool, b: false}, nil
		}
		return jVal{}, &jsonParseErr{reason: "not_json"}
	case 'n':
		if p.consumeLiteral("null") {
			return jVal{kind: jNull}, nil
		}
		return jVal{}, &jsonParseErr{reason: "not_json"}
	default:
		if p.data[p.pos] == '-' || (p.data[p.pos] >= '0' && p.data[p.pos] <= '9') {
			return p.parseNumber()
		}
		return jVal{}, &jsonParseErr{reason: "not_json"}
	}
}

func (p *strictJSONParser) consumeLiteral(lit string) bool {
	if p.pos+len(lit) > len(p.data) {
		return false
	}
	if string(p.data[p.pos:p.pos+len(lit)]) != lit {
		return false
	}
	p.pos += len(lit)
	return true
}

func (p *strictJSONParser) parseObject(depth int) (jVal, *jsonParseErr) {
	p.pos++ // skip '{'
	p.skipWS()
	obj := &jObjectVal{vals: map[string]jVal{}}
	if p.pos < len(p.data) && p.data[p.pos] == '}' {
		p.pos++
		return jVal{kind: jObject, obj: obj}, nil
	}
	// rawSeen preserves distinct lone surrogates so \ud800 and \ud801 don't falsely collide.
	rawSeen := map[string]bool{}
	for {
		p.skipWS()
		if p.pos >= len(p.data) || p.data[p.pos] != '"' {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
		key, rawKey, err := p.parseString()
		if err != nil {
			return jVal{}, err
		}
		p.skipWS()
		if p.pos >= len(p.data) || p.data[p.pos] != ':' {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
		p.pos++
		val, err := p.parseValue(depth)
		if err != nil {
			return jVal{}, err
		}
		if rawSeen[rawKey] {
			return jVal{}, &jsonParseErr{reason: "duplicate_key", path: printable(key, 64)}
		}
		rawSeen[rawKey] = true
		obj.keys = append(obj.keys, key)
		obj.vals[key] = val

		p.skipWS()
		if p.pos >= len(p.data) {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
		if p.data[p.pos] == '}' {
			p.pos++
			return jVal{kind: jObject, obj: obj}, nil
		}
		if p.data[p.pos] != ',' {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
		p.pos++
	}
}

func (p *strictJSONParser) parseArray(depth int) (jVal, *jsonParseErr) {
	p.pos++ // skip '['
	p.skipWS()
	var arr []jVal
	if p.pos < len(p.data) && p.data[p.pos] == ']' {
		p.pos++
		return jVal{kind: jArray, arr: arr}, nil
	}
	for {
		val, err := p.parseValue(depth)
		if err != nil {
			return jVal{}, err
		}
		arr = append(arr, val)
		p.skipWS()
		if p.pos >= len(p.data) {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
		if p.data[p.pos] == ']' {
			p.pos++
			return jVal{kind: jArray, arr: arr}, nil
		}
		if p.data[p.pos] != ',' {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
		p.pos++
	}
}

func (p *strictJSONParser) parseString() (string, string, *jsonParseErr) {
	p.pos++ // skip '"'
	var out strings.Builder
	var raw strings.Builder
	hasSurr := false
	for p.pos < len(p.data) {
		b := p.data[p.pos]
		if b == '"' {
			p.pos++
			s := out.String()
			if !hasSurr {
				return s, s, nil
			}
			return s, raw.String(), nil
		}
		if b < 0x20 {
			return "", "", &jsonParseErr{reason: "not_json"}
		}
		if b == '\\' {
			p.pos++
			if p.pos >= len(p.data) {
				return "", "", &jsonParseErr{reason: "not_json"}
			}
			esc := p.data[p.pos]
			p.pos++
			switch esc {
			case '"', '\\', '/':
				out.WriteByte(esc)
				if hasSurr {
					raw.WriteByte(esc)
				}
			case 'b':
				out.WriteByte('\b')
				if hasSurr {
					raw.WriteByte('\b')
				}
			case 'f':
				out.WriteByte('\f')
				if hasSurr {
					raw.WriteByte('\f')
				}
			case 'n':
				out.WriteByte('\n')
				if hasSurr {
					raw.WriteByte('\n')
				}
			case 'r':
				out.WriteByte('\r')
				if hasSurr {
					raw.WriteByte('\r')
				}
			case 't':
				out.WriteByte('\t')
				if hasSurr {
					raw.WriteByte('\t')
				}
			case 'u':
				u1, ok := p.readHex4()
				if !ok {
					return "", "", &jsonParseErr{reason: "not_json"}
				}
				if u1 >= 0xD800 && u1 <= 0xDBFF {
					// High surrogate: check if immediately followed by low surrogate \uDC00..\uDFFF.
					if p.pos+6 <= len(p.data) && p.data[p.pos] == '\\' && p.data[p.pos+1] == 'u' {
						save := p.pos
						p.pos += 2
						if u2, ok2 := p.readHex4(); ok2 && u2 >= 0xDC00 && u2 <= 0xDFFF {
							r := utf16.DecodeRune(rune(u1), rune(u2))
							out.WriteRune(r)
							if hasSurr {
								raw.WriteRune(r)
							}
							continue
						}
						p.pos = save
					}
					// Lone high surrogate.
					if !hasSurr {
						raw.WriteString(out.String())
						hasSurr = true
					}
					p.hasLoneSurrogate = true
					out.WriteRune('\ufffd')
					fmt.Fprintf(&raw, "\x00SURR%04x\x00", u1)
				} else if u1 >= 0xDC00 && u1 <= 0xDFFF {
					// Lone low surrogate.
					if !hasSurr {
						raw.WriteString(out.String())
						hasSurr = true
					}
					p.hasLoneSurrogate = true
					out.WriteRune('\ufffd')
					fmt.Fprintf(&raw, "\x00SURR%04x\x00", u1)
				} else {
					out.WriteRune(rune(u1))
					if hasSurr {
						raw.WriteRune(rune(u1))
					}
				}
			default:
				return "", "", &jsonParseErr{reason: "not_json"}
			}
			continue
		}
		if b < 0x80 {
			out.WriteByte(b)
			if hasSurr {
				raw.WriteByte(b)
			}
			p.pos++
		} else {
			r, sz := utf8.DecodeRune(p.data[p.pos:])
			out.WriteRune(r)
			if hasSurr {
				raw.WriteRune(r)
			}
			p.pos += sz
		}
	}
	return "", "", &jsonParseErr{reason: "not_json"}
}

func (p *strictJSONParser) readHex4() (uint16, bool) {
	if p.pos+4 > len(p.data) {
		return 0, false
	}
	var v uint16
	for i := 0; i < 4; i++ {
		c := p.data[p.pos+i]
		var d uint16
		switch {
		case c >= '0' && c <= '9':
			d = uint16(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint16(c-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | d
	}
	p.pos += 4
	return v, true
}

func (p *strictJSONParser) parseNumber() (jVal, *jsonParseErr) {
	start := p.pos
	if p.pos < len(p.data) && p.data[p.pos] == '-' {
		p.pos++
	}
	if p.pos >= len(p.data) {
		return jVal{}, &jsonParseErr{reason: "not_json"}
	}
	if p.data[p.pos] == '0' {
		p.pos++
		// Leading zeros like 01 are not valid JSON.
		if p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
	} else if p.data[p.pos] >= '1' && p.data[p.pos] <= '9' {
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	} else {
		return jVal{}, &jsonParseErr{reason: "not_json"}
	}

	isFloat := false
	if p.pos < len(p.data) && p.data[p.pos] == '.' {
		isFloat = true
		p.pos++
		if p.pos >= len(p.data) || p.data[p.pos] < '0' || p.data[p.pos] > '9' {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	}
	if p.pos < len(p.data) && (p.data[p.pos] == 'e' || p.data[p.pos] == 'E') {
		isFloat = true
		p.pos++
		if p.pos < len(p.data) && (p.data[p.pos] == '+' || p.data[p.pos] == '-') {
			p.pos++
		}
		if p.pos >= len(p.data) || p.data[p.pos] < '0' || p.data[p.pos] > '9' {
			return jVal{}, &jsonParseErr{reason: "not_json"}
		}
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	}

	raw := string(p.data[start:p.pos])
	if isFloat {
		return jVal{kind: jFloat, num: raw}, nil
	}
	return jVal{kind: jInt, num: raw}, nil
}

// --- Unicode helpers (printable, trimUnicodeSpace, Casefold) ---------------------------------

func printable(text string, limit int) string {
	var b strings.Builder
	count := 0
	for _, r := range text {
		if count >= limit {
			break
		}
		if r >= 0xD800 && r <= 0xDFFF {
			b.WriteRune('\ufffd')
		} else {
			b.WriteRune(r)
		}
		count++
	}
	return b.String()
}

func trimUnicodeSpace(s string) string {
	return strings.TrimFunc(s, isUnicodeSpace)
}

func pyStringList(items []string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('\'')
		b.WriteString(s)
		b.WriteByte('\'')
	}
	b.WriteByte(']')
	return b.String()
}

// Casefold implements full Unicode casefolding matching Python str.casefold().
func Casefold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0x13a0 && r <= 0x13f5 {
			b.WriteRune(r)
			continue
		}
		if r >= 0x13f8 && r <= 0x13fd {
			b.WriteRune(r - 8)
			continue
		}
		if r >= 0xab70 && r <= 0xabbf {
			b.WriteRune(r - 0xab70 + 0x13a0)
			continue
		}
		if repl, ok := fullCasefoldMap[r]; ok {
			b.WriteString(repl)
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// fullCasefoldMap holds all Unicode code points (outside Cherokee ranges) whose Python
// str.casefold() differs from Go unicode.ToLower(r).
var fullCasefoldMap = map[rune]string{
	0x00b5: "\u03bc", 0x00df: "ss", 0x0130: "i\u0307", 0x0149: "\u02bcn",
	0x017f: "s", 0x01f0: "j\u030c", 0x0345: "\u03b9", 0x0390: "\u03b9\u0308\u0301",
	0x03b0: "\u03c5\u0308\u0301", 0x03c2: "\u03c3", 0x03d0: "\u03b2", 0x03d1: "\u03b8",
	0x03d5: "\u03c6", 0x03d6: "\u03c0", 0x03f0: "\u03ba", 0x03f1: "\u03c1",
	0x03f5: "\u03b5", 0x0587: "\u0565\u0582", 0x1c80: "\u0432", 0x1c81: "\u0434",
	0x1c82: "\u043e", 0x1c83: "\u0441", 0x1c84: "\u0442", 0x1c85: "\u0442",
	0x1c86: "\u044a", 0x1c87: "\u0463", 0x1c88: "\ua64b", 0x1e96: "h\u0331",
	0x1e97: "t\u0308", 0x1e98: "w\u030a", 0x1e99: "y\u030a", 0x1e9a: "a\u02be",
	0x1e9b: "\u1e61", 0x1e9e: "ss", 0x1f50: "\u03c5\u0313", 0x1f52: "\u03c5\u0313\u0300",
	0x1f54: "\u03c5\u0313\u0301", 0x1f56: "\u03c5\u0313\u0342", 0x1f80: "\u1f00\u03b9", 0x1f81: "\u1f01\u03b9",
	0x1f82: "\u1f02\u03b9", 0x1f83: "\u1f03\u03b9", 0x1f84: "\u1f04\u03b9", 0x1f85: "\u1f05\u03b9",
	0x1f86: "\u1f06\u03b9", 0x1f87: "\u1f07\u03b9", 0x1f88: "\u1f00\u03b9", 0x1f89: "\u1f01\u03b9",
	0x1f8a: "\u1f02\u03b9", 0x1f8b: "\u1f03\u03b9", 0x1f8c: "\u1f04\u03b9", 0x1f8d: "\u1f05\u03b9",
	0x1f8e: "\u1f06\u03b9", 0x1f8f: "\u1f07\u03b9", 0x1f90: "\u1f20\u03b9", 0x1f91: "\u1f21\u03b9",
	0x1f92: "\u1f22\u03b9", 0x1f93: "\u1f23\u03b9", 0x1f94: "\u1f24\u03b9", 0x1f95: "\u1f25\u03b9",
	0x1f96: "\u1f26\u03b9", 0x1f97: "\u1f27\u03b9", 0x1f98: "\u1f20\u03b9", 0x1f99: "\u1f21\u03b9",
	0x1f9a: "\u1f22\u03b9", 0x1f9b: "\u1f23\u03b9", 0x1f9c: "\u1f24\u03b9", 0x1f9d: "\u1f25\u03b9",
	0x1f9e: "\u1f26\u03b9", 0x1f9f: "\u1f27\u03b9", 0x1fa0: "\u1f60\u03b9", 0x1fa1: "\u1f61\u03b9",
	0x1fa2: "\u1f62\u03b9", 0x1fa3: "\u1f63\u03b9", 0x1fa4: "\u1f64\u03b9", 0x1fa5: "\u1f65\u03b9",
	0x1fa6: "\u1f66\u03b9", 0x1fa7: "\u1f67\u03b9", 0x1fa8: "\u1f60\u03b9", 0x1fa9: "\u1f61\u03b9",
	0x1faa: "\u1f62\u03b9", 0x1fab: "\u1f63\u03b9", 0x1fac: "\u1f64\u03b9", 0x1fad: "\u1f65\u03b9",
	0x1fae: "\u1f66\u03b9", 0x1faf: "\u1f67\u03b9", 0x1fb2: "\u1f70\u03b9", 0x1fb3: "\u03b1\u03b9",
	0x1fb4: "\u03ac\u03b9", 0x1fb6: "\u03b1\u0342", 0x1fb7: "\u03b1\u0342\u03b9", 0x1fbc: "\u03b1\u03b9",
	0x1fbe: "\u03b9", 0x1fc2: "\u1f74\u03b9", 0x1fc3: "\u03b7\u03b9", 0x1fc4: "\u03ae\u03b9",
	0x1fc6: "\u03b7\u0342", 0x1fc7: "\u03b7\u0342\u03b9", 0x1fcc: "\u03b7\u03b9", 0x1fd2: "\u03b9\u0308\u0300",
	0x1fd3: "\u03b9\u0308\u0301", 0x1fd6: "\u03b9\u0342", 0x1fd7: "\u03b9\u0308\u0342", 0x1fe2: "\u03c5\u0308\u0300",
	0x1fe3: "\u03c5\u0308\u0301", 0x1fe4: "\u03c1\u0313", 0x1fe6: "\u03c5\u0342", 0x1fe7: "\u03c5\u0308\u0342",
	0x1ff2: "\u1f7c\u03b9", 0x1ff3: "\u03c9\u03b9", 0x1ff4: "\u03ce\u03b9", 0x1ff6: "\u03c9\u0342",
	0x1ff7: "\u03c9\u0342\u03b9", 0x1ffc: "\u03c9\u03b9", 0xfb00: "ff", 0xfb01: "fi",
	0xfb02: "fl", 0xfb03: "ffi", 0xfb04: "ffl", 0xfb05: "st",
	0xfb06: "st", 0xfb13: "\u0574\u0576", 0xfb14: "\u0574\u0565", 0xfb15: "\u0574\u056b",
	0xfb16: "\u057e\u0576", 0xfb17: "\u0574\u056d",
}
