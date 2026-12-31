package store

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

func validGrantUserReadShare(c records.GrantUserReadShare) bool {
	exact := func(r records.RecordReference) bool {
		return r.EntitySet != "" && validCustomGUID(r.ID) && r.Alternate == nil && r.PriorCreate == 0
	}
	return exact(c.Source) && exact(c.Recipient) && c.Recipient.EntitySet == "systemusers"
}

// Source authorization and locking precede recipient resolution. Only a
// proven local direct-role user is eligible; no membership inference,
// field grants, cascading effects, or other access rights are created.
func grantOwnedUserReadShare(ctx context.Context, tx pgx.Tx, p security.Principal, c records.GrantUserReadShare) error {
	if !validGrantUserReadShare(c) {
		return records.ErrInvalidUpdate
	}
	entitySet := c.Source.EntitySet
	route, err := loadCustomRouteMode(ctx, tx, p, entitySet, "read", true)
	if err != nil {
		return err
	}
	if !route.ownedRead || !route.ownedLifecycle || !route.registeredTeams || !route.grantUserRead {
		return records.ErrNotFound
	}
	if !security.HasPrivilege(p, entitySet, "share") {
		return records.ErrForbidden
	}
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	args := []any{c.Source.ID}
	where := key + "=$1::uuid AND " + ownedReadPredicate(p, entitySet, route, &args)
	where += " AND " + ownedRowPredicate(p, route, security.ScopeForShare(p, entitySet), &args)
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
	_, enabled, err := loadDirectory(ctx, tx, p, c.Recipient.EntitySet)
	if err != nil {
		return err
	}
	if !enabled {
		return records.ErrNotFound
	}
	facts, err := lockActivePrincipalOwnership(ctx, tx, c.Recipient.ID)
	if err != nil {
		return err
	}
	// Checking Read on the proposed recipient's own facts proves an
	// underlying direct Read privilege even when the actual row is in
	// a different BU. The existing shared-read policy still decides
	// every subsequent access, and secured fields stay independent.
	if err = requireDirectRecipientRead(ctx, tx, entitySet, facts); err != nil {
		return err
	}
	var granted bool
	err = tx.QueryRow(ctx, `SELECT ldv_internal.grant_owned_user_read_share($1::uuid,$2::uuid,$3::uuid,$4::uuid)`,
		route.tableID, actual, generation, facts.OwnerID).Scan(&granted)
	if err != nil {
		return err
	}
	if !granted {
		return records.ErrForbidden
	}
	return nil
}
