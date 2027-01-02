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

// One existing strict tracked source and an exact GUID target. The separate
// replacement opt-in permits a clear or reparent only after independently
// authorizing the current target. No create, upsert, alternate, scalar
// combination. Reverse collection removal supplies an exact expected parent.
func changeOwnedLookup(ctx context.Context, tx pgx.Tx, p security.Principal, source customRoute, set, id string, alternate records.AlternateKey, changes records.RecordUpdate, lookup lookupRoute, reference *records.RecordReference, version, expectedOld *string) (string, error) {
	if !source.ownedRead || !source.ownedLifecycle || !source.registeredTeams ||
		!lookup.ownedNavigation || !lookup.ownedWritable || !lookup.writable || lookup.many || lookup.reverse ||
		alternate != nil || !validCustomGUID(id) || changes.StructuralOnly || len(changes.Fields) != 0 || len(changes.References) != 1 {
		return "", records.ErrInvalidUpdate
	}
	// A targeted reverse removal cannot become a generic clear. Only
	// its explicit parent GUID can be the prior binding.
	if expectedOld != nil && (reference != nil || !lookup.ownedReplace || !validCustomGUID(*expectedOld)) {
		return "", records.ErrInvalidUpdate
	}
	var newID *string
	if reference == nil {
		if !lookup.ownedReplace {
			return "", records.ErrInvalidUpdate
		}
	} else {
		if reference.Alternate != nil || reference.PriorCreate != 0 || !validCustomGUID(reference.ID) || reference.EntitySet != lookup.targetSet {
			return "", records.ErrInvalidUpdate
		}
		newID = &reference.ID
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
	child := relationshipEndpoint{route: source, address: records.RecordReference{EntitySet: set, ID: id}, needsAppend: true, exclusive: true}
	parent := relationshipEndpoint{route: target, address: records.RecordReference{EntitySet: lookup.targetSet}, needsAppendTo: true}
	// Both endpoint table/field/primary gates precede any row probe,
	// including a clear when the current FK happens to be null.
	for _, e := range []relationshipEndpoint{child, parent} {
		if err := authorizeRelationshipEndpoint(ctx, tx, p, e); err != nil {
			return "", err
		}
	}
	if err := validateOwnedLookupWrite(ctx, tx, source, lookup, target); err != nil {
		return "", err
	}
	if reference == nil {
		var nullable bool
		err := tx.QueryRow(ctx, `SELECT NOT a.attnotnull FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid=a.attrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='record_data' AND c.relname=$1 AND a.attname=$2 AND NOT a.attisdropped`, source.relation, lookup.column).Scan(&nullable)
		if err != nil {
			return "", err
		}
		if !nullable {
			return "", records.ErrInvalidUpdate
		}
	}
	endpoints := []relationshipEndpoint{child}
	if reference != nil {
		next := parent
		next.address.ID = reference.ID
		endpoints = append(endpoints, next)
	}
	var oldID *string
	if lookup.ownedReplace {
		// Read only the already-scoped source FK in the mutation
		// snapshot. Do not lock yet: every physical endpoint must lock
		// in canonical order, including an old parent on another row.
		oldID, err = currentOwnedLookup(ctx, tx, p, source, set, id, lookup.column)
		if err != nil {
			return "", err
		}
		if expectedOld != nil && (oldID == nil || !strings.EqualFold(*oldID, *expectedOld)) {
			return "", records.ErrNotFound
		}
		if oldID != nil && (newID == nil || !strings.EqualFold(*oldID, *newID)) {
			old := parent
			old.address.ID = *oldID
			endpoints = append(endpoints, old)
		}
	}
	if err := lockRelationshipEndpoints(ctx, tx, p, endpoints); err != nil {
		return "", err
	}
	// Reapply the ordinary source scope and the exact prior binding.
	// The original opt-in retains its null-or-identical-only contract.
	key := pgx.Identifier{customRecordSource, source.primary}.Sanitize()
	field := pgx.Identifier{customRecordSource, lookup.column}.Sanitize()
	args := []any{id}
	var condition string
	if lookup.ownedReplace {
		args = append(args, oldID)
		condition = field + " IS NOT DISTINCT FROM $2::uuid"
	} else {
		args = append(args, newID)
		condition = "(" + field + " IS NULL OR " + field + "=$2::uuid)"
	}
	where := ownedLookupSourceScope(p, source, set, &args) + " AND " + condition
	if err := requireOwnedVersion(ctx, tx, source, where, args, version); err != nil {
		return "", err
	}
	relation := pgx.Identifier{"record_data", source.relation}.Sanitize()
	args = append(args, newID)
	assignment := fmt.Sprintf("=$%d::uuid", len(args))
	var actual string
	var bound *string
	err = tx.QueryRow(ctx, "UPDATE ONLY "+relation+" AS "+customRecordSource+" SET "+pgx.Identifier{lookup.column}.Sanitize()+assignment+" WHERE "+where+" RETURNING "+key+"::text,"+field+"::text", args...).Scan(&actual, &bound)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	if err != nil {
		return "", customCreateError(err)
	}
	if !strings.EqualFold(actual, id) || (newID == nil && bound != nil) || (newID != nil && (bound == nil || !strings.EqualFold(*bound, *newID))) {
		return "", fmt.Errorf("owned lookup did not persist exact source and target")
	}
	return actual, nil
}

// The args always start with the exact requested source GUID. Include the
// source's tracked native identity in addition to ordinary mutation scopes.
func ownedLookupSourceScope(p security.Principal, source customRoute, set string, args *[]any) string {
	key := pgx.Identifier{customRecordSource, source.primary}.Sanitize()
	n := len(*args)
	*args = append(*args, source.tableID, source.relation, source.primary)
	where := key + "=$1::uuid AND EXISTS(SELECT 1 FROM ldv_internal.custom_record_identities ri WHERE ri.record_id=" + key + fmt.Sprintf(" AND ri.table_id=$%d::uuid AND ri.relation_name=$%d AND ri.primary_id=$%d)", n+1, n+2, n+3)
	where += " AND " + ownedReadPredicate(p, set, source, args)
	where += " AND " + ownedWritePredicate(p, set, source, args)
	where += " AND " + ownedRowPredicate(p, source, security.ScopeForAppend(p, set), args)
	return where
}

func currentOwnedLookup(ctx context.Context, tx pgx.Tx, p security.Principal, source customRoute, set, id, column string) (*string, error) {
	args := []any{id}
	where := ownedLookupSourceScope(p, source, set, &args)
	relation := pgx.Identifier{"record_data", source.relation}.Sanitize()
	field := pgx.Identifier{customRecordSource, column}.Sanitize()
	var old *string
	err := tx.QueryRow(ctx, "SELECT "+field+"::text FROM ONLY "+relation+" AS "+customRecordSource+" WHERE "+where, args...).Scan(&old)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, records.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if old != nil && !validCustomGUID(*old) {
		return nil, fmt.Errorf("invalid current owned lookup identity")
	}
	return old, nil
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
