package records

// Scalar is a structural record value. Its zero value represents explicit
// null; absence is represented by omission from the containing field map.
// The private tag prevents accidental primitive coercion at the store.
type Scalar struct {
	kind    LiteralKind
	text    string
	flag    bool
	integer int32
}

func TextValue(value string) Scalar     { return Scalar{kind: StringLiteral, text: value} }
func BooleanValue(value bool) Scalar    { return Scalar{kind: BooleanLiteral, flag: value} }
func IntegerValue(value int32) Scalar   { return Scalar{kind: IntegerLiteral, integer: value} }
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
	default:
		return nil
	}
}
