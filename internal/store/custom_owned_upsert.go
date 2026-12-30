package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// Both route opt-ins and operation privileges have already been checked.
// Neither an existing row nor a new row may bypass either branch's
// input authorization. Alternate keys and relationship writes remain
// separate, unsupported slices.
func upsertOwnedScalarRecord(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate) (string, error) {
	if !route.ownedRead || !route.ownedLifecycle || alternate != nil || !validCustomGUID(id) ||
		changes.StructuralOnly || len(changes.Fields) == 0 || len(changes.References) != 0 {
		return "", records.ErrInvalidUpdate
	}
	if !security.HasPrivilege(p, entitySet, "read") {
		return "", records.ErrForbidden
	}
	createFields, err := customWriteFields(ctx, tx, p, route, entitySet, "create", changes.Fields)
	if err != nil {
		return "", err
	}
	updateFields, err := customWriteFields(ctx, tx, p, route, entitySet, "write", changes.Fields)
	if err != nil {
		return "", err
	}
	createFields, facts, err := prepareOwnedCreateOwnership(ctx, tx, p, entitySet, createFields)
	if err != nil {
		return "", err
	}
	// Never probe an unscoped existing row. Try only an authorized
	// update, without touching its ownership or incarnation.
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	actual, err := updateOwnedFields(ctx, tx, p, route, entitySet, key+"=$1::uuid", []any{id}, updateFields)
	if err == nil {
		if !strings.EqualFold(actual, id) {
			return "", fmt.Errorf("owned upsert changed requested identity")
		}
		return actual, nil
	}
	if !errors.Is(err, records.ErrNotFound) {
		return "", err
	}
	// A missing or inaccessible row cannot be distinguished by the
	// scoped update. The insert is conditional on the exact native GUID;
	// a conflict never returns an existing identity or overwrites it.
	actual, err = insertOwnedFields(ctx, tx, route, &id, []string{pgx.Identifier{route.primary}.Sanitize()}, createFields, facts)
	if errors.Is(err, records.ErrRecordExists) {
		return "", records.ErrNotFound
	}
	return actual, err
}
