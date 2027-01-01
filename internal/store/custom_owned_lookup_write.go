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

// A new opt-in for a single existing owned source, an exact GUID target,
// and a null or already identical FK. Replacing a different parent or
// clearing the reference needs separately reviewed old-parent semantics.
// No create, upsert, alias, scalar combination, or reverse collection path.
func bindOwnedLookup(ctx context.Context, tx pgx.Tx, p security.Principal, source customRoute, set, id string, alternate records.AlternateKey, changes records.RecordUpdate, lookup lookupRoute, reference *records.RecordReference, version *string) (string, error) {
	if !source.ownedRead || !source.ownedLifecycle || !source.registeredTeams ||
		!lookup.ownedNavigation || !lookup.ownedWritable || !lookup.writable || lookup.many || lookup.reverse ||
		alternate != nil || !validCustomGUID(id) || changes.StructuralOnly || len(changes.Fields) != 0 || len(changes.References) != 1 ||
		reference == nil || reference.Alternate != nil || reference.PriorCreate != 0 || !validCustomGUID(reference.ID) || reference.EntitySet != lookup.targetSet {
		return "", records.ErrInvalidUpdate
	}
	if version != nil && !source.versioned {
		return "", records.ErrVersionUnsupported
	}
	if !security.HasPrivilege(p, set, "read") || !security.CanField(p, set, lookup.column, "read", lookup.secured) ||
		!security.CanField(p, set, lookup.column, "write", lookup.secured) {
		return "", records.ErrForbidden
	}
	target, err := loadCustomRouteMode(ctx, tx, p, lookup.targetSet, "read", true)
	if err != nil {
		return "", err
	}
	endpoints := []relationshipEndpoint{
		{route: source, address: records.RecordReference{EntitySet: set, ID: id}, needsAppend: true, exclusive: true},
		{route: target, address: *reference, needsAppendTo: true},
	}
	for _, e := range endpoints {
		if err := authorizeRelationshipEndpoint(ctx, tx, p, e); err != nil {
			return "", err
		}
	}
	if err := validateOwnedLookupWrite(ctx, tx, source, lookup, target); err != nil {
		return "", err
	}
	if err := lockRelationshipEndpoints(ctx, tx, p, endpoints); err != nil {
		return "", err
	}
	// Reapply the exact ordinary source scope (not scalar Write shares)
	// and permit only an empty or idempotently identical current lookup.
	// A different parent is not inspected or detached by this operation.
	key := pgx.Identifier{customRecordSource, source.primary}.Sanitize()
	field := pgx.Identifier{customRecordSource, lookup.column}.Sanitize()
	args := []any{id, reference.ID}
	where := key + "=$1::uuid AND (" + field + " IS NULL OR " + field + "=$2::uuid)"
	where += " AND " + ownedReadPredicate(p, set, source, &args)
	where += " AND " + ownedWritePredicate(p, set, source, &args)
	where += " AND " + ownedRowPredicate(p, source, security.ScopeForAppend(p, set), &args)
	if err := requireOwnedVersion(ctx, tx, source, where, args, version); err != nil {
		return "", err
	}
	relation := pgx.Identifier{"record_data", source.relation}.Sanitize()
	var actual, bound string
	err = tx.QueryRow(ctx, "UPDATE ONLY "+relation+" AS "+customRecordSource+" SET "+pgx.Identifier{lookup.column}.Sanitize()+"=$2::uuid WHERE "+where+" RETURNING "+key+"::text,"+field+"::text", args...).Scan(&actual, &bound)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	if err != nil {
		return "", customCreateError(err)
	}
	if !strings.EqualFold(actual, id) || !strings.EqualFold(bound, reference.ID) {
		return "", fmt.Errorf("owned lookup did not persist exact source and target")
	}
	return actual, nil
}

// The physical assignment must be exactly one ordinary FK, not an owner,
// version or primary column, another relationship, a unique/alternate key,
// or an expression/constraint with unrelated effects. Native update
// eligibility separately excludes generated columns and arbitrary triggers.
func validateOwnedLookupWrite(ctx context.Context, tx pgx.Tx, source customRoute, lookup lookupRoute, target customRoute) error {
	if lookup.column == source.primary || strings.HasPrefix(lookup.column, "_ldv_") {
		return records.ErrInvalidUpdate
	}
	if err := validateReferenceForeignKey(ctx, tx, source, lookup, target); err != nil {
		return err
	}
	var valid bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attname=$2
		WHERE n.nspname='record_data' AND c.relname=$1 AND NOT c.relrowsecurity
		AND (SELECT count(*) FROM pg_catalog.pg_constraint fk WHERE fk.conrelid=c.oid AND fk.contype='f' AND a.attnum=ANY(fk.conkey))=1
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint k WHERE k.conrelid=c.oid AND k.contype IN ('c','x','u','p') AND a.attnum=ANY(k.conkey))
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid=c.oid AND (i.indexprs IS NOT NULL OR i.indpred IS NOT NULL OR ((i.indisunique OR i.indisexclusion) AND a.attnum=ANY(i.indkey))))
		AND NOT EXISTS(SELECT 1 FROM catalog_entity_key_attributes m JOIN catalog_attributes ca ON ca.id=m.attribute_id WHERE m.table_id=$3::uuid AND ca.logical_name=$2)
	)`, source.relation, lookup.column, source.tableID).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("owned lookup configuration has additional native key or relationship effects")
	}
	return nil
}
