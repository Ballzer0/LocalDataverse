package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomMutationChangesetWriter = (*Store)(nil)

func validCustomMutation(m records.CustomMutation) bool {
	switch {
	case m.Collection != nil && m.Patch == nil && m.Delete == nil:
		c := m.Collection
		return c.Source.EntitySet != "" && validReferenceIdentity(c.Source) && validReferenceIdentity(c.Target) && (c.Remove || c.Target.EntitySet != "")
	case m.Patch != nil && m.Collection == nil && m.Delete == nil:
		return m.Patch.Source.EntitySet != "" && validReferenceIdentity(m.Patch.Source)
	case m.Delete != nil && m.Collection == nil && m.Patch == nil:
		return m.Delete.Source.EntitySet != "" && validReferenceIdentity(m.Delete.Source)
	default:
		return false
	}
}

func (s *Store) ApplyCustomMutations(ctx context.Context, p security.Principal, changes []records.CustomMutation) ([]records.MutationResult, int, error) {
	if len(changes) == 0 || len(changes) > 1000 {
		return nil, -1, records.ErrInvalidUpdate
	}
	for i, change := range changes {
		if !validCustomMutation(change) {
			return nil, i, records.ErrInvalidUpdate
		}
	}
	for attempt := 0; ; attempt++ {
		results, index, err := s.applyCustomMutations(ctx, p, changes)
		if attempt == 2 || ctx.Err() != nil || !customSerializationFailure(err) {
			return results, index, err
		}
	}
}

func (s *Store) applyCustomMutations(ctx context.Context, p security.Principal, changes []records.CustomMutation) ([]records.MutationResult, int, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, -1, err
	}
	defer tx.Rollback(ctx)
	results := make([]records.MutationResult, len(changes))
	for i, m := range changes {
		var err error
		switch {
		case m.Collection != nil:
			c := m.Collection
			err = changeCustomCollectionReference(ctx, tx, p, c.Source, c.Navigation, c.Target, c.Remove)
		case m.Patch != nil:
			c := m.Patch
			results[i].RecordID, err = updateCustomRecordInTx(ctx, tx, p, c.Source.EntitySet, c.Source.ID, c.Source.Alternate, c.Changes, c.Version)
		case m.Delete != nil:
			c := m.Delete
			err = deleteCustomRecordInTx(ctx, tx, p, c.Source.EntitySet, c.Source.ID, c.Source.Alternate, c.Version)
		default:
			err = records.ErrInvalidUpdate
		}
		if err != nil {
			return nil, i, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, -1, err
	}
	return results, -1, nil
}
