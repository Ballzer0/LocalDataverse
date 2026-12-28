package records

const MaxCustomFilterTerms = 16
const MaxCustomFilterNegations = 16

type FilterOperator uint8

const (
	FilterEqual FilterOperator = iota + 1
	FilterNotEqual
	FilterContains
	FilterStartsWith
	FilterEndsWith
	FilterAnd
	FilterOr
	FilterNot
	FilterGreaterThan
	FilterGreaterOrEqual
	FilterLessThan
	FilterLessOrEqual
	FilterContainValues
	FilterDoesNotContainValues
)

// FilterExpression has a predicate operand, one child (Not), or two children.
type FilterExpression struct {
	Op          FilterOperator
	Comparison  ComparisonFilter
	Left, Right *FilterExpression
}
