package store

import (
	"context"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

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
	endpoints := []relationshipEndpoint{{route: source, address: address, needsAppend: true, needsAppendTo: true}, {route: target, address: reference, needsAppend: true}}
	// Resolve both table/operation/primary gates before looking at
	// record existence or touching the bridge.
	for _, endpoint := range endpoints {
		if err := authorizeRelationshipEndpoint(ctx, tx, p, endpoint); err != nil {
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
			id, _, err := readRelationshipEndpoint(ctx, tx, p, *e, false)
			if err != nil {
				return err
			}
			e.address.ID = id
		}
	}
	sourceID, targetID := endpoints[0].address.ID, endpoints[1].address.ID
	if err := lockRelationshipEndpoints(ctx, tx, p, endpoints); err != nil {
		return err
	}
	return mutateBridgeEdge(ctx, tx, lookup, sourceID, targetID, remove)
}
