package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

var _ records.ShareInspector = (*Store)(nil)

// SharedPrincipals inspects exact explicit grants, including dormant grants
// to known local recipients eligible for revocation. It does not attempt
// to compute their effective access, infer Entra memberships, or list roles.
func (s *Store) SharedPrincipals(ctx context.Context, p security.Principal, target records.RecordReference) ([]records.SharedPrincipal, error) {
	if !recordIdentifier.MatchString(target.EntitySet) || target.EntitySet == "accounts" ||
		!validCustomGUID(target.ID) || target.Alternate != nil || target.PriorCreate != 0 {
		return nil, records.ErrInvalidUpdate
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	set := target.EntitySet
	route, err := loadCustomRouteMode(ctx, tx, p, set, "read", true)
	if err != nil {
		return nil, err
	}
	if !route.inspectShares || !route.ownedRead || !route.ownedLifecycle || !route.registeredTeams || !route.revokeRead {
		return nil, records.ErrNotFound
	}
	if !security.HasPrivilege(p, set, "share") {
		return nil, records.ErrForbidden
	}
	// Require both directories before looking at the target or its fact
	// count. Otherwise existence or omission of a recipient might be
	// inferred by comparing an empty result with a permission error.
	dirs := make(map[bool]customRoute, 2)
	for _, entitySet := range []string{"systemusers", "teams"} {
		dir, enabled, err := loadDirectory(ctx, tx, p, entitySet)
		if err != nil {
			return nil, err
		}
		if !enabled {
			return nil, records.ErrNotFound
		}
		dirs[entitySet == "teams"] = dir
	}
	generation, err := scopedInspectionGeneration(ctx, tx, p, route, target, true)
	if err != nil {
		return nil, err
	}
	// Exact typed local identities, bound table/record/generation, one row
	// per recipient. Unregistered or removed identities are not exposed.
	// Known inactive recipients remain visible as revocable explicit facts.
	rows, err := tx.Query(ctx, `SELECT sh.grantee_id::text,sh.grantee_is_team,
		bool_or(sh.operation='read'),bool_or(sh.operation='write'),bool_or(sh.operation='delete'),bool_or(sh.operation='assign'),bool_or(sh.operation='append'),bool_or(sh.operation='appendto')
		FROM ONLY public.custom_record_shares sh
		WHERE sh.table_id=$1::uuid AND sh.record_id=$2::uuid AND sh.lifecycle AND sh.lifecycle_generation=$3::uuid
		  AND ((NOT sh.grantee_is_team AND EXISTS(SELECT 1 FROM ONLY public.principals p WHERE p.id=sh.grantee_id))
		    OR (sh.grantee_is_team AND EXISTS(SELECT 1 FROM ONLY public.group_teams t WHERE t.id=sh.grantee_id)))
		GROUP BY sh.grantee_id,sh.grantee_is_team
		ORDER BY sh.grantee_is_team,sh.grantee_id LIMIT $4`,
		route.tableID, target.ID, generation, records.MaxSharedPrincipals+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]records.SharedPrincipal, 0)
	for rows.Next() {
		var result records.SharedPrincipal
		var team, read, write, deleteRight, assign, appendRight, appendTo bool
		if err := rows.Scan(&result.ID, &team, &read, &write, &deleteRight, &assign, &appendRight, &appendTo); err != nil {
			return nil, err
		}
		if len(out) == records.MaxSharedPrincipals {
			return nil, records.ErrListLimit
		}
		dir := dirs[team]
		result.LogicalName, result.PrimaryProperty = dir.directory.logical, dir.primary
		if read {
			result.Rights |= records.ShareRead
		}
		if write {
			result.Rights |= records.ShareWrite
		}
		if deleteRight {
			result.Rights |= records.ShareDelete
		}
		if assign {
			result.Rights |= records.ShareAssign
		}
		if appendRight {
			result.Rights |= records.ShareAppend
		}
		if appendTo {
			result.Rights |= records.ShareAppendTo
		}
		if !result.Rights.Valid() {
			return nil, fmt.Errorf("invalid tracked share mask")
		}
		out = append(out, result)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// Both inspectors require a readable target and exact native incarnation.
// Listing other recipients additionally requires ordinary nonshared Share.
func scopedInspectionGeneration(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, target records.RecordReference, requireShare bool) (string, error) {
	// The primary property must be a readable native key, as with ordinary
	// record reads. No protected fields or owner names are projected.
	var keyValid bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_attributes a
		WHERE a.table_id=$1::uuid AND a.logical_name=$2 AND a.is_primary_id
		  AND a.attribute_type='Uniqueidentifier' AND NOT a.is_secured
		  AND NOT a.allow_ownership_property_read AND NOT a.allow_lookup_property_read AND NOT a.allow_multiselect_read)`,
		route.tableID, route.primary).Scan(&keyValid)
	if err != nil {
		return "", err
	}
	if !keyValid {
		return "", records.ErrNotFound
	}
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	args := []any{target.ID, route.tableID, route.relation, route.primary}
	where := key + "=$1::uuid AND " + ownedReadPredicate(p, target.EntitySet, route, &args)
	if requireShare {
		where += " AND " + ownedRowPredicate(p, route, security.ScopeForShare(p, target.EntitySet), &args)
	}
	var generation string
	// Resolve the exact physical incarnation with the authorized source,
	// not just any catalog identity that happens to share its GUID.
	err = tx.QueryRow(ctx, "SELECT ri.generation_id::text FROM ONLY "+relation+" AS "+customRecordSource+
		" JOIN ONLY ldv_internal.custom_record_identities ri ON ri.record_id="+key+
		" AND ri.table_id=$2::uuid AND ri.relation_name=$3 AND ri.primary_id=$4 WHERE "+where, args...).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return generation, nil
}
