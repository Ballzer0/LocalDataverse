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

// Both assignment kinds share exactly the same scoped source mutation.
// The target is a single active local identity in the existing owning BU;
// this cannot infer membership, change BU, mix scalar writes, or insert.
func assignOwnedRecord(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate, assignee *records.RecordReference, version *string) (string, error) {
	if !route.ownedRead || !route.ownedLifecycle || !route.registeredTeams ||
		alternate != nil || !validCustomGUID(id) || !changes.ConditionalPatch || changes.StructuralOnly || len(changes.Fields) != 0 || len(changes.References) != 1 ||
		assignee == nil || assignee.Alternate != nil || assignee.PriorCreate != 0 || !validCustomGUID(assignee.ID) {
		return "", records.ErrInvalidUpdate
	}
	if !((assignee.EntitySet == "systemusers" && route.assignUser) || (assignee.EntitySet == "teams" && route.assignTeam)) {
		return "", records.ErrInvalidUpdate
	}
	if err := validateAssignmentSource(ctx, tx, p, route, entitySet); err != nil {
		return "", err
	}

	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	args := []any{id}
	where := key + "=$1::uuid"
	where += " AND " + ownedAssignmentPredicate(p, entitySet, route, &args)
	// Scope and lock the existing row BEFORE examining the proposed
	// recipient. Unauthorized sources cannot be used as a target oracle.
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	var currentBU string
	err := tx.QueryRow(ctx, "SELECT "+customRecordSource+"._ldv_business_unit::text FROM ONLY "+relation+" AS "+customRecordSource+" WHERE "+where+" FOR UPDATE", args...).Scan(&currentBU)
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
	if err := validateAssignmentDirectory(ctx, tx, p, assignee.EntitySet); err != nil {
		return "", err
	}

	facts, err := authorizeAssignmentRecipient(ctx, tx, entitySet, assignee, currentBU)
	if err != nil {
		return "", err
	}
	if (facts.OwnerID == "") == (facts.OwnerTeam == "") || facts.BusinessUnit != currentBU {
		return "", fmt.Errorf("invalid assignment recipient facts")
	}
	fields := []customWriteField{
		{column: `"_ldv_owner_id"`, cast: "::uuid"},
		{column: `"_ldv_owner_team"`, cast: "::uuid"},
	}
	if facts.OwnerID != "" {
		fields[0].value = records.TextValue(facts.OwnerID)
	} else {
		fields[1].value = records.TextValue(facts.OwnerTeam)
	}
	assignments := customFieldAssignments(&args, fields)
	var actual, bu string
	var owner, team *string
	err = tx.QueryRow(ctx, "UPDATE ONLY "+relation+" AS "+customRecordSource+" SET "+assignments+" WHERE "+where+
		" RETURNING "+key+"::text,_ldv_owner_id::text,_ldv_owner_team::text,_ldv_business_unit::text", args...).Scan(&actual, &owner, &team, &bu)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	if err != nil {
		return "", customCreateError(err)
	}
	matches := func(actual *string, expected string) bool {
		if expected == "" {
			return actual == nil
		}
		return actual != nil && strings.EqualFold(*actual, expected)
	}
	if !strings.EqualFold(actual, id) || !matches(owner, facts.OwnerID) || !matches(team, facts.OwnerTeam) || bu != currentBU {
		return "", fmt.Errorf("owner assignment did not persist exact intended identity")
	}
	return actual, nil
}

// Share the source validation and predicates with self-access inspection.
// Route loading has already validated the ordinary native update path.
func validateAssignmentSource(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet string) error {
	for _, op := range []string{"read", "write", "assign"} {
		if !security.HasPrivilege(p, entitySet, op) {
			return records.ErrForbidden
		}
	}
	// The same exact schema/model gate as ownerid navigation plus the
	// assignment-specific physical side effect guard. The ordinary
	// scoped update loader already checked native triggers and FK effects.
	var valid, secured bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(`+ownershipNavigationMappings+` AND a.table_id=$1::uuid AND a.logical_name='ownerid'),
        COALESCE((SELECT is_secured FROM catalog_attributes WHERE table_id=$1::uuid AND logical_name='ownerid'),false)`, route.tableID).Scan(&valid, &secured)
	if err != nil {
		return err
	}
	if !valid {
		return records.ErrInvalidUpdate
	}
	if !security.CanField(p, entitySet, "ownerid", "read", secured) || !security.CanField(p, entitySet, "ownerid", "write", secured) {
		return records.ErrForbidden
	}
	if err = tx.QueryRow(ctx, "SELECT "+ownedAssignmentConfigurationSQL("$1"), route.relation).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("owner assignment configuration could affect unrelated identity data")
	}
	return nil
}

func ownedAssignmentPredicate(p security.Principal, entitySet string, route customRoute, args *[]any) string {
	scope := security.ScopeForAssign(p, entitySet)
	if route.assignShares && route.ownedLifecycle && route.registeredTeams {
		scope = security.ScopeForSharedAssign(p, entitySet)
	}
	return ownedReadPredicate(p, entitySet, route, args) + " AND " +
		ownedWritePredicate(p, entitySet, route, args) + " AND " +
		ownedRowPredicate(p, route, scope, args)
}

// This checks only the caller's directory prerequisites. The concrete
// recipient must still be active, eligible and in the same owning BU.
func validateAssignmentDirectory(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet string) error {
	target, enabled, err := loadDirectory(ctx, tx, p, entitySet)
	if err != nil {
		return err
	}
	if !enabled || !target.directory.principalKey {
		return records.ErrNotFound
	}
	if !security.Can(p, entitySet, "appendto", security.Record{OrganizationOwned: true}) {
		return records.ErrForbidden
	}
	return nil
}

// The caller has already authorized and locked the source and the
// exact target directory. Check only the native identity named by that
// directory, then its independently proven underlying Read eligibility.
func authorizeAssignmentRecipient(ctx context.Context, tx pgx.Tx, entitySet string, assignee *records.RecordReference, currentBU string) (security.Record, error) {
	switch assignee.EntitySet {
	case "systemusers":
		facts, err := lockActivePrincipalOwnership(ctx, tx, assignee.ID)
		if err != nil {
			return security.Record{}, err
		}
		if facts.BusinessUnit != currentBU {
			return security.Record{}, records.ErrForbidden
		}
		if err = requireDirectRecipientRead(ctx, tx, entitySet, facts); err != nil {
			return security.Record{}, err
		}
		return facts, nil
	case "teams":
		facts, group, err := lockActiveTeamOwnership(ctx, tx, assignee.ID)
		if err != nil {
			return security.Record{}, err
		}
		if facts.BusinessUnit != currentBU {
			return security.Record{}, records.ErrForbidden
		}
		if err = requireTeamRecipientRead(ctx, tx, entitySet, group, facts.OwnerTeam); err != nil {
			return security.Record{}, err
		}
		return facts, nil
	default:
		return security.Record{}, records.ErrInvalidUpdate
	}
}

// Resolve only the exact active registry identity. The returned Entra
// group ID, never the input local UUID, determines recipient role eligibility.
func lockActiveTeamOwnership(ctx context.Context, tx pgx.Tx, team string) (security.Record, string, error) {
	facts := security.Record{OwnerTeam: team}
	var group string
	err := tx.QueryRow(ctx, `SELECT business_unit::text,entra_group_id::text FROM ldv_internal.lock_active_group_team($1::uuid)`, team).Scan(&facts.BusinessUnit, &group)
	if errors.Is(err, pgx.ErrNoRows) {
		return security.Record{}, "", records.ErrForbidden
	}
	if err != nil {
		return security.Record{}, "", err
	}
	return facts, group, nil
}

// Group role assignments are keyed by Entra group ID, NOT by the local
// team GUID. The locked mapping supplies the sole eligible group ID.
func requireTeamRecipientRead(ctx context.Context, tx pgx.Tx, entitySet, group, team string) error {
	return requireTeamRecipientPrivilege(ctx, tx, entitySet, group, team, "read")
}

func requireTeamRecipientPrivilege(ctx context.Context, tx pgx.Tx, entitySet, group, team, operation string) error {
	rows, err := tx.Query(ctx, `SELECT r.admin,COALESCE(g.depth,''),gr.business_unit::text,gr.direct_basic
        FROM public.group_roles gr JOIN public.roles r ON r.id=gr.role_id
        LEFT JOIN public.role_grants g ON g.role_id=r.id AND g.entity=$2 AND g.operation=$3
        WHERE gr.group_id=$1::uuid`, group, entitySet, operation)
	if err != nil {
		return err
	}
	defer rows.Close()
	var grants []security.Grant
	var admin bool
	for rows.Next() {
		var isAdmin bool
		g := security.Grant{Entity: entitySet, Operation: operation, Team: team}
		if err = rows.Scan(&isAdmin, &g.Depth, &g.BusinessUnit, &g.DirectBasic); err != nil {
			return err
		}
		admin = admin || isAdmin
		grants = append(grants, g)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !security.TeamHasPrivilege(team, entitySet, operation, grants, admin) {
		return records.ErrForbidden
	}
	return nil
}

// Only proven direct local role assignments are available for an arbitrary
// recipient. Reuse the pure row policy on the proposed owner facts instead
// of inventing an entitlement from the assigner's Entra memberships.
func requireDirectRecipientRead(ctx context.Context, tx pgx.Tx, entitySet string, facts security.Record) error {
	return requireDirectRecipientPrivilege(ctx, tx, entitySet, facts, "read")
}

func requireDirectRecipientPrivilege(ctx context.Context, tx pgx.Tx, entitySet string, facts security.Record, operation string) error {
	if operation != "read" && operation != "write" && operation != "delete" && operation != "assign" && operation != "append" && operation != "appendto" {
		return records.ErrForbidden
	}
	rows, err := tx.Query(ctx, `SELECT r.admin,COALESCE(g.depth,'')
        FROM public.principal_roles pr JOIN public.roles r ON r.id=pr.role_id
        LEFT JOIN public.role_grants g ON g.role_id=r.id AND g.entity=$2 AND g.operation=$3
        WHERE pr.principal_id=$1::uuid`, facts.OwnerID, entitySet, operation)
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
			recipient.Grants = append(recipient.Grants, security.Grant{Entity: entitySet, Operation: operation, Depth: depth, BusinessUnit: facts.BusinessUnit, DirectBasic: true})
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !security.Can(recipient, entitySet, operation, facts) {
		return records.ErrForbidden
	}
	return nil
}
