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

type relationshipEndpoint struct {
	route                                 customRoute
	address                               records.RecordReference
	needsAppend, needsAppendTo, exclusive bool
	alternate                             *resolvedAlternateKey
}

// Lock all physical endpoints in canonical order before any revocable identity
// fence. Relationship mutations use ordinary Write and directional
// operation scopes, never scalar-only Write shares. The mutated source may
// request an exclusive row lock; other endpoints are shared.
func lockRelationshipEndpoints(ctx context.Context, tx pgx.Tx, p security.Principal, endpoints []relationshipEndpoint) error {
	// Opposite navigation directions use identical physical lock order.
	// Lock with FOR SHARE, not KEY SHARE: ownership/nonkey changes must
	// conflict with a stale authorization snapshot as well as deletion.
	sort.SliceStable(endpoints, func(i, j int) bool {
		a, b := endpoints[i], endpoints[j]
		if a.route.tableID != b.route.tableID {
			return a.route.tableID < b.route.tableID
		}
		if !strings.EqualFold(a.address.ID, b.address.ID) {
			return strings.ToLower(a.address.ID) < strings.ToLower(b.address.ID)
		}
		return a.exclusive && !b.exclusive
	})
	generations := make([]string, len(endpoints))
	for i, endpoint := range endpoints {
		_, generation, err := readRelationshipEndpoint(ctx, tx, p, endpoint, true)
		if err != nil {
			return err
		}
		generations[i] = generation
	}
	// A share-only revoke doesn't change a physical row. If the endpoint
	// can revoke through the API, use the existing exact-identity conflict
	// fence after all physical row locks. No logical generation or ETag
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
	return nil
}

func authorizeRelationshipEndpoint(ctx context.Context, tx pgx.Tx, p security.Principal, e relationshipEndpoint) error {
	if e.route.ownedRead && (!e.route.ownedLifecycle || !e.route.registeredTeams) {
		return records.ErrNotFound
	}
	ops := []string{"write"}
	if e.needsAppend {
		ops = append(ops, "append")
	}
	if e.needsAppendTo {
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
// Read, but Write and the directional Append/AppendTo are ordinary scopes.
func readRelationshipEndpoint(ctx context.Context, tx pgx.Tx, p security.Principal, e relationshipEndpoint, lock bool) (string, string, error) {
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
			ownedWritePredicate(p, set, route, &args))
		if e.needsAppend {
			terms = append(terms, ownedRowPredicate(p, route, security.ScopeForAppend(p, set), &args))
		}
		if e.needsAppendTo {
			terms = append(terms, ownedRowPredicate(p, route, security.ScopeForAppendTo(p, set), &args))
		}
	}
	query := "SELECT " + key + "::text," + projection + from + " WHERE " + strings.Join(terms, " AND ") + " LIMIT 2"
	if lock {
		if e.exclusive {
			query += " FOR UPDATE OF " + customRecordSource
		} else {
			query += " FOR SHARE OF " + customRecordSource
		}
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
