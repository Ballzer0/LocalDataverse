package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

type edgeEndpoint struct {
	route     customRoute
	address   records.RecordReference
	appendTo  bool
	alternate *resolvedAlternateKey
}

// Only a private edge, never an endpoint mutation. Strict tracked owned
// routes and ordinary organization-owned routes may coexist. Exact scalar
// alternate addresses resolve under the same scopes as GUID addresses.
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
	reference.EntitySet = lookup.targetSet
	endpoints := []edgeEndpoint{{route: source, address: address, appendTo: true}, {route: target, address: reference}}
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
	// Validate both exact addresses (metadata and key-field grants) before
	// resolving either identity. Lookup-key writes remain unsupported.
	for i := range endpoints {
		e := &endpoints[i]
		if e.address.Alternate == nil {
			if !validCustomGUID(e.address.ID) {
				return records.ErrInvalidUpdate
			}
			continue
		}
		if e.address.ID != "" {
			return records.ErrInvalidUpdate
		}
		var resolved resolvedAlternateKey
		var err error
		if e.route.ownedRead {
			resolved, err = resolveOwnedScalarMutationKey(ctx, tx, p, e.route, e.address.EntitySet, e.address.Alternate)
		} else {
			resolved, err = resolveAlternateKey(ctx, tx, p, e.route, e.address.EntitySet, e.address.Alternate)
		}
		if err != nil {
			return err
		}
		for _, value := range resolved.values {
			if _, lookup := value.GUID(); lookup {
				return records.ErrInvalidAlternateKey
			}
		}
		e.alternate = &resolved
	}
	// Resolve aliases without locks, using every endpoint scope. This is
	// only a canonical identity lookup inside the mutation snapshot, not
	// a separate public read or an authorization shortcut. Recheck exact
	// alias, GUID and scopes together while locking in canonical order.
	for i := range endpoints {
		e := &endpoints[i]
		if e.alternate != nil {
			id, _, err := readEdgeEndpoint(ctx, tx, p, *e, false)
			if err != nil {
				return err
			}
			e.address.ID = id
		}
	}
	sourceID, targetID := endpoints[0].address.ID, endpoints[1].address.ID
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
		_, generation, err := readEdgeEndpoint(ctx, tx, p, endpoint, true)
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
	return mutateBridgeEdge(ctx, tx, lookup, sourceID, targetID, remove)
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
func readEdgeEndpoint(ctx context.Context, tx pgx.Tx, p security.Principal, e edgeEndpoint, lock bool) (string, string, error) {
	route, set := e.route, e.address.EntitySet
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	var args []any
	var terms []string
	if e.alternate != nil {
		args = append(args, e.alternate.args...)
		terms = append(terms, "("+e.alternate.sourcePredicate+")")
	}
	if e.address.ID != "" {
		args = append(args, e.address.ID)
		terms = append(terms, key+fmt.Sprintf("=$%d::uuid", len(args)))
	}
	if len(terms) == 0 || (lock && !validCustomGUID(e.address.ID)) {
		return "", "", records.ErrInvalidUpdate
	}
	from := " FROM ONLY " + relation + " AS " + customRecordSource
	projection := "''::text"
	if route.ownedRead {
		n := len(args)
		args = append(args, route.tableID, route.relation, route.primary)
		from += " JOIN ONLY ldv_internal.custom_record_identities ri ON ri.record_id=" + key + fmt.Sprintf(" AND ri.table_id=$%d::uuid AND ri.relation_name=$%d AND ri.primary_id=$%d", n+1, n+2, n+3)
		projection = "ri.generation_id::text"
		terms = append(terms, ownedReadPredicate(p, set, route, &args),
			ownedWritePredicate(p, set, route, &args),
			ownedRowPredicate(p, route, security.ScopeForAppend(p, set), &args))
		if e.appendTo {
			terms = append(terms, ownedRowPredicate(p, route, security.ScopeForAppendTo(p, set), &args))
		}
	}
	query := "SELECT " + key + "::text," + projection + from + " WHERE " + strings.Join(terms, " AND ") + " LIMIT 2"
	if lock {
		query += " FOR SHARE OF " + customRecordSource
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return "", "", err
	}
	type identity struct{ id, generation string }
	actual, err := pgx.CollectExactlyOneRow(rows, func(r pgx.CollectableRow) (identity, error) {
		var v identity
		err := r.Scan(&v.id, &v.generation)
		return v, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", records.ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if !validCustomGUID(actual.id) || (e.address.ID != "" && !strings.EqualFold(actual.id, e.address.ID)) {
		return "", "", fmt.Errorf("invalid edge endpoint identity")
	}
	return actual.id, actual.generation, nil
}
