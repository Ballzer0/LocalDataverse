package store

import (
	"context"
	"errors"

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
	var matched int
	err := tx.QueryRow(ctx, `SELECT 1 FROM catalog_choice_options WHERE choice_id=$1::uuid AND value=$2::integer FOR KEY SHARE`,
		choiceID, option).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.ErrInvalidUpdate
	}
	return err
}
