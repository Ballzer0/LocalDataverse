package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomCollectionReferenceWriter = (*Store)(nil)

func (s *Store) ChangeCustomCollectionReference(ctx context.Context, p security.Principal, source records.RecordReference, navigation string, target records.RecordReference, remove bool) error {
	_, _, err := s.ApplyCustomMutations(ctx, p, []records.CustomMutation{{Collection: &records.CollectionReferenceChange{Source: source, Navigation: navigation, Target: target, Remove: remove}}})
	return err
}

func changeCustomCollectionReference(ctx context.Context, tx pgx.Tx, p security.Principal, source records.RecordReference, navigation string, target records.RecordReference, remove bool) error {
	parent, err := loadCustomRouteMode(ctx, tx, p, source.EntitySet, "read", true)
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
		if lookup.ownedWritable {
			return changeOwnedManyToManyReference(ctx, tx, p, source, parent, lookup, target, remove)
		}
		if parent.ownedRead {
			return records.ErrNotFound
		}
		if err := changeManyToManyReference(ctx, tx, p, source, parent, lookup, target, remove); err != nil {
			return err
		}
		return nil
	}
	if parent.ownedRead && !lookup.ownedWritable {
		return records.ErrNotFound
	}
	child, err := loadCustomRouteMode(ctx, tx, p, lookup.targetSet, "write", lookup.ownedWritable)
	if err != nil {
		return err
	}
	if child.ownedRead && lookup.ownedWritable {
		return changeOwnedReverseReference(ctx, tx, p, source, parent, lookup, target, child, remove)
	}
	// Organization-owned child to owned parent remains unsupported; the
	// legacy path is exclusively organization-owned on both ends.
	if parent.ownedRead || child.ownedRead {
		return records.ErrNotFound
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
		// A reverse association is a real child FK assignment; it cannot
		// change (or even repeat) a member of the child's addressing key.
		if slices.Contains(resolved.columns, ref.field.column) {
			return records.ErrInvalidUpdate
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
	// In self-relationships the parent address can identify the very
	// child being changed, even when the child uses a primary GUID.
	// Protect that addressing key just as we protect the child's key.
	sameRow := parent.tableID == child.tableID && id == targetID
	if sameRow && ref.alternate != nil && slices.Contains(ref.alternate.columns, field.column) {
		return records.ErrInvalidUpdate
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
	if alternate != nil {
		if err := requireAlternateIdentity(ctx, tx, child, *alternate, targetID); err != nil {
			return err
		}
	}
	if sameRow && ref.alternate != nil {
		if err := requireAlternateIdentity(ctx, tx, parent, *ref.alternate, id); err != nil {
			return err
		}
	}
	return nil
}
