package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const customRecordSource = "source_record"

type customSortTerm struct {
	column, cast string
	desc         bool
}

type customOrder struct {
	key   string
	terms []customSortTerm
}

func authorizeCustomOrder(p security.Principal, entitySet, primary string, columns []customColumn, order []records.RecordOrder) (customOrder, error) {
	key := pgx.Identifier{customRecordSource, primary}.Sanitize()
	out := customOrder{key: key}
	if len(order) > records.MaxCustomOrderTerms {
		return customOrder{}, records.ErrInvalidOrder
	}
	seen := map[string]bool{}
	for _, requested := range order {
		if seen[requested.Field] {
			return customOrder{}, records.ErrInvalidOrder
		}
		seen[requested.Field] = true
		found := false
		for _, c := range columns {
			if c.name != requested.Field || c.kind == "LookupValue" || c.isOwnershipProperty() || !supportedCustomColumn(c) {
				continue
			}
			// Ordering can disclose an unprojected field. Check every term,
			// including terms after a unique column.
			if !security.CanField(p, entitySet, c.name, "read", c.secured) {
				return customOrder{}, records.ErrForbidden
			}
			if c.kind == "MultiSelect" {
				return customOrder{}, records.ErrInvalidOrder
			}
			cast := "::text"
			if c.kind == "Uniqueidentifier" {
				cast = "::uuid"
			} else if c.kind == "Boolean" {
				// Cursor anchors are read as text; explicitly bind text before converting.
				cast = "::text::boolean"
			} else if c.kind == "DateOnly" {
				cast = "::text::date"
			} else if c.kind == "UserLocal" {
				cast = "::text::timestamptz"
			} else if c.kind == "TimeZoneIndependent" {
				cast = "::text::timestamp"
			} else if c.kind == "Double" {
				cast = "::double precision"
			} else if c.kind == "Decimal" {
				cast = "::text::numeric"
			} else if c.kind == "BigInt" {
				cast = "::text::bigint"
			} else if c.kind == "Integer" || c.kind == "Picklist" {
				cast = "::text::integer"
			}
			out.terms = append(out.terms, customSortTerm{column: pgx.Identifier{customRecordSource, c.name}.Sanitize(), cast: cast, desc: requested.Desc})
			found = true
			break
		}
		if !found {
			return customOrder{}, records.ErrInvalidOrder
		}
	}
	if !seen[primary] {
		out.terms = append(out.terms, customSortTerm{column: key, cast: "::uuid"})
	}
	return out, nil
}

func (o customOrder) sql() string {
	clauses := make([]string, 0, len(o.terms))
	for _, term := range o.terms {
		direction := " ASC NULLS FIRST"
		if term.desc {
			direction = " DESC NULLS LAST"
		}
		clauses = append(clauses, term.column+direction)
	}
	return strings.Join(clauses, ", ")
}

// Continuations carry the GUID, not a copy of the sort fields. Re-read the
// anchor from the authorized filtered set in the same snapshot as the page.
func (o customOrder) after(ctx context.Context, tx pgx.Tx, from, where string, args []any, afterID string) (string, []any, error) {
	separator := " AND "
	if where == "" {
		separator = " WHERE "
	}
	args = append(args, afterID)
	idParam := fmt.Sprintf("$%d::uuid", len(args))
	if o.terms[0].column == o.key {
		return where + separator + o.key + o.terms[0].comparison() + idParam, args, nil
	}

	terms := o.terms
	for i, term := range terms {
		if term.column == o.key {
			terms = terms[:i+1]
			break
		}
	}
	projections := make([]string, 0, len(terms)-1)
	values := make([]*string, len(terms))
	doubleValues := make([]*float64, len(terms))
	dest := make([]any, 0, len(terms)-1)
	for i, term := range terms {
		if term.column == o.key {
			continue
		}
		// Read binary64 anchors natively, independent of the database
		// session's text float formatting (extra_float_digits).
		if term.cast == "::double precision" {
			projections = append(projections, term.column)
			dest = append(dest, &doubleValues[i])
		} else {
			projections = append(projections, term.column+"::text")
			dest = append(dest, &values[i])
		}
	}
	err := tx.QueryRow(ctx, "SELECT "+strings.Join(projections, ", ")+from+where+separator+o.key+"="+idParam, args...).Scan(dest...)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, records.ErrInvalidContinuation
	}
	if err != nil {
		return "", nil, err
	}

	// Build after-or-equal-and-tail from the unique key back to the
	// leading field. SQL NULL comparisons must mirror the sort placement.
	predicate := ""
	for i := len(terms) - 1; i >= 0; i-- {
		term := terms[i]
		if term.column == o.key {
			predicate = term.column + term.comparison() + idParam
			continue
		}
		if values[i] == nil && doubleValues[i] == nil {
			tied := term.column + " IS NULL AND (" + predicate + ")"
			if term.desc {
				predicate = tied
			} else {
				predicate = term.column + " IS NOT NULL OR (" + tied + ")"
			}
			continue
		}
		if doubleValues[i] != nil {
			args = append(args, *doubleValues[i])
		} else {
			args = append(args, *values[i])
		}
		param := fmt.Sprintf("$%d", len(args)) + term.cast
		after := term.column + term.comparison() + param
		if term.desc {
			after += " OR " + term.column + " IS NULL"
		}
		predicate = after + " OR (" + term.column + "=" + param + " AND (" + predicate + "))"
	}
	return where + separator + "(" + predicate + ")", args, nil
}

func (t customSortTerm) comparison() string {
	if t.desc {
		return "<"
	}
	return ">"
}
