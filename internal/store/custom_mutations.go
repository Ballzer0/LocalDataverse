package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomMutationChangesetWriter = (*Store)(nil)

func validCustomMutation(m records.CustomMutation) bool {
	sourceIdentity := func(ref records.RecordReference) bool {
		return ref.EntitySet != "" && (validReferenceIdentity(ref) || ref.PriorCreate != 0)
	}
	count := 0
	for _, present := range []bool{m.Collection != nil, m.Patch != nil, m.UpdateMultiple != nil, m.CreateMultiple != nil, m.UpsertMultiple != nil, m.Delete != nil, m.Create != nil, m.Upsert != nil, m.GrantShare != nil, m.ModifyShare != nil, m.RevokeShare != nil} {
		if present {
			count++
		}
	}
	if count != 1 {
		return false
	}
	switch {
	case m.Collection != nil:
		c := m.Collection
		return sourceIdentity(c.Source) && (validReferenceIdentity(c.Target) || (!c.Remove && c.Target.PriorCreate != 0)) && (c.Remove || c.Target.EntitySet != "")
	case m.Patch != nil:
		return sourceIdentity(m.Patch.Source)
	case m.UpsertMultiple != nil:
		return recordIdentifier.MatchString(m.UpsertMultiple.EntitySet) && len(m.UpsertMultiple.Targets) > 0 && len(m.UpsertMultiple.Targets) <= records.MaxMutationUnits
	case m.CreateMultiple != nil:
		return recordIdentifier.MatchString(m.CreateMultiple.EntitySet) && len(m.CreateMultiple.Targets) > 0 && len(m.CreateMultiple.Targets) <= records.MaxMutationUnits
	case m.UpdateMultiple != nil:
		return recordIdentifier.MatchString(m.UpdateMultiple.EntitySet) && len(m.UpdateMultiple.Targets) > 0 && len(m.UpdateMultiple.Targets) <= records.MaxMutationUnits
	case m.Delete != nil:
		return sourceIdentity(m.Delete.Source)
	case m.Create != nil:
		source := m.Create.Source
		return source.EntitySet != "" && ((source.ID == "" && source.Alternate == nil && source.PriorCreate == 0) || validReferenceIdentity(source))
	case m.Upsert != nil:
		return sourceIdentity(m.Upsert.Source)
	case m.GrantShare != nil:
		return m.GrantShare.Rights.Grantable() && validShareTarget(m.GrantShare.ShareTarget)
	case m.ModifyShare != nil:
		return m.ModifyShare.Rights.Grantable() && validShareTarget(m.ModifyShare.ShareTarget)
	case m.RevokeShare != nil:
		return validShareTarget(*m.RevokeShare)
	default:
		return false
	}
}

func (s *Store) ApplyCustomMutations(ctx context.Context, p security.Principal, changes []records.CustomMutation) ([]records.MutationResult, int, error) {
	if len(changes) == 0 || len(changes) > records.MaxMutationUnits {
		return nil, -1, records.ErrInvalidUpdate
	}
	units := 0
	for i, change := range changes {
		if !validCustomMutation(change) || !validPriorCreateReferences(changes, i) {
			return nil, i, records.ErrInvalidUpdate
		}
		units += change.WorkUnits()
		if units > records.MaxMutationUnits {
			return nil, i, records.ErrInvalidUpdate
		}
	}
	for attempt := 0; ; attempt++ {
		results, index, err := s.applyCustomMutations(ctx, p, changes)
		// Retry the entire group, never a successful prefix. Create-only
		// duplicate keys still fail; an unconditional upsert may retry its
		// competing insert and update the now-existing authorized row.
		retry := customSerializationFailure(err)
		upsertContention := false
		if index >= 0 && index < len(changes) {
			change := changes[index]
			switch {
			case change.Upsert != nil || change.UpsertMultiple != nil:
				var overlapping bool
				retry, overlapping = customUpsertRetry(err)
				upsertContention = retry && !overlapping
			case change.Create != nil && (change.Create.Source.ID != "" || change.Create.Source.Alternate != nil):
				retry = retry || errors.Is(err, records.ErrCreateConflict)
			}
		}
		if !retry || attempt == 2 || ctx.Err() != nil {
			if upsertContention {
				return nil, index, fmt.Errorf("custom upsert contention: retry budget exhausted")
			}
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
	hasInsert := false
	for i, m := range changes {
		m, err := resolvePriorCreateReferences(m, results[:i])
		if err != nil {
			return nil, i, err
		}
		switch {
		case m.GrantShare != nil:
			err = changeOwnedShare(ctx, tx, p, m.GrantShare.ShareTarget, m.GrantShare.Rights, shareGrant)
		case m.ModifyShare != nil:
			err = changeOwnedShare(ctx, tx, p, m.ModifyShare.ShareTarget, m.ModifyShare.Rights, shareModify)
		case m.RevokeShare != nil:
			err = changeOwnedShare(ctx, tx, p, *m.RevokeShare, 0, shareRevoke)
		case m.Collection != nil:
			c := m.Collection
			err = changeCustomCollectionReference(ctx, tx, p, c.Source, c.Navigation, c.Target, c.Remove)
		case m.Patch != nil:
			c := m.Patch
			results[i].RecordID, err = updateCustomRecordInTx(ctx, tx, p, c.Source.EntitySet, c.Source.ID, c.Source.Alternate, c.Changes, c.Version)
		case m.UpsertMultiple != nil:
			hasInsert = true
			err = upsertMultipleInTx(ctx, tx, p, *m.UpsertMultiple)
		case m.CreateMultiple != nil:
			hasInsert = true
			results[i].RecordIDs, err = createMultipleInTx(ctx, tx, p, *m.CreateMultiple)
		case m.UpdateMultiple != nil:
			err = updateMultipleInTx(ctx, tx, p, *m.UpdateMultiple)
		case m.Create != nil:
			c := m.Create
			hasInsert = true
			results[i].RecordID, err = insertCustomRecordInTx(ctx, tx, p, c.Source.EntitySet, c.Source.ID, c.Source.Alternate, c.Changes)
		case m.Upsert != nil:
			c := m.Upsert
			hasInsert = true
			results[i].RecordID, err = upsertCustomRecordInTx(ctx, tx, p, c.Source.EntitySet, c.Source.ID, c.Source.Alternate, c.Changes)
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
		if hasInsert {
			err = customCreateError(err)
		}
		return nil, -1, err
	}
	return results, -1, nil
}
