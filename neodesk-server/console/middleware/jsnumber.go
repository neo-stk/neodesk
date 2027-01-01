package middleware

import (
	"math"
	"strconv"
)

// jsNumber reads a JSON number the way JavaScript does: as a float64. A
// literal too large for one is infinite.
func jsNumber(literal string) float64 {
	f, err := strconv.ParseFloat(literal, 64)
	if err != nil && !math.IsInf(f, 0) {
		return math.NaN()
	}
	return f
}
