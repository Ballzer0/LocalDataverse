package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomCollectionReferenceWriter = (*Store)(nil)

var _ records.CollectionReferenceChangesetWriter = (*Store)(nil)

func (s *Store) ChangeCustomCollectionReference(ctx context.Context, p security.Principal, source records.RecordReference, navigation string, target records.RecordReference, remove bool) error {
	_, err := s.ChangeCustomCollectionReferences(ctx, p, []records.CollectionReferenceChange{{Source: source, Navigation: navigation, Target: target, Remove: remove}})
	return err
}

func (s *Store) ChangeCustomCollectionReferences(ctx context.Context, p security.Principal, changes []records.CollectionReferenceChange) (int, error) {
	if len(changes) == 0 || len(changes) > 1000 {
		return -1, records.ErrInvalidUpdate
	}
	for i, c := range changes {
		if c.Source.EntitySet == "" || !validReferenceIdentity(c.Source) ||
			!validReferenceIdentity(c.Target) || (!c.Remove && c.Target.EntitySet == "") {
			return i, records.ErrInvalidUpdate
		}
	}
	for attempt := 0; ; attempt++ {
		index, err := s.changeCustomCollectionReferences(ctx, p, changes)
		if attempt == 2 || ctx.Err() != nil || !customSerializationFailure(err) {
			return index, err
		}
	}
}

func (s *Store) changeCustomCollectionReferences(ctx context.Context, p security.Principal, changes []records.CollectionReferenceChange) (int, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return -1, err
	}
	defer tx.Rollback(ctx)
	for i, c := range changes {
		if err := changeCustomCollectionReference(ctx, tx, p, c.Source, c.Navigation, c.Target, c.Remove); err != nil {
			return i, err
		}
	}
	return -1, tx.Commit(ctx)
}

func changeCustomCollectionReference(ctx context.Context, tx pgx.Tx, p security.Principal, source records.RecordReference, navigation string, target records.RecordReference, remove bool) error {
	parent, err := loadCustomRoute(ctx, tx, p, source.EntitySet, "read")
	if err != nil {
		return err
	}
	lookup, err := loadLookupRoute(ctx, tx, parent.tableID, navigation)
	if err != nil {
		return err
	}
	if !lookup.reverse || !lookup.reverseWritable {
		return records.ErrNotFound
	}
	if target.EntitySet != "" && target.EntitySet != lookup.targetSet {
		return records.ErrInvalidUpdate
	}
	if lookup.many {
		if err := changeManyToManyReference(ctx, tx, p, source, parent, lookup, target, remove); err != nil {
			return err
		}
		return nil
	}
	child, err := loadCustomRoute(ctx, tx, p, lookup.targetSet, "write")
	if err != nil {
		return err
	}
	if err := validateCustomPrimary(ctx, tx, child); err != nil {
		return err
	}
	// Reverse collection writes are ordinary child lookup updates. Resolve
	// the forward path with the same independent grants, FK checks, route
	// checks and mutation opt-in used by single-valued PATCH and $ref.
	ref, err := prepareCustomReference(ctx, tx, p, child, lookup.targetSet, lookup.forwardNavigation, "write", &source)
	if err != nil {
		return err
	}
	if ref.target != parent || ref.field.column != (pgx.Identifier{lookup.column}).Sanitize() {
		return fmt.Errorf("inconsistent reverse reference mapping")
	}
	// Validate any alternate target before inspecting either endpoint.
	var alternate *resolvedAlternateKey
	if target.Alternate != nil {
		resolved, err := resolveAlternateKey(ctx, tx, p, child, lookup.targetSet, target.Alternate)
		if err != nil {
			return err
		}
		alternate = &resolved
	}
	// A reverse write changes the child only. A share lock on the
	// parent alternate address prevents concurrent rename/deletion.
	field := ref.field
	id := source.ID
	if ref.alternate != nil {
		id, err = lockResolvedAlternateRecordShared(ctx, tx, parent, *ref.alternate)
		if err != nil {
			return err
		}
		field.value = records.TextValue(id)
	} else if err := lockCustomRecordKey(ctx, tx, parent, id); err != nil {
		return err
	}
	targetID := target.ID
	if alternate != nil {
		targetID, err = lockResolvedAlternateRecord(ctx, tx, child, *alternate)
		if err != nil {
			return err
		}
	}
	if remove {
		// Never detach a child from a different parent. Lock the matching
		// child inside this transaction before clearing the shared lookup.
		relation := pgx.Identifier{"record_data", child.relation}.Sanitize()
		key := pgx.Identifier{child.primary}.Sanitize()
		var exists int
		err := tx.QueryRow(ctx, "SELECT 1 FROM "+relation+" WHERE "+key+"=$1::uuid AND "+field.column+"=$2::uuid FOR UPDATE", targetID, id).Scan(&exists)
		if errors.Is(err, pgx.ErrNoRows) {
			return records.ErrNotFound
		}
		if err != nil {
			return err
		}
		field.value = records.Scalar{}
	}
	if err := updateCustomFields(ctx, tx, child, targetID, []customWriteField{field}); err != nil {
		return err
	}
	return nil
}
