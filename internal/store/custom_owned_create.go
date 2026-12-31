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

// A scalar-only insert must not implicitly bind a relationship: all
// non-ownership outgoing FK members must be nullable and lack defaults.
// The private ownership columns are populated explicitly by the server.
// Generated columns and unrelated INSERT triggers are not supported.
func ownedCreateConfigurationSQL(relation string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname='record_data' AND c.relname=` + relation + `
		AND ` + isolatedNativeTableSQL("c") + `
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute pa WHERE pa.attrelid=c.oid AND pa.attnum>0 AND NOT pa.attisdropped AND pa.attgenerated<>'')
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger tg WHERE tg.tgrelid=c.oid AND NOT tg.tgisinternal
			AND (tg.tgtype & 4)<>0 AND tg.tgname<>'ldv_owned_identity_row' AND NOT ` + allowedOwnedVersionTriggerSQL("c.relname", "tg") + `)
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint fk JOIN pg_catalog.pg_attribute pa
			ON pa.attrelid=fk.conrelid AND pa.attnum=ANY(fk.conkey)
			WHERE fk.conrelid=c.oid AND fk.contype='f'
			AND pa.attname NOT IN ('_ldv_owner_id','_ldv_owner_team','_ldv_business_unit')
			AND (pa.attnotnull OR pa.atthasdef)))`
}

// Lock the trusted active caller's business unit through the narrow
// migration-owned function; the API login needs no policy-table UPDATE.
func lockCallerOwnership(ctx context.Context, tx pgx.Tx, p security.Principal) (security.Record, error) {
	return lockActivePrincipalOwnership(ctx, tx, p.ID)
}

func lockActivePrincipalOwnership(ctx context.Context, tx pgx.Tx, id string) (security.Record, error) {
	var facts security.Record
	facts.OwnerID = id
	err := tx.QueryRow(ctx, `SELECT p.business_unit::text,ARRAY(WITH RECURSIVE parents(id) AS (
	 SELECT parent_id FROM business_units WHERE id=p.business_unit AND parent_id IS NOT NULL
	 UNION SELECT b.parent_id FROM business_units b JOIN parents t ON b.id=t.id WHERE b.parent_id IS NOT NULL
	 ) SELECT id::text FROM parents) FROM ldv_internal.lock_active_principal($1::uuid) AS p(business_unit)`, id).Scan(&facts.BusinessUnit, &facts.Ancestors)
	if errors.Is(err, pgx.ErrNoRows) {
		return security.Record{}, records.ErrForbidden
	}
	if err != nil {
		return security.Record{}, err
	}
	return facts, nil
}

// Dataverse Create+Read scope applies to the proposed caller-owned row,
// not an existing record or caller-provided owner/team/BU. Only scalar
// POST and GUID or scalar alternate-key create-only PATCH use this path.
func insertOwnedScalarRecord(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet string, suppliedID *string, urlKey string, alternate records.AlternateKey, values map[string]records.Scalar, references map[string]*records.RecordReference) (string, error) {
	if !route.ownedRead || !route.ownedLifecycle || len(references) != 0 {
		return "", records.ErrInvalidUpdate
	}
	if !security.HasPrivilege(p, entitySet, "read") {
		return "", records.ErrForbidden
	}
	var conflictColumns []string
	var resolved resolvedAlternateKey
	if alternate != nil {
		if suppliedID != nil || urlKey != "" {
			return "", records.ErrInvalidAlternateKey
		}
		var err error
		resolved, err = resolveOwnedScalarMutationKey(ctx, tx, p, route, entitySet, alternate)
		if err != nil {
			return "", err
		}
		// URL members are real scalar create inputs, requiring the same
		// migration opt-ins, field grants and typed validation as the body.
		values, err = alternateCreateValues(values, resolved)
		if err != nil {
			return "", err
		}
		conflictColumns = resolved.columns
	} else if urlKey != "" {
		if suppliedID != nil || !validCustomGUID(urlKey) {
			return "", records.ErrInvalidUpdate
		}
		suppliedID = &urlKey
		conflictColumns = []string{pgx.Identifier{route.primary}.Sanitize()}
	}
	fields, err := customWriteFields(ctx, tx, p, route, entitySet, "create", values)
	if err != nil {
		return "", err
	}
	fields, facts, err := prepareOwnedCreateOwnership(ctx, tx, p, entitySet, fields)
	if err != nil {
		return "", err
	}
	id, err := insertOwnedFields(ctx, tx, route, suppliedID, conflictColumns, fields, facts)
	if err != nil {
		return "", err
	}
	if alternate != nil {
		if err := requireAlternateIdentity(ctx, tx, route, resolved, id); err != nil {
			return "", err
		}
	}
	return id, nil
}

// Before choosing an upsert branch, validate the proposed caller-owned
// row and obtain the locked ownership facts. Keep these private columns
// separate from update assignments.
func prepareOwnedCreateOwnership(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet string, fields []customWriteField) ([]customWriteField, security.Record, error) {
	facts, err := lockCallerOwnership(ctx, tx, p)
	if err != nil {
		return nil, security.Record{}, err
	}
	if !security.Can(p, entitySet, "create", facts) || !security.Can(p, entitySet, "read", facts) {
		return nil, security.Record{}, records.ErrForbidden
	}
	fields = append(fields,
		customWriteField{column: `"_ldv_owner_id"`, cast: "::uuid", value: records.TextValue(facts.OwnerID)},
		customWriteField{column: `"_ldv_owner_team"`, cast: "::uuid"},
		customWriteField{column: `"_ldv_business_unit"`, cast: "::uuid", value: records.TextValue(facts.BusinessUnit)})
	return fields, facts, nil
}

// Only accepts validated create assignments plus the trusted owner facts.
func insertOwnedFields(ctx context.Context, tx pgx.Tx, route customRoute, suppliedID *string, conflictColumns []string, fields []customWriteField, facts security.Record) (string, error) {
	// Use the exact native unique arbiter; never resolve an existing
	// row's GUID or modify it, even if the caller could read that row.
	id, err := insertCustomFields(ctx, tx, route, suppliedID, conflictColumns, fields)
	if err != nil {
		return "", err
	}
	if !validCustomGUID(id) || (suppliedID != nil && !strings.EqualFold(id, *suppliedID)) {
		return "", fmt.Errorf("owned create changed requested identity")
	}
	// Confirm the transaction produced exactly the intended native
	// ownership and incarnation; never return a representation.
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	key := pgx.Identifier{route.primary}.Sanitize()
	var valid bool
	err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM ONLY "+relation+" AS r WHERE r."+key+`=$1::uuid AND
		r._ldv_owner_id=$2::uuid AND r._ldv_owner_team IS NULL AND r._ldv_business_unit=$3::uuid
		AND EXISTS(SELECT 1 FROM ldv_internal.custom_record_identities ri WHERE ri.table_id=$4::uuid AND ri.record_id=r.`+key+"))",
		id, facts.OwnerID, facts.BusinessUnit, route.tableID).Scan(&valid)
	if err != nil {
		return "", err
	}
	if !valid {
		return "", fmt.Errorf("owned create did not persist expected ownership and identity")
	}
	return id, nil
}
