package fields

import (
	"math"
	"math/big"
	"strings"
)

// Port of app/services/ocr/fields/derive.py: the only computation a schema can ask for.
// The arithmetic is exact; a result that cannot be carried exactly is refused with a reason.

type derivation struct {
	value         any
	steps         []string
	referenceDate *Date
}

func derivedDay(value any) (Date, bool) {
	switch v := value.(type) {
	case Date:
		return v, true
	case *Date:
		if v != nil {
			return *v, true
		}
	case DateTime:
		return v.Date(), true
	case *DateTime:
		if v != nil {
			return v.Date(), true
		}
	}
	return Date{}, false
}

func wholeMonths(start, end Date) int {
	months := (end.Year-start.Year)*12 + (end.Month - start.Month)
	if end.Day < start.Day {
		months--
	}
	return months
}

func derivedNumber(value any) (*Decimal, error) {
	switch v := value.(type) {
	case *Decimal:
		return v, nil
	case *big.Int:
		return &Decimal{Neg: v.Sign() < 0, Coeff: new(big.Int).Abs(v)}, nil
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return nil, &ValueRejected{Reason: "number_too_large"}
		}
		return ParseDecimal(pyFloatStr(v))
	}
	return nil, &ValueRejected{Reason: "not_a_number"}
}

// signedAt returns the signed coefficient of d expressed at exponent exp (exp <= d.Exp).
func signedAt(d *Decimal, exp int64) *big.Int {
	out := new(big.Int).Mul(d.Coeff, pow10(d.Exp-exp))
	if d.Neg {
		out.Neg(out)
	}
	return out
}

func addExact(a, b *Decimal) *Decimal {
	exp := min(a.Exp, b.Exp)
	sum := new(big.Int).Add(signedAt(a, exp), signedAt(b, exp))
	neg := sum.Sign() < 0 || (sum.Sign() == 0 && a.Neg && b.Neg)
	return &Decimal{Neg: neg, Coeff: sum.Abs(sum), Exp: exp}
}

func multiplyExact(a, b *Decimal) *Decimal {
	return &Decimal{Neg: a.Neg != b.Neg, Coeff: new(big.Int).Mul(a.Coeff, b.Coeff), Exp: a.Exp + b.Exp}
}

// tidyDecimal drops the zeros the arithmetic left behind, never below two places.
func tidyDecimal(value any) (any, error) {
	d, ok := value.(*Decimal)
	if !ok {
		return value, nil
	}
	reduced, ok := decimalStripZeros(d, decimalNormPrec)
	if !ok {
		return nil, &ValueRejected{Reason: "number_too_large"}
	}
	if reduced.Exp <= -2 {
		return reduced, nil
	}
	cents, ok := decimalQuantizeToCents(reduced, decimalNormPrec)
	if !ok {
		return nil, &ValueRejected{Reason: "number_too_large"}
	}
	return cents, nil
}

func computeDerivation(derive *Derive, spec *FieldSpec, values map[string]any, referenceDate *Date) (derivation, error) {
	operation := derive.Operation
	asOf := derive.AsOf
	if asOf == nil {
		asOf = referenceDate
	}
	steps := []string{"derived:" + operation}

	if operation == "age_in_years" || strings.HasPrefix(operation, "duration_") {
		start, ok := derivedDay(values[derive.Sources[0]])
		if !ok {
			return derivation{}, &ValueRejected{Reason: "not_a_number"}
		}
		var end Date
		var used *Date
		if len(derive.Sources) == 2 {
			end, ok = derivedDay(values[derive.Sources[1]])
			if !ok {
				return derivation{}, &ValueRejected{Reason: "not_a_number"}
			}
		} else {
			if asOf == nil {
				return derivation{}, &ValueRejected{Reason: "reference_date_required"}
			}
			end, used = *asOf, asOf
		}
		if end.Time().Before(start.Time()) {
			if operation == "age_in_years" {
				return derivation{}, &ValueRejected{Reason: "date_in_future"}
			}
			return derivation{}, &ValueRejected{Reason: "negative_duration"}
		}
		var amount int64
		switch operation {
		case "duration_days":
			amount = (end.Time().Unix() - start.Time().Unix()) / 86400
		case "duration_months":
			amount = int64(wholeMonths(start, end))
		default:
			amount = int64(wholeMonths(start, end) / 12)
		}
		value, err := CoerceNumber(spec, &Decimal{Coeff: big.NewInt(amount)})
		if err != nil {
			return derivation{}, err
		}
		return derivation{value: value, steps: steps, referenceDate: used}, nil
	}

	operands := make([]*Decimal, 0, len(derive.Sources))
	for _, name := range derive.Sources {
		n, err := derivedNumber(values[name])
		if err != nil {
			return derivation{}, err
		}
		operands = append(operands, n)
	}
	var result *Decimal
	switch operation {
	case "sum":
		result = &Decimal{Coeff: new(big.Int)}
		for _, o := range operands {
			result = addExact(result, o)
		}
	case "difference":
		negated := &Decimal{Neg: !operands[1].Neg, Coeff: operands[1].Coeff, Exp: operands[1].Exp}
		result = addExact(operands[0], negated)
	default:
		result = &Decimal{Coeff: big.NewInt(1)}
		for _, o := range operands {
			result = multiplyExact(result, o)
		}
	}
	within, err := WithinDigits(result)
	if err != nil {
		return derivation{}, err
	}
	coerced, err := CoerceNumber(spec, within)
	if err != nil {
		return derivation{}, err
	}
	value, err := tidyDecimal(coerced)
	if err != nil {
		return derivation{}, err
	}
	return derivation{value: value, steps: steps}, nil
}
