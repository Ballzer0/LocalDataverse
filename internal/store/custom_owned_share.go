package store

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

func validShareTarget(c records.ShareTarget) bool {
	exact := func(r records.RecordReference) bool {
		return r.EntitySet != "" && validCustomGUID(r.ID) && r.Alternate == nil && r.PriorCreate == 0
	}
	primary := map[string]string{"systemusers": "systemuserid", "teams": "teamid"}[c.Recipient.EntitySet]
	if !exact(c.Recipient) || primary == "" ||
		(c.RecipientPrimaryProperty != "" && c.RecipientPrimaryProperty != primary && c.RecipientPrimaryProperty != "ownerid") {
		return false
	}
	if c.TypedSource == nil {
		return exact(c.Source)
	}
	t := c.TypedSource
	return c.RecipientPrimaryProperty != "" && c.Source.EntitySet == "" && c.Source.ID == "" && c.Source.Alternate == nil && c.Source.PriorCreate == 0 &&
		recordIdentifier.MatchString(t.LogicalName) && recordIdentifier.MatchString(t.PrimaryProperty) && validCustomGUID(t.ID)
}

// Source authorization and locking precede recipient resolution. Only a
// proven local user or registered team with underlying Read and every requested privilege is eligible
// to receive a grant; revocation intentionally has no recipient eligibility gate.
// No membership inference, field grants, cascading effects, or other
// access rights are created.
func changeOwnedShare(ctx context.Context, tx pgx.Tx, p security.Principal, c records.ShareTarget, rights records.ShareRights, revoke bool) error {
	if !validShareTarget(c) || (revoke && rights != 0) || (!revoke && !rights.Valid()) {
		return records.ErrInvalidUpdate
	}
	if t := c.TypedSource; t != nil {
		// The key name is checked against the catalog in this same
		// transaction; logical name and EntitySetName need not match.
		err := tx.QueryRow(ctx, `SELECT t.entity_set_name FROM public.catalog_tables t
			JOIN public.catalog_record_routes r ON r.table_id=t.id
			JOIN public.catalog_attributes a ON a.table_id=t.id AND a.logical_name=t.primary_id
			WHERE t.logical_name=$1 AND t.primary_id=$2 AND a.is_primary_id
			  AND a.attribute_type='Uniqueidentifier' AND NOT a.is_secured`, t.LogicalName, t.PrimaryProperty).Scan(&c.Source.EntitySet)
		if errors.Is(err, pgx.ErrNoRows) {
			return records.ErrNotFound
		}
		if err != nil {
			return err
		}
		c.Source.ID = t.ID
	}
	entitySet := c.Source.EntitySet
	// Only routable custom record sets are supported. A typed action
	// cannot expose a migration row whose set cannot be addressed by
	// the ordinary read API, or shadow the dedicated Accounts backend.
	if !recordIdentifier.MatchString(entitySet) || entitySet == "accounts" {
		return records.ErrNotFound
	}
	route, err := loadCustomRouteMode(ctx, tx, p, entitySet, "read", true)
	if err != nil {
		return err
	}
	readEnabled := route.grantUserRead
	if c.Recipient.EntitySet == "teams" {
		readEnabled = route.grantTeamRead
	}
	enabledForOperation := (rights&records.ShareRead == 0 || readEnabled) &&
		(rights&records.ShareWrite == 0 || (route.writeShares && route.grantWrite))
	if revoke {
		enabledForOperation = route.revokeRead
	}
	if !route.ownedRead || !route.ownedLifecycle || !route.registeredTeams || !enabledForOperation {
		return records.ErrNotFound
	}
	if !security.HasPrivilege(p, entitySet, "share") {
		return records.ErrForbidden
	}
	if rights&records.ShareWrite != 0 && !security.HasPrivilege(p, entitySet, "write") {
		return records.ErrForbidden
	}
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	args := []any{c.Source.ID}
	where := key + "=$1::uuid AND " + ownedReadPredicate(p, entitySet, route, &args)
	where += " AND " + ownedRowPredicate(p, route, security.ScopeForShare(p, entitySet), &args)
	if rights&records.ShareWrite != 0 {
		where += " AND " + ownedWritePredicate(p, entitySet, route, &args)
	}
	var actual string
	err = tx.QueryRow(ctx, "SELECT "+key+"::text FROM ONLY "+relation+" AS "+customRecordSource+" WHERE "+where+" FOR UPDATE", args...).Scan(&actual)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.ErrNotFound
	}
	if err != nil {
		return err
	}
	var generation string
	err = tx.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities
		WHERE table_id=$1::uuid AND record_id=$2::uuid`, route.tableID, actual).Scan(&generation)
	if err != nil {
		return err
	}
	directory, enabled, err := loadDirectory(ctx, tx, p, c.Recipient.EntitySet)
	if err != nil {
		return err
	}
	if !enabled || (c.RecipientPrimaryProperty == "ownerid" && !directory.directory.principalKey) {
		return records.ErrNotFound
	}
	// Revocation removes an exact typed share fact, not the recipient's
	// effective privileges. Do not require an active identity or role:
	// otherwise revoked/disabled principals could retain dormant shares.
	// Absent exact facts are indistinguishable from successful deletion.
	if revoke {
		var revoked bool
		if err := tx.QueryRow(ctx, `SELECT ldv_internal.revoke_owned_read_share($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::boolean)`,
			route.tableID, actual, generation, c.Recipient.ID, c.Recipient.EntitySet == "teams").Scan(&revoked); err != nil {
			return err
		}
		if !revoked {
			return records.ErrForbidden
		}
		return nil
	}
	// Validate each requested recipient privilege before inserting any fact.
	operations := []string{"read"}
	if rights&records.ShareWrite != 0 {
		operations = append(operations, "write")
	}
	switch c.Recipient.EntitySet {
	case "systemusers":
		facts, err := lockActivePrincipalOwnership(ctx, tx, c.Recipient.ID)
		if err != nil {
			return err
		}
		for _, operation := range operations {
			if err = requireDirectRecipientPrivilege(ctx, tx, entitySet, facts, operation); err != nil {
				return err
			}
		}
	case "teams":
		facts, group, err := lockActiveTeamOwnership(ctx, tx, c.Recipient.ID)
		if err != nil {
			return err
		}
		for _, operation := range operations {
			if err = requireTeamRecipientPrivilege(ctx, tx, entitySet, group, facts.OwnerTeam, operation); err != nil {
				return err
			}
		}
	default:
		return records.ErrInvalidUpdate
	}
	isTeam := c.Recipient.EntitySet == "teams"
	if rights&records.ShareRead != 0 {
		var granted bool
		if isTeam {
			err = tx.QueryRow(ctx, `SELECT ldv_internal.grant_owned_team_read_share($1::uuid,$2::uuid,$3::uuid,$4::uuid)`, route.tableID, actual, generation, c.Recipient.ID).Scan(&granted)
		} else {
			err = tx.QueryRow(ctx, `SELECT ldv_internal.grant_owned_user_read_share($1::uuid,$2::uuid,$3::uuid,$4::uuid)`, route.tableID, actual, generation, c.Recipient.ID).Scan(&granted)
		}
		if err != nil {
			return err
		}
		if !granted {
			return records.ErrForbidden
		}
	}
	if rights&records.ShareWrite != 0 {
		var granted bool
		err = tx.QueryRow(ctx, `SELECT ldv_internal.grant_owned_write_share($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::boolean)`, route.tableID, actual, generation, c.Recipient.ID, isTeam).Scan(&granted)
		if err != nil {
			return err
		}
		if !granted {
			return records.ErrForbidden
		}
	}
	return nil
}
