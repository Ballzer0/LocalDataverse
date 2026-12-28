package store

import (
	"context"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5"
)

// The referenced catalog attribute alias a is fixed by the caller. Existing
// catalog foreign keys make global and local definitions mutually exclusive.
const choiceDefinitionSQL = `COALESCE(a.global_choice_id,
    (SELECT c.id FROM catalog_choices c WHERE c.attribute_id=a.id AND NOT c.is_global))`

// Only a supplied non-null option needs membership validation. Values already
// stored by an operator may be historical; projection and filtering do not
// rewrite them. Lock the exact option while the authorized mutation commits.
func requireChoiceOption(ctx context.Context, tx pgx.Tx, choiceID string, option int32) error {
	return requireChoiceOptions(ctx, tx, choiceID, []int32{option})
}

// Lock exactly the selected live options in deterministic numeric order.
// No binding is emitted until every member belongs to the same definition.
func requireChoiceOptions(ctx context.Context, tx pgx.Tx, choiceID string, values []int32) error {
	if len(values) == 0 || len(values) > records.MaxMultiSelectValues {
		return records.ErrInvalidUpdate
	}
	rows, err := tx.Query(ctx, `SELECT value FROM ldv_internal.lock_choice_options($1::uuid,$2::integer[]) AS locked(value)`, choiceID, values)
	if err != nil {
		return err
	}
	matched, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return err
	}
	if len(matched) != len(values) {
		return records.ErrInvalidUpdate
	}
	return nil
}
