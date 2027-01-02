package store

import (
	"context"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// A reverse association is exactly one ordinary forward child lookup
// mutation, not an independently writable collection. The child must be
// strict tracked owned; the parent may be tracked owned or organization
// owned. Both exact GUIDs and both directional catalog opt-ins are required.
func changeOwnedReverseReference(ctx context.Context, tx pgx.Tx, p security.Principal, source records.RecordReference, parent customRoute, reverse lookupRoute, target records.RecordReference, child customRoute, remove bool) error {
	if !reverse.reverse || reverse.many || !reverse.reverseWritable || !reverse.ownedNavigation || !reverse.ownedWritable ||
		!child.ownedRead || !child.ownedLifecycle || !child.registeredTeams {
		return records.ErrNotFound
	}
	// No alternate or unresolved Content-ID addresses enter this path.
	// The shared batch executor resolves prior creates before dispatch.
	if source.Alternate != nil || target.Alternate != nil || source.PriorCreate != 0 || target.PriorCreate != 0 ||
		!validCustomGUID(source.ID) || !validCustomGUID(target.ID) ||
		(target.EntitySet != "" && target.EntitySet != reverse.targetSet) {
		return records.ErrInvalidUpdate
	}
	forward, err := loadLookupRoute(ctx, tx, child.tableID, reverse.forwardNavigation)
	if err != nil {
		return err
	}
	if forward.reverse || forward.many || !forward.writable || !forward.ownedNavigation || !forward.ownedWritable || !forward.ownedReplace ||
		forward.column != reverse.column || forward.secured != reverse.secured || forward.targetSet != source.EntitySet ||
		forward.forwardNavigation != reverse.forwardNavigation {
		return fmt.Errorf("inconsistent owned reverse reference mapping")
	}
	// The forward executor reloads the parent route and independently
	// validates exact native FK, scopes and all current/proposed parents.
	// It must not be possible to use a legacy untracked parent here.
	if parent.ownedRead && (!parent.ownedLifecycle || !parent.registeredTeams) {
		return records.ErrNotFound
	}
	var bind *records.RecordReference
	var expectedID *string
	if remove {
		expectedID = &source.ID
	} else {
		bind = &source
	}
	changes := records.RecordUpdate{References: map[string]*records.RecordReference{reverse.forwardNavigation: bind}}
	_, err = changeOwnedLookup(ctx, tx, p, child, reverse.targetSet, target.ID, nil, changes, forward, bind, nil, expectedID)
	return err
}
