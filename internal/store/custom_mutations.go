package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomMutationChangesetWriter = (*Store)(nil)

func validCustomMutation(m records.CustomMutation) bool {
	switch {
	case m.Collection != nil && m.Patch == nil && m.Delete == nil && m.Create == nil:
		c := m.Collection
		return c.Source.EntitySet != "" && validReferenceIdentity(c.Source) && validReferenceIdentity(c.Target) && (c.Remove || c.Target.EntitySet != "")
	case m.Patch != nil && m.Collection == nil && m.Delete == nil && m.Create == nil:
		return m.Patch.Source.EntitySet != "" && validReferenceIdentity(m.Patch.Source)
	case m.Delete != nil && m.Collection == nil && m.Patch == nil && m.Create == nil:
		return m.Delete.Source.EntitySet != "" && validReferenceIdentity(m.Delete.Source)
	case m.Create != nil && m.Collection == nil && m.Patch == nil && m.Delete == nil:
		source := m.Create.Source
		return source.EntitySet != "" && ((source.ID == "" && source.Alternate == nil) || validReferenceIdentity(source))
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
		// The same overlapping-unique-constraint retry used by
		// standalone alternate-key insertion must repeat the whole group.
		overlapping := index >= 0 && index < len(changes) && changes[index].Create != nil &&
			changes[index].Create.Source.Alternate != nil && errors.Is(err, records.ErrCreateConflict)
		if attempt == 2 || ctx.Err() != nil || (!customSerializationFailure(err) && !overlapping) {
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
	hasCreate := false
	for i, m := range changes {
		var err error
		switch {
		case m.Collection != nil:
			c := m.Collection
			err = changeCustomCollectionReference(ctx, tx, p, c.Source, c.Navigation, c.Target, c.Remove)
		case m.Patch != nil:
			c := m.Patch
			results[i].RecordID, err = updateCustomRecordInTx(ctx, tx, p, c.Source.EntitySet, c.Source.ID, c.Source.Alternate, c.Changes, c.Version)
		case m.Create != nil:
			c := m.Create
			hasCreate = true
			results[i].RecordID, err = insertCustomRecordInTx(ctx, tx, p, c.Source.EntitySet, c.Source.ID, c.Source.Alternate, c.Changes)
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
		if hasCreate {
			err = customCreateError(err)
		}
		return nil, -1, err
	}
	return results, -1, nil
}
