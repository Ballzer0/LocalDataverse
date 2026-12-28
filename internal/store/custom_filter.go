package store

import (
	"fmt"
	"math"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/Ballzer0/LocalDataverse/internal/temporal"
)

func compileCustomFilter(p security.Principal, entitySet string, columns []customColumn, root *records.FilterExpression) (string, []any, error) {
	var args []any
	remaining := 2*records.MaxCustomFilterTerms - 1 + records.MaxCustomFilterNegations
	var compile func(*records.FilterExpression, bool) (string, error)
	compile = func(node *records.FilterExpression, negate bool) (string, error) {
		if node == nil || remaining == 0 {
			return "", records.ErrInvalidFilter
		}
		remaining--
		switch node.Op {
		case records.FilterEqual, records.FilterNotEqual,
			records.FilterGreaterThan, records.FilterGreaterOrEqual, records.FilterLessThan, records.FilterLessOrEqual,
			records.FilterContains, records.FilterStartsWith, records.FilterEndsWith,
			records.FilterContainValues, records.FilterDoesNotContainValues:
			if node.Left != nil || node.Right != nil {
				return "", records.ErrInvalidFilter
			}
			op := node.Op
			// OData eq/ne are complements even when the property is null.
			// Bare SQL NOT(column=value) would instead drop that row.
			if negate {
				switch op {
				case records.FilterEqual:
					op, negate = records.FilterNotEqual, false
				case records.FilterNotEqual:
					op, negate = records.FilterEqual, false
				}
			}
			sql, err := customComparisonSQL(p, entitySet, columns, node.Comparison, op, &args)
			if err == nil && negate {
				sql = "NOT (" + sql + ")" // String and membership functions retain unknown; range predicates are two-valued.
			}
			return sql, err
		case records.FilterNot:
			if node.Right != nil {
				return "", records.ErrInvalidFilter
			}
			return compile(node.Left, !negate)
		case records.FilterAnd, records.FilterOr:
			// Check both operands before executing any SQL. A caller must
			// not learn about a secured field through membership or counts.
			left, err := compile(node.Left, negate)
			if err != nil {
				return "", err
			}
			right, err := compile(node.Right, negate)
			if err != nil {
				return "", err
			}
			op := " AND "
			if (node.Op == records.FilterOr) != negate {
				op = " OR "
			}
			return "(" + left + op + right + ")", nil
		default:
			return "", records.ErrInvalidFilter
		}
	}
	sql, err := compile(root, false)
	return sql, args, err
}

func customComparisonSQL(p security.Principal, entitySet string, columns []customColumn, match records.ComparisonFilter, kind records.FilterOperator, args *[]any) (string, error) {
	for _, c := range columns {
		if c.wireName() != match.Field || !supportedCustomColumn(c) {
			continue
		}
		if !security.CanField(p, entitySet, c.name, "read", c.secured) {
			return "", records.ErrForbidden
		}
		column := pgx.Identifier{c.name}.Sanitize()
		placeholder := fmt.Sprintf("$%d", len(*args)+1)
		if kind == records.FilterContainValues || kind == records.FilterDoesNotContainValues {
			return multiSelectMembershipSQL(c, match, kind, placeholder, args)
		}
		if kind == records.FilterContains || kind == records.FilterStartsWith || kind == records.FilterEndsWith {
			if match.Kind != records.StringLiteral || !isTextColumn(c) {
				return "", records.ErrInvalidFilter
			}
			*args = append(*args, match.Value)
			text, needle := "lower("+column+")", "lower("+placeholder+"::text)"
			// These are literal substring operations, not SQL LIKE patterns.
			switch kind {
			case records.FilterContains:
				return "strpos(" + text + "," + needle + ")>0", nil
			case records.FilterStartsWith:
				return "starts_with(" + text + "," + needle + ")", nil
			case records.FilterEndsWith:
				return "right(" + text + ",char_length(" + needle + "))=" + needle, nil
			}
		}
		switch kind {
		case records.FilterGreaterThan, records.FilterGreaterOrEqual, records.FilterLessThan, records.FilterLessOrEqual:
			return comparableRangeSQL(c, match, kind, column, placeholder, args)
		case records.FilterEqual, records.FilterNotEqual:
		default:
			return "", records.ErrInvalidFilter
		}
		neq := kind == records.FilterNotEqual
		op := "="
		if neq {
			// OData considers null unequal to a non-null operand, unlike SQL <>.
			op = " IS DISTINCT FROM "
		}
		switch {
		case match.Kind == records.NullLiteral:
			if neq {
				return column + " IS NOT NULL", nil
			}
			return column + " IS NULL", nil
		case match.Kind == records.StringLiteral && isTextColumn(c):
			*args = append(*args, match.Value)
			return "lower(" + column + ")" + op + "lower(" + placeholder + "::text)", nil
		case isTemporalColumn(c):
			value, cast, ok := temporalOperand(c, match)
			if !ok {
				return "", records.ErrInvalidFilter
			}
			*args = append(*args, value)
			return column + op + placeholder + cast, nil
		case match.Kind == records.BooleanLiteral && c.kind == "Boolean":
			if match.Value != "true" && match.Value != "false" {
				return "", records.ErrInvalidFilter
			}
			*args = append(*args, match.Value == "true")
			return column + op + placeholder + "::boolean", nil
		case c.kind == "Double":
			n, ok := doubleOperand(match)
			if !ok {
				return "", records.ErrInvalidFilter
			}
			*args = append(*args, n)
			return column + op + placeholder + "::double precision", nil
		case (match.Kind == records.IntegerLiteral || match.Kind == records.DecimalLiteral) && c.kind == "Decimal":
			d, ok := decimal.Parse(match.Value)
			if !ok {
				return "", records.ErrInvalidFilter
			}
			*args = append(*args, d.String())
			return column + op + placeholder + "::text::numeric", nil
		case match.Kind == records.IntegerLiteral && c.kind == "BigInt":
			parsed, err := strconv.ParseInt(match.Value, 10, 64)
			if err != nil {
				return "", records.ErrInvalidFilter
			}
			*args = append(*args, parsed)
			return column + op + placeholder + "::bigint", nil
		case match.Kind == records.IntegerLiteral && (c.kind == "Integer" || c.kind == "Picklist"):
			parsed, err := strconv.ParseInt(match.Value, 10, 32)
			if err != nil {
				return "", records.ErrInvalidFilter
			}
			*args = append(*args, int32(parsed))
			return column + op + placeholder + "::integer", nil
		case match.Kind == records.GUIDLiteral && (c.kind == "Uniqueidentifier" || c.kind == "LookupValue"):
			*args = append(*args, match.Value)
			return column + op + placeholder + "::uuid", nil
		}
		break
	}
	return "", records.ErrInvalidFilter
}

// comparableRangeSQL implements the OData 4.0 relational truth table for the
// supported numeric and temporal property types. A null compared to a non-null literal is
// false, not SQL unknown; inclusive comparisons to null match only null.
// This distinction is observable under logical negation.
func comparableRangeSQL(c customColumn, match records.ComparisonFilter, kind records.FilterOperator, column, placeholder string, args *[]any) (string, error) {
	if c.kind != "Integer" && c.kind != "Picklist" && c.kind != "BigInt" && c.kind != "Decimal" && c.kind != "Double" && !isTemporalColumn(c) {
		return "", records.ErrInvalidFilter
	}
	var op string
	switch kind {
	case records.FilterGreaterThan:
		op = ">"
	case records.FilterGreaterOrEqual:
		op = ">="
	case records.FilterLessThan:
		op = "<"
	case records.FilterLessOrEqual:
		op = "<="
	default:
		return "", records.ErrInvalidFilter
	}
	if match.Kind == records.NullLiteral {
		if kind == records.FilterGreaterOrEqual || kind == records.FilterLessOrEqual {
			return column + " IS NULL", nil
		}
		return "FALSE", nil
	}
	if isTemporalColumn(c) {
		value, cast, ok := temporalOperand(c, match)
		if !ok {
			return "", records.ErrInvalidFilter
		}
		*args = append(*args, value)
		return "(" + column + " IS NOT NULL AND " + column + op + placeholder + cast + ")", nil
	}
	if c.kind == "Double" {
		n, ok := doubleOperand(match)
		if !ok {
			return "", records.ErrInvalidFilter
		}
		*args = append(*args, n)
		return "(" + column + " IS NOT NULL AND " + column + op + placeholder + "::double precision)", nil
	}
	if c.kind == "Decimal" {
		if match.Kind != records.IntegerLiteral && match.Kind != records.DecimalLiteral {
			return "", records.ErrInvalidFilter
		}
		d, ok := decimal.Parse(match.Value)
		if !ok {
			return "", records.ErrInvalidFilter
		}
		*args = append(*args, d.String())
		return "(" + column + " IS NOT NULL AND " + column + op + placeholder + "::text::numeric)", nil
	}
	if match.Kind != records.IntegerLiteral {
		return "", records.ErrInvalidFilter
	}
	if c.kind == "BigInt" {
		parsed, err := strconv.ParseInt(match.Value, 10, 64)
		if err != nil {
			return "", records.ErrInvalidFilter
		}
		*args = append(*args, parsed)
		return "(" + column + " IS NOT NULL AND " + column + op + placeholder + "::bigint)", nil
	}
	parsed, err := strconv.ParseInt(match.Value, 10, 32)
	if err != nil {
		return "", records.ErrInvalidFilter
	}
	*args = append(*args, int32(parsed))
	return "(" + column + " IS NOT NULL AND " + column + op + placeholder + "::integer)", nil
}

// Cast is chosen from validated catalog behavior, never the wire value.
func temporalOperand(c customColumn, match records.ComparisonFilter) (string, string, bool) {
	cast := ""
	switch c.kind {
	case temporal.DateOnly:
		if match.Kind != records.DateLiteral {
			return "", "", false
		}
		cast = "::text::date"
	case temporal.UserLocal:
		if match.Kind != records.DateTimeOffsetLiteral {
			return "", "", false
		}
		cast = "::text::timestamptz"
	case temporal.TimeZoneIndependent:
		if match.Kind != records.DateTimeOffsetLiteral {
			return "", "", false
		}
		cast = "::text::timestamp"
	default:
		return "", "", false
	}
	value, ok := temporal.Predicate(c.kind, match.Value)
	return value, cast, ok
}

// Resolve numeric operands only after the catalog identifies a Double. Never
// coerce quoted strings or exponent notation for exact Decimal/Integer fields.
func doubleOperand(match records.ComparisonFilter) (float64, bool) {
	if match.Kind != records.IntegerLiteral && match.Kind != records.DecimalLiteral && match.Kind != records.DoubleLiteral {
		return 0, false
	}
	if len(match.Value) > 64 {
		return 0, false
	}
	n, err := strconv.ParseFloat(match.Value, 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}
