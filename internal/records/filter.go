package records

const MaxCustomFilterTerms = 16

type FilterOperator uint8

const (
	FilterEqual FilterOperator = iota + 1
	FilterNotEqual
	FilterContains
	FilterStartsWith
	FilterEndsWith
	FilterAnd
	FilterOr
)

// FilterExpression has either one comparison operand or two logical children.
type FilterExpression struct {
	Op          FilterOperator
	Comparison  ComparisonFilter
	Left, Right *FilterExpression
}
