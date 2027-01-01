package store

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

type edgeEndpoint struct {
	route    customRoute
	address  records.RecordReference
	appendTo bool
}

// New opt-in: only a GUID-addressed private edge, never an endpoint
// mutation. Strict tracked owned routes and ordinary organization-owned
// routes may coexist. Alternate addresses remain on the old unowned path.
func changeOwnedManyToManyReference(ctx context.Context, tx pgx.Tx, p security.Principal, address records.RecordReference, source customRoute, lookup lookupRoute, reference records.RecordReference, remove bool) error {
	if !lookup.many || !lookup.reverseWritable || !lookup.ownedNavigation || !lookup.ownedWritable {
		return records.ErrNotFound
	}
	target, err := loadCustomRouteMode(ctx, tx, p, lookup.targetSet, "read", true)
	if err != nil {
		return err
	}
	if !source.ownedRead && !target.ownedRead {
		return changeManyToManyReference(ctx, tx, p, address, source, lookup, reference, remove)
	}
	if address.Alternate != nil || reference.Alternate != nil || !validCustomGUID(address.ID) || !validCustomGUID(reference.ID) {
		return records.ErrInvalidUpdate
	}
	reference.EntitySet = lookup.targetSet
	endpoints := []edgeEndpoint{{source, address, true}, {target, reference, false}}
	// Resolve both table/operation/primary gates before looking at
	// record existence or touching the bridge.
	for _, endpoint := range endpoints {
		if err := authorizeEdgeEndpoint(ctx, tx, p, endpoint); err != nil {
			return err
		}
	}
	if err := validateManyToManyBridge(ctx, tx, lookup, source, target); err != nil {
		return err
	}
	if err := validateWritableBridge(ctx, tx, lookup); err != nil {
		return err
	}
	// Opposite navigation directions use identical physical lock order.
	// Lock with FOR SHARE, not KEY SHARE: ownership/nonkey changes must
	// conflict with a stale authorization snapshot as well as deletion.
	sort.SliceStable(endpoints, func(i, j int) bool {
		a, b := endpoints[i], endpoints[j]
		if a.route.tableID != b.route.tableID {
			return a.route.tableID < b.route.tableID
		}
		return strings.ToLower(a.address.ID) < strings.ToLower(b.address.ID)
	})
	generations := make([]string, len(endpoints))
	for i, endpoint := range endpoints {
		generation, err := lockEdgeEndpoint(ctx, tx, p, endpoint)
		if err != nil {
			return err
		}
		generations[i] = generation
	}
	// A share-only revoke doesn't change a physical row. If the endpoint
	// can revoke through the API, use the existing exact-identity conflict
	// fence after both physical row locks. No logical generation or ETag
	// changes; a stale RR mutation fails and the executor retries.
	for i, endpoint := range endpoints {
		if !endpoint.route.ownedRead || !endpoint.route.revokeRead {
			continue
		}
		var serialized bool
		err := tx.QueryRow(ctx, `SELECT ldv_internal.serialize_owned_share_change($1::uuid,$2::uuid,$3::uuid)`, endpoint.route.tableID, endpoint.address.ID, generations[i]).Scan(&serialized)
		if err != nil {
			return err
		}
		if !serialized {
			return records.ErrNotFound
		}
	}
	return mutateBridgeEdge(ctx, tx, lookup, address.ID, reference.ID, remove)
}

func authorizeEdgeEndpoint(ctx context.Context, tx pgx.Tx, p security.Principal, e edgeEndpoint) error {
	if e.route.ownedRead && (!e.route.ownedLifecycle || !e.route.registeredTeams) {
		return records.ErrNotFound
	}
	ops := []string{"write", "append"}
	if e.appendTo {
		ops = append(ops, "appendto")
	}
	for _, op := range ops {
		if e.route.ownedRead {
			if !security.HasPrivilege(p, e.address.EntitySet, op) {
				return records.ErrForbidden
			}
		} else if !security.Can(p, e.address.EntitySet, op, security.Record{OrganizationOwned: true}) {
			return records.ErrForbidden
		}
	}
	return validateCustomPrimary(ctx, tx, e.route)
}

// Row scope is independent on each endpoint. Read shares may establish
// Read, but Write, Append and source AppendTo are all ordinary scopes.
func lockEdgeEndpoint(ctx context.Context, tx pgx.Tx, p security.Principal, e edgeEndpoint) (string, error) {
	route, set := e.route, e.address.EntitySet
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	args := []any{e.address.ID}
	where := key + "=$1::uuid"
	from := " FROM ONLY " + relation + " AS " + customRecordSource
	projection := "''::text"
	if route.ownedRead {
		args = append(args, route.tableID, route.relation, route.primary)
		from += " JOIN ONLY ldv_internal.custom_record_identities ri ON ri.record_id=" + key + " AND ri.table_id=$2::uuid AND ri.relation_name=$3 AND ri.primary_id=$4"
		projection = "ri.generation_id::text"
		where += " AND " + ownedReadPredicate(p, set, route, &args)
		where += " AND " + ownedWritePredicate(p, set, route, &args)
		where += " AND " + ownedRowPredicate(p, route, security.ScopeForAppend(p, set), &args)
		if e.appendTo {
			where += " AND " + ownedRowPredicate(p, route, security.ScopeForAppendTo(p, set), &args)
		}
	}
	var generation string
	err := tx.QueryRow(ctx, "SELECT "+projection+from+" WHERE "+where+" FOR SHARE OF "+customRecordSource, args...).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	return generation, err
}
