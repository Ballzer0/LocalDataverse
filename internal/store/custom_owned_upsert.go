package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// Both route opt-ins and operation privileges have already been checked.
// Neither an existing row nor a new row may bypass either branch's
// input authorization. Only native GUID or exact scalar alternate
// addresses are supported; relationship writes remain disabled.
func upsertOwnedScalarRecord(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate) (string, error) {
	if !route.ownedRead || !route.ownedLifecycle || (alternate == nil && !validCustomGUID(id)) || (alternate != nil && id != "") ||
		changes.StructuralOnly || len(changes.Fields) == 0 || len(changes.References) != 0 {
		return "", records.ErrInvalidUpdate
	}
	if !security.HasPrivilege(p, entitySet, "read") {
		return "", records.ErrForbidden
	}
	// A scalar alternate address is an independent Read operation.
	// Validate only catalog identity and key fields here, not row state.
	createValues, updateValues := changes.Fields, changes.Fields
	var resolved resolvedAlternateKey
	var err error
	if alternate != nil {
		resolved, err = resolveOwnedScalarMutationKey(ctx, tx, p, route, entitySet, alternate)
		if err != nil {
			return "", err
		}
		createValues, err = alternateCreateValues(changes.Fields, resolved)
		if err != nil {
			return "", err
		}
		updateValues = maps.Clone(changes.Fields)
		for name := range resolved.values {
			delete(updateValues, name)
		}
		if len(updateValues) == 0 {
			return "", records.ErrInvalidUpdate
		}
	}
	createFields, err := customWriteFields(ctx, tx, p, route, entitySet, "create", createValues)
	if err != nil {
		return "", err
	}
	updateFields, err := customWriteFields(ctx, tx, p, route, entitySet, "write", updateValues)
	if err != nil {
		return "", err
	}
	for _, field := range updateFields {
		if slices.Contains(resolved.columns, field.column) {
			return "", records.ErrInvalidUpdate
		}
	}
	createFields, facts, err := prepareOwnedCreateOwnership(ctx, tx, p, entitySet, createFields)
	if err != nil {
		return "", err
	}
	// Never probe an unscoped existing row. Try only an authorized
	// update, without touching its ownership or incarnation. Unlike a
	// caller-supplied GUID, a resolved alternate address needs row Read.
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	where, args := key+"=$1::uuid", []any{id}
	suppliedID := &id
	conflictColumns := []string{pgx.Identifier{route.primary}.Sanitize()}
	if alternate != nil {
		args = append([]any(nil), resolved.args...)
		where = "(" + resolved.predicate + ") AND " + ownedReadPredicate(p, entitySet, route, &args)
		suppliedID = nil
		conflictColumns = resolved.columns
	}
	actual, err := updateOwnedFields(ctx, tx, p, route, entitySet, where, args, updateFields, nil)
	if errors.Is(err, records.ErrNotFound) {
		// A zero-row update must not lead to an unscoped lookup or
		// overwrite. Only the exact native uniqueness arbiter can insert.
		actual, err = insertOwnedFields(ctx, tx, route, suppliedID, conflictColumns, createFields, facts)
		if errors.Is(err, records.ErrRecordExists) {
			return "", records.ErrNotFound
		}
	}
	if err != nil {
		return "", err
	}
	if alternate != nil {
		// Verify the already-authorized row's canonical identity in
		// the same transaction, not as an authorization oracle.
		if err := requireAlternateIdentity(ctx, tx, route, resolved, actual); err != nil {
			return "", err
		}
	} else if !strings.EqualFold(actual, id) {
		return "", fmt.Errorf("owned upsert changed requested identity")
	}
	return actual, nil
}
