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

// Assignment changes only private owner columns. An arbitrary outgoing FK
// that uses one of those columns could turn this into an implicit relation
// or existence check on unrelated data. Allow only exact single-column
// foreign keys to the corresponding authoritative identity tables.
func ownedAssignmentConfigurationSQL(relation string) string {
	return `NOT EXISTS(SELECT 1 FROM pg_catalog.pg_class c
        JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
        JOIN pg_catalog.pg_constraint fk ON fk.conrelid=c.oid AND fk.contype='f'
        JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attnum=ANY(fk.conkey)
        WHERE n.nspname='record_data' AND c.relname=` + relation + `
          AND a.attname IN ('_ldv_owner_id','_ldv_owner_team')
          AND NOT (cardinality(fk.conkey)=1 AND cardinality(fk.confkey)=1
            AND EXISTS(SELECT 1 FROM pg_catalog.pg_attribute dst
              WHERE dst.attrelid=fk.confrelid AND dst.attnum=fk.confkey[1]
                AND dst.attname='id' AND NOT dst.attisdropped)
            AND ((a.attname='_ldv_owner_id' AND fk.confrelid='public.principals'::regclass)
                OR (a.attname='_ldv_owner_team' AND fk.confrelid='public.group_teams'::regclass))))`
}

// The first assignment slice is an update-only, single GUID owner bind to
// an active local user in the existing owning BU. It cannot set the BU,
// infer another user's Entra memberships, mix scalar writes, or insert.
func assignOwnedUser(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate, assignee *records.RecordReference, version *string) (string, error) {
	if !route.ownedRead || !route.ownedLifecycle || !route.registeredTeams || !route.assignUser ||
		alternate != nil || !validCustomGUID(id) || !changes.ConditionalPatch || changes.StructuralOnly || len(changes.Fields) != 0 || len(changes.References) != 1 ||
		assignee == nil || assignee.EntitySet != "systemusers" || assignee.Alternate != nil || assignee.PriorCreate != 0 || !validCustomGUID(assignee.ID) {
		return "", records.ErrInvalidUpdate
	}
	for _, op := range []string{"read", "write", "assign"} {
		if !security.HasPrivilege(p, entitySet, op) {
			return "", records.ErrForbidden
		}
	}
	// The same exact schema/model gate as ownerid navigation plus the
	// assignment-specific physical side effect guard. The ordinary
	// scoped update loader already checked native triggers and FK effects.
	var valid, secured bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(`+ownershipNavigationMappings+` AND a.table_id=$1::uuid AND a.logical_name='ownerid'),
        COALESCE((SELECT is_secured FROM catalog_attributes WHERE table_id=$1::uuid AND logical_name='ownerid'),false)`, route.tableID).Scan(&valid, &secured)
	if err != nil {
		return "", err
	}
	if !valid {
		return "", records.ErrInvalidUpdate
	}
	if !security.CanField(p, entitySet, "ownerid", "read", secured) || !security.CanField(p, entitySet, "ownerid", "write", secured) {
		return "", records.ErrForbidden
	}
	if err = tx.QueryRow(ctx, "SELECT "+ownedAssignmentConfigurationSQL("$1"), route.relation).Scan(&valid); err != nil {
		return "", err
	}
	if !valid {
		return "", fmt.Errorf("owner assignment configuration could affect unrelated identity data")
	}

	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	args := []any{id}
	where := key + "=$1::uuid"
	where += " AND " + ownedReadPredicate(p, entitySet, route, &args)
	where += " AND " + ownedWritePredicate(p, entitySet, route, &args)
	where += " AND " + ownedRowPredicate(p, route, security.ScopeForAssign(p, entitySet), &args)
	// Scope and lock the existing row BEFORE examining the proposed
	// recipient. Unauthorized sources cannot be used as a target oracle.
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	var currentBU string
	err = tx.QueryRow(ctx, "SELECT "+customRecordSource+"._ldv_business_unit::text FROM ONLY "+relation+" AS "+customRecordSource+" WHERE "+where+" FOR UPDATE", args...).Scan(&currentBU)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if err = requireOwnedVersion(ctx, tx, route, where, args, version); err != nil {
		return "", err
	}
	// This conservative slice always enforces the optional Dataverse
	// assignee AppendTo gate and independent directory Read.
	target, enabled, err := loadDirectory(ctx, tx, p, "systemusers")
	if err != nil {
		return "", err
	}
	if !enabled || !target.directory.principalKey {
		return "", records.ErrNotFound
	}
	if !security.Can(p, "systemusers", "appendto", security.Record{OrganizationOwned: true}) {
		return "", records.ErrForbidden
	}
	facts, err := lockActivePrincipalOwnership(ctx, tx, assignee.ID)
	if err != nil {
		return "", err
	}
	if facts.BusinessUnit != currentBU {
		return "", records.ErrForbidden
	}
	if err = requireDirectRecipientRead(ctx, tx, entitySet, facts); err != nil {
		return "", err
	}
	fields := []customWriteField{
		{column: `"_ldv_owner_id"`, cast: "::uuid", value: records.TextValue(facts.OwnerID)},
		{column: `"_ldv_owner_team"`, cast: "::uuid"},
	}
	assignments := customFieldAssignments(&args, fields)
	var actual, owner, bu string
	var team *string
	err = tx.QueryRow(ctx, "UPDATE ONLY "+relation+" AS "+customRecordSource+" SET "+assignments+" WHERE "+where+
		" RETURNING "+key+"::text,_ldv_owner_id::text,_ldv_owner_team::text,_ldv_business_unit::text", args...).Scan(&actual, &owner, &team, &bu)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	if err != nil {
		return "", customCreateError(err)
	}
	if !strings.EqualFold(actual, id) || !strings.EqualFold(owner, assignee.ID) || team != nil || bu != currentBU {
		return "", fmt.Errorf("owner assignment did not persist exact intended identity")
	}
	return actual, nil
}

// Only proven direct local role assignments are available for an arbitrary
// recipient. Reuse the pure row policy on the proposed owner facts instead
// of inventing an entitlement from the assigner's Entra memberships.
func requireDirectRecipientRead(ctx context.Context, tx pgx.Tx, entitySet string, facts security.Record) error {
	rows, err := tx.Query(ctx, `SELECT r.admin,COALESCE(g.depth,'')
        FROM public.principal_roles pr JOIN public.roles r ON r.id=pr.role_id
        LEFT JOIN public.role_grants g ON g.role_id=r.id AND g.entity=$2 AND g.operation='read'
        WHERE pr.principal_id=$1::uuid`, facts.OwnerID, entitySet)
	if err != nil {
		return err
	}
	defer rows.Close()
	recipient := security.Principal{ID: facts.OwnerID}
	for rows.Next() {
		var admin bool
		var depth string
		if err = rows.Scan(&admin, &depth); err != nil {
			return err
		}
		recipient.Admin = recipient.Admin || admin
		if depth != "" {
			recipient.Grants = append(recipient.Grants, security.Grant{Entity: entitySet, Operation: "read", Depth: depth, BusinessUnit: facts.BusinessUnit, DirectBasic: true})
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !security.Can(recipient, entitySet, "read", facts) {
		return records.ErrForbidden
	}
	return nil
}
