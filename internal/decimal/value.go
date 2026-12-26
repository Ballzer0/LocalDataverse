// Package decimal provides an exact, finite, bounded decimal value shared
// by catalog discovery and record operations. No floating point is involved.
package decimal

import (
	"errors"
	"math/big"
	"regexp"
	"strings"
)

var literal = regexp.MustCompile(`^[+-]?[0-9]+(?:\.[0-9]+)?$`)

// Value is immutable and canonical (long notation; no insignificant zeroes).
// Its zero value is invalid; nullable properties use a pointer.
type Value struct{ text string }

func Parse(raw string) (Value, bool) {
	// Bound both CPU and allocations for untrusted numeric literals.
	if len(raw) == 0 || len(raw) > 64 || !literal.MatchString(raw) {
		return Value{}, false
	}
	negative := strings.HasPrefix(raw, "-")
	raw = strings.TrimPrefix(strings.TrimPrefix(raw, "-"), "+")
	whole, fraction, _ := strings.Cut(raw, ".")
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	fraction = strings.TrimRight(fraction, "0")
	if fraction != "" {
		whole += "." + fraction
	}
	if negative && whole != "0" {
		whole = "-" + whole
	}
	return Value{text: whole}, true
}

func (d Value) String() string { return d.text }

func (d Value) MarshalJSON() ([]byte, error) {
	if d.text == "" {
		return nil, errors.New("uninitialized decimal")
	}
	return []byte(d.text), nil
}

func (d Value) Scale() int {
	_, fraction, _ := strings.Cut(d.text, ".")
	return len(fraction)
}

func (d Value) Compare(other Value) int {
	a, aOK := new(big.Rat).SetString(d.text)
	b, bOK := new(big.Rat).SetString(other.text)
	if !aOK || !bOK {
		panic("comparison of uninitialized decimal")
	}
	return a.Cmp(b)
}

// Dataverse Decimal supports +/-100 billion and at most ten fractional
// digits. Additional catalog/physical bounds can make a field narrower.
func (d Value) FitsDataverse() bool {
	lo, _ := Parse("-100000000000")
	hi, _ := Parse("100000000000")
	return d.text != "" && d.Scale() <= 10 && d.Compare(lo) >= 0 && d.Compare(hi) <= 0
}
