package records

import (
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/decimal"
)

// Scalar is a structural record value. Its zero value represents explicit
// null; absence is represented by omission from the containing field map.
// The private tag prevents accidental primitive coercion at the store.
type Scalar struct {
	kind                  LiteralKind
	text                  string
	flag                  bool
	integer               int32
	bigint                int64
	decimal               decimal.Value
	double                float64
	stringIntegerEncoding bool
}

func GUIDValue(value string) Scalar   { return Scalar{kind: GUIDLiteral, text: value} }
func (v Scalar) GUID() (string, bool) { return v.text, v.kind == GUIDLiteral }
func DateValue(value string) Scalar   { return Scalar{kind: DateLiteral, text: value} }
func DateTimeOffsetValue(value string) Scalar {
	return Scalar{kind: DateTimeOffsetLiteral, text: value}
}
func TextValue(value string) Scalar           { return Scalar{kind: StringLiteral, text: value} }
func BooleanValue(value bool) Scalar          { return Scalar{kind: BooleanLiteral, flag: value} }
func IntegerValue(value int32) Scalar         { return Scalar{kind: IntegerLiteral, integer: value} }
func BigIntValue(value int64) Scalar          { return Scalar{kind: bigIntLiteral, bigint: value} }
func DoubleInput(raw string) Scalar           { return Scalar{kind: doubleInputLiteral, text: raw} }
func DoubleValue(value float64) Scalar        { return Scalar{kind: DoubleLiteral, double: value} }
func DecimalValue(value decimal.Value) Scalar { return Scalar{kind: DecimalLiteral, decimal: value} }

// MaxMultiSelectValues is the Dataverse maximum number of selected options.
// The scalar is encoded as a separate tagged wire string, not a text value.
const MaxMultiSelectValues = 150

func MultiSelectValue(values []int32) (Scalar, bool) {
	if len(values) > MaxMultiSelectValues {
		return Scalar{}, false
	}
	seen := make(map[int32]bool, len(values))
	parts := make([]string, len(values))
	for i, n := range values {
		if seen[n] {
			return Scalar{}, false
		}
		seen[n] = true
		parts[i] = strconv.FormatInt(int64(n), 10)
	}
	return Scalar{kind: multiSelectLiteral, text: strings.Join(parts, ",")}, true
}

// MultiSelectOptions returns the validated selection in its wire order.
// Ordinary string inputs never acquire this tag. Each call returns a fresh slice.
func (v Scalar) MultiSelectOptions() ([]int32, bool) {
	if v.kind != multiSelectLiteral {
		return nil, false
	}
	if v.text == "" {
		return []int32{}, true
	}
	parts := strings.Split(v.text, ",")
	values := make([]int32, len(parts))
	for i, part := range parts {
		n, err := strconv.ParseInt(part, 10, 32)
		if err != nil {
			return nil, false
		}
		values[i] = int32(n)
	}
	return values, true
}

// WithStringIntegerEncoding records the negotiated input representation.
// The catalog, not the parser, decides whether a string is text or Int64.
// Int32 fields and strings retain their original type checks.
func (v Scalar) WithStringIntegerEncoding() Scalar {
	v.stringIntegerEncoding = true
	return v
}

// SameLiteral compares the primitive tag and exact value, independent of
// input-media formatting. Alternate-key members have already been typed
// against their catalog definition and do not support BigInt.
func (v Scalar) SameLiteral(other Scalar) bool {
	v.stringIntegerEncoding, other.stringIntegerEncoding = false, false
	return v == other
}

// BigInt admits both exact integer widths in the default representation.
// A string-number request instead requires an exact integer string for
// BigInt, but does not coerce strings in other kinds of fields.
func (v Scalar) BigInt() (int64, bool) {
	if v.stringIntegerEncoding {
		if v.kind != StringLiteral {
			return 0, false
		}
		n, err := strconv.ParseInt(v.text, 10, 64)
		return n, err == nil
	}
	if v.kind == IntegerLiteral {
		return int64(v.integer), true
	}
	return v.bigint, v.kind == bigIntLiteral
}

// Decimal resolves the exact numeric representation only for a Decimal
// property. Text or exponent notation never implicitly becomes a number.
func (v Scalar) Decimal() (decimal.Value, bool) {
	if v.stringIntegerEncoding {
		if v.kind != StringLiteral {
			return decimal.Value{}, false
		}
		return decimal.Parse(v.text)
	}
	switch v.kind {
	case DecimalLiteral:
		return v.decimal, v.decimal.String() != ""
	case IntegerLiteral:
		return decimal.Parse(strconv.FormatInt(int64(v.integer), 10))
	case bigIntLiteral:
		return decimal.Parse(strconv.FormatInt(v.bigint, 10))
	default:
		return decimal.Value{}, false
	}
}

// DoubleNumericText retains exact JSON numeric input until precision and
// platform range validation. IEEE754Compatible applies to Decimal and Int64,
// not Double; quoted strings are never numeric Double input.
func (v Scalar) DoubleNumericText() (string, bool) {
	switch v.kind {
	case IntegerLiteral:
		return strconv.FormatInt(int64(v.integer), 10), true
	case bigIntLiteral:
		return strconv.FormatInt(v.bigint, 10), true
	case DecimalLiteral:
		return v.decimal.String(), v.decimal.String() != ""
	case doubleInputLiteral:
		return v.text, v.text != ""
	default:
		return "", false
	}
}
func (v Scalar) Integer() (int32, bool) { return v.integer, v.kind == IntegerLiteral }
func (v Scalar) IsNull() bool           { return v.kind == 0 }

// TemporalLiteral preserves the typed URL operand without treating it
// as a JSON text value (or vice versa).
func (v Scalar) TemporalLiteral() (string, LiteralKind, bool) {
	return v.text, v.kind, v.kind == DateLiteral || v.kind == DateTimeOffsetLiteral
}
func (v Scalar) Text() (string, bool)  { return v.text, v.kind == StringLiteral }
func (v Scalar) Boolean() (bool, bool) { return v.flag, v.kind == BooleanLiteral }

// Value returns the native value for JSON projection or validated parameter binding.
func (v Scalar) Value() any {
	switch v.kind {
	case StringLiteral, GUIDLiteral, DateLiteral, DateTimeOffsetLiteral, multiSelectLiteral:
		return v.text
	case BooleanLiteral:
		return v.flag
	case IntegerLiteral:
		return v.integer
	case bigIntLiteral:
		return v.bigint
	case DoubleLiteral:
		return v.double
	case DecimalLiteral:
		return v.decimal
	default:
		return nil
	}
}
