package face

import (
	"fmt"
	"math"
	"strconv"
)

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }

// pyPercent is Python's f"{x:.0%}": multiply by 100, round half to even, no decimals.
func pyPercent(x float64) string {
	return strconv.FormatFloat(math.RoundToEven(x*100), 'f', 0, 64) + "%"
}

func roundDecimal(x float64, places int) float64 {
	s := strconv.FormatFloat(x, 'f', places, 64) // correctly rounded decimal, like Python's round()
	v, _ := strconv.ParseFloat(s, 64)
	return v
}
