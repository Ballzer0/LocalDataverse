package records

// Scalar is a structural mutation input. Its zero value represents explicit
// null; absence is represented by omission from the containing field map.
// The private tag prevents accidental String/Boolean coercion at the store.
type Scalar struct {
	kind LiteralKind
	text string
	flag bool
}

func TextValue(value string) Scalar    { return Scalar{kind: StringLiteral, text: value} }
func BooleanValue(value bool) Scalar   { return Scalar{kind: BooleanLiteral, flag: value} }
func (v Scalar) IsNull() bool          { return v.kind == 0 }
func (v Scalar) Text() (string, bool)  { return v.text, v.kind == StringLiteral }
func (v Scalar) Boolean() (bool, bool) { return v.flag, v.kind == BooleanLiteral }

// Value returns the native value for parameter binding after catalog validation.
func (v Scalar) Value() any {
	switch v.kind {
	case StringLiteral:
		return v.text
	case BooleanLiteral:
		return v.flag
	default:
		return nil
	}
}
