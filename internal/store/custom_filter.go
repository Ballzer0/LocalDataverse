package store

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

func compileCustomFilter(p security.Principal, entitySet string, columns []customColumn, root *records.FilterExpression) (string, []any, error) {
	var args []any
	remaining := 2*records.MaxCustomFilterTerms - 1
	var compile func(*records.FilterExpression) (string, error)
	compile = func(node *records.FilterExpression) (string, error) {
		if node == nil || remaining == 0 {
			return "", records.ErrInvalidFilter
		}
		remaining--
		switch node.Op {
		case records.FilterEqual, records.FilterNotEqual, records.FilterContains, records.FilterStartsWith, records.FilterEndsWith:
			if node.Left != nil || node.Right != nil {
				return "", records.ErrInvalidFilter
			}
			return customComparisonSQL(p, entitySet, columns, node.Comparison, node.Op, &args)
		case records.FilterAnd, records.FilterOr:
			// Check both operands before executing any SQL. A caller must
			// not learn about a secured field through membership or counts.
			left, err := compile(node.Left)
			if err != nil {
				return "", err
			}
			right, err := compile(node.Right)
			if err != nil {
				return "", err
			}
			op := " AND "
			if node.Op == records.FilterOr {
				op = " OR "
			}
			return "(" + left + op + right + ")", nil
		default:
			return "", records.ErrInvalidFilter
		}
	}
	sql, err := compile(root)
	return sql, args, err
}

func customComparisonSQL(p security.Principal, entitySet string, columns []customColumn, match records.ComparisonFilter, kind records.FilterOperator, args *[]any) (string, error) {
	for _, c := range columns {
		if c.name != match.Field || !supportedCustomColumn(c) {
			continue
		}
		if !security.CanField(p, entitySet, c.name, "read", c.secured) {
			return "", records.ErrForbidden
		}
		column := pgx.Identifier{c.name}.Sanitize()
		placeholder := fmt.Sprintf("$%d", len(*args)+1)
		if kind == records.FilterContains || kind == records.FilterStartsWith || kind == records.FilterEndsWith {
			if match.Kind != records.StringLiteral || c.kind != "String" {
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
		case match.Kind == records.StringLiteral && c.kind == "String":
			*args = append(*args, match.Value)
			return "lower(" + column + ")" + op + "lower(" + placeholder + "::text)", nil
		case match.Kind == records.GUIDLiteral && c.kind == "Uniqueidentifier":
			*args = append(*args, match.Value)
			return column + op + placeholder + "::uuid", nil
		}
		break
	}
	return "", records.ErrInvalidFilter
}
