package store

import (
	"context"
	"errors"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

var _ records.PrincipalAccessInspector = (*Store)(nil)

// PrincipalAccess uses the actual authenticated user's resolved local policy.
// In particular, it must not use the caller's signed Entra groups to compute
// another subject's rights. The target may be inspected only if readable,
// so the diagnostic is not an existence oracle for inaccessible records.
func (s *Store) PrincipalAccess(ctx context.Context, p security.Principal, boundUser string, target records.RecordReference) (records.RecordAccessRights, error) {
	if !validCustomGUID(boundUser) || !recordIdentifier.MatchString(target.EntitySet) || target.EntitySet == "accounts" ||
		!validCustomGUID(target.ID) || target.Alternate != nil || target.PriorCreate != 0 {
		return 0, records.ErrInvalidUpdate
	}
	if !validCustomGUID(p.ID) || !strings.EqualFold(p.ID, boundUser) {
		return 0, records.ErrForbidden
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	_, enabled, err := loadDirectory(ctx, tx, p, "systemusers")
	if err != nil {
		return 0, err
	}
	if !enabled {
		return 0, records.ErrNotFound
	}
	// The bound principal must still exist and be active in the same
	// database snapshot as the scoped target. No name/field is read.
	var active bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ONLY public.principals WHERE id=$1::uuid AND active)`, boundUser).Scan(&active)
	if err != nil {
		return 0, err
	}
	if !active {
		return 0, records.ErrForbidden
	}
	set := target.EntitySet
	route, err := loadCustomRouteMode(ctx, tx, p, set, "read", true)
	if err != nil {
		return 0, err
	}
	if !route.inspectPrincipal || !route.ownedRead || !route.ownedLifecycle || !route.registeredTeams {
		return 0, records.ErrNotFound
	}
	generation, err := scopedInspectionGeneration(ctx, tx, p, route, target, false)
	if err != nil {
		return 0, err
	}
	rights := records.AccessRead
	// Reuse the exact ordinary write/delete route validations, including
	// native side-effect configuration checks. A disabled route or a
	// missing underlying privilege cannot advertise that operation.
	// Unexpected errors fail the entire query rather than inventing access.
	for _, op := range []struct {
		name      string
		bit       records.RecordAccessRights
		predicate func(security.Principal, string, customRoute, *[]any) string
	}{{"write", records.AccessWrite, ownedScalarWritePredicate}, {"delete", records.AccessDelete, ownedDeletePredicate}} {
		opRoute, err := loadCustomRouteMode(ctx, tx, p, set, op.name, true)
		if errors.Is(err, records.ErrNotFound) || errors.Is(err, records.ErrForbidden) {
			continue
		}
		if err != nil {
			return 0, err
		}
		allowed, err := hasInspectionScope(ctx, tx, target, generation, opRoute, func(args *[]any) string { return op.predicate(p, set, opRoute, args) })
		if err != nil {
			return 0, err
		}
		if allowed {
			rights |= op.bit
		}
		if op.name == "write" && (opRoute.assignUser || opRoute.assignTeam) {
			assignment, err := hasAssignmentAccess(ctx, tx, p, target, generation, opRoute)
			if err != nil {
				return 0, err
			}
			if assignment {
				rights |= records.AccessAssign
			}
		}
	}
	// A share can never supply Share authority. This is source row scope,
	// not a promise that a proposed recipient is eligible for any grant.
	if route.grantUserRead || route.grantTeamRead || route.grantWrite || route.grantDelete || route.revokeRead {
		allowed, err := hasInspectionScope(ctx, tx, target, generation, route, func(args *[]any) string {
			return ownedRowPredicate(p, route, security.ScopeForShare(p, set), args)
		})
		if err != nil {
			return 0, err
		}
		if allowed {
			rights |= records.AccessShare
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return rights, nil
}

// Assignment access is the modeled source eligibility for at least one
// enabled assignee kind; it neither resolves nor interrogates a recipient.
func hasAssignmentAccess(ctx context.Context, tx pgx.Tx, p security.Principal, target records.RecordReference, generation string, route customRoute) (bool, error) {
	err := validateAssignmentSource(ctx, tx, p, route, target.EntitySet)
	if errors.Is(err, records.ErrForbidden) || errors.Is(err, records.ErrInvalidUpdate) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	allowed, err := hasInspectionScope(ctx, tx, target, generation, route, func(args *[]any) string {
		return ownedAssignmentPredicate(p, target.EntitySet, route, args)
	})
	if err != nil || !allowed {
		return false, err
	}
	for _, option := range []struct {
		set     string
		enabled bool
	}{{"systemusers", route.assignUser}, {"teams", route.assignTeam}} {
		if !option.enabled {
			continue
		}
		err := validateAssignmentDirectory(ctx, tx, p, option.set)
		if errors.Is(err, records.ErrForbidden) || errors.Is(err, records.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// The already-authorized target identity is pinned to the current
// incarnation; the supplied predicate comes only from the existing trusted
// store row-policy functions above, not from URL parameters.
func hasInspectionScope(ctx context.Context, tx pgx.Tx, target records.RecordReference, generation string, route customRoute, predicate func(*[]any) string) (bool, error) {
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	args := []any{target.ID, route.tableID, generation, route.relation, route.primary}
	where := key + "=$1::uuid AND " + predicate(&args)
	var allowed bool
	err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM ONLY "+relation+" AS "+customRecordSource+
		" JOIN ONLY ldv_internal.custom_record_identities ri ON ri.record_id="+key+
		" AND ri.table_id=$2::uuid AND ri.generation_id=$3::uuid AND ri.relation_name=$4 AND ri.primary_id=$5 WHERE "+where+")", args...).Scan(&allowed)
	return allowed, err
}
