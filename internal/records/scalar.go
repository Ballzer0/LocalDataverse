package records

// Scalar is a structural record value. Its zero value represents explicit
// null; absence is represented by omission from the containing field map.
// The private tag prevents accidental primitive coercion at the store.
type Scalar struct {
	kind    LiteralKind
	text    string
	flag    bool
	integer int32
	bigint  int64
}

func TextValue(value string) Scalar   { return Scalar{kind: StringLiteral, text: value} }
func BooleanValue(value bool) Scalar  { return Scalar{kind: BooleanLiteral, flag: value} }
func IntegerValue(value int32) Scalar { return Scalar{kind: IntegerLiteral, integer: value} }
func BigIntValue(value int64) Scalar  { return Scalar{kind: bigIntLiteral, bigint: value} }

// BigInt admits both exact integer widths; Integer never admits a wide value.
func (v Scalar) BigInt() (int64, bool) {
	if v.kind == IntegerLiteral {
		return int64(v.integer), true
	}
	return v.bigint, v.kind == bigIntLiteral
}
func (v Scalar) Integer() (int32, bool) { return v.integer, v.kind == IntegerLiteral }
func (v Scalar) IsNull() bool           { return v.kind == 0 }
func (v Scalar) Text() (string, bool)   { return v.text, v.kind == StringLiteral }
func (v Scalar) Boolean() (bool, bool)  { return v.flag, v.kind == BooleanLiteral }

// Value returns the native value for JSON projection or validated parameter binding.
func (v Scalar) Value() any {
	switch v.kind {
	case StringLiteral:
		return v.text
	case BooleanLiteral:
		return v.flag
	case IntegerLiteral:
		return v.integer
	case bigIntLiteral:
		return v.bigint
	default:
		return nil
	}
}
