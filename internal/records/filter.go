package records

const MaxCustomFilterTerms = 16

type FilterOperator uint8

const (
	FilterEqual FilterOperator = iota + 1
	FilterAnd
	FilterOr
)

// FilterExpression has either one equality operand or two logical children.
type FilterExpression struct {
	Op          FilterOperator
	Equality    EqualityFilter
	Left, Right *FilterExpression
}
