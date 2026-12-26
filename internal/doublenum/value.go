// Package doublenum validates Dataverse Double writes before binary64 conversion.
package doublenum

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

var numeric = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

// ParseWrite rejects values outside the platform range or precision instead
// of silently rounding decimal places. Conversion to binary64 itself is
// necessarily approximate; configured bounds compare the actual stored value.
// A missing precision uses only the platform maximum, never an assumed default.
func ParseWrite(raw string, precision *int32, minValue, maxValue *float64) (float64, bool) {
	if len(raw) == 0 || len(raw) > 64 || !numeric.MatchString(raw) {
		return 0, false
	}
	if i := strings.IndexAny(raw, "eE"); i >= 0 {
		exponent, err := strconv.ParseInt(raw[i+1:], 10, 32)
		if err != nil || exponent < -64 || exponent > 64 {
			return 0, false
		}
	}
	places := int32(5)
	if precision != nil {
		places = *precision
	}
	if places < 0 || places > 5 {
		return 0, false
	}
	exact, ok := new(big.Rat).SetString(raw)
	if !ok || exact.Cmp(big.NewRat(-100000000000, 1)) < 0 || exact.Cmp(big.NewRat(100000000000, 1)) > 0 {
		return 0, false
	}
	scale := int64(1)
	for i := int32(0); i < places; i++ {
		scale *= 10
	}
	if !new(big.Rat).Mul(exact, big.NewRat(scale, 1)).IsInt() {
		return 0, false
	}
	v, _ := exact.Float64()
	if math.IsNaN(v) || math.IsInf(v, 0) || (minValue != nil && v < *minValue) || (maxValue != nil && v > *maxValue) {
		return 0, false
	}
	return v, true
}
