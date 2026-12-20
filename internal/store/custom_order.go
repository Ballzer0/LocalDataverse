package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const customRecordSource = "source_record"

type customOrder struct {
	key, column, cast string
	desc              bool
}

func authorizeCustomOrder(p security.Principal, entitySet, primary string, columns []customColumn, order *records.RecordOrder) (customOrder, error) {
	key := pgx.Identifier{customRecordSource, primary}.Sanitize()
	if order == nil {
		return customOrder{key: key, column: key, cast: "::uuid"}, nil
	}
	for _, c := range columns {
		if c.name != order.Field || !supportedCustomColumn(c) {
			continue
		}
		// Sort order can disclose a field even if it is not projected.
		if !security.CanField(p, entitySet, c.name, "read", c.secured) {
			return customOrder{}, records.ErrForbidden
		}
		cast := "::text"
		if c.kind == "Uniqueidentifier" {
			cast = "::uuid"
		}
		return customOrder{key: key, column: pgx.Identifier{customRecordSource, c.name}.Sanitize(), cast: cast, desc: order.Desc}, nil
	}
	return customOrder{}, records.ErrInvalidOrder
}

func (o customOrder) sql() string {
	direction := " ASC NULLS FIRST"
	if o.desc {
		direction = " DESC NULLS LAST"
	}
	out := o.column + direction
	if o.column != o.key {
		out += ", " + o.key + " ASC"
	}
	return out
}

// Continuations carry the GUID, not a copy of the sort field. Re-read the
// anchor from the authorized filtered set in the same snapshot as the page.
func (o customOrder) after(ctx context.Context, tx pgx.Tx, from, where string, args []any, afterID string) (string, []any, error) {
	separator := " AND "
	if where == "" {
		separator = " WHERE "
	}
	args = append(args, afterID)
	idParam := fmt.Sprintf("$%d::uuid", len(args))
	operator := ">"
	if o.desc {
		operator = "<"
	}
	if o.column == o.key {
		return where + separator + o.key + operator + idParam, args, nil
	}
	var value *string
	err := tx.QueryRow(ctx, "SELECT "+o.column+"::text"+from+where+separator+o.key+"="+idParam, args...).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, records.ErrInvalidContinuation
	}
	if err != nil {
		return "", nil, err
	}

	// Each predicate mirrors the ORDER BY, including the null placement
	// and the UUID comparison for rows tied on the main sort field.
	tie := o.key + ">" + idParam
	var predicate string
	if value == nil {
		predicate = "(" + o.column + " IS NULL AND " + tie + ")"
		if !o.desc {
			predicate += " OR " + o.column + " IS NOT NULL"
		}
	} else {
		args = append(args, *value)
		param := fmt.Sprintf("$%d", len(args)) + o.cast
		predicate = o.column + operator + param + " OR (" + o.column + "=" + param + " AND " + tie + ")"
		if o.desc {
			predicate += " OR " + o.column + " IS NULL"
		}
	}
	return where + separator + "(" + predicate + ")", args, nil
}
