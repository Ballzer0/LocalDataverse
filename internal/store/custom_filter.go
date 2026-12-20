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
		case records.FilterEqual:
			if node.Left != nil || node.Right != nil {
				return "", records.ErrInvalidFilter
			}
			return customEqualitySQL(p, entitySet, columns, node.Equality, &args)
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

func customEqualitySQL(p security.Principal, entitySet string, columns []customColumn, match records.EqualityFilter, args *[]any) (string, error) {
	for _, c := range columns {
		if c.name != match.Field || !supportedCustomColumn(c) {
			continue
		}
		if !security.CanField(p, entitySet, c.name, "read", c.secured) {
			return "", records.ErrForbidden
		}
		column := pgx.Identifier{c.name}.Sanitize()
		placeholder := fmt.Sprintf("$%d", len(*args)+1)
		switch {
		case match.Kind == records.NullLiteral:
			return column + " IS NULL", nil
		case match.Kind == records.StringLiteral && c.kind == "String":
			*args = append(*args, match.Value)
			return "lower(" + column + ")=lower(" + placeholder + "::text)", nil
		case match.Kind == records.GUIDLiteral && c.kind == "Uniqueidentifier":
			*args = append(*args, match.Value)
			return column + "=" + placeholder + "::uuid", nil
		}
		break
	}
	return "", records.ErrInvalidFilter
}
