package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func validBridgeNames(bridge, left, right string) bool {
	return recordIdentifier.MatchString(bridge) && recordIdentifier.MatchString(left) &&
		recordIdentifier.MatchString(right) && left != right
}

// Metadata alone never authorizes reading arbitrary storage. Both columns
// must physically reference the exact registered endpoint primary keys.
// The private bridge is excluded from direct routes by lookupMappings.
func validateManyToManyBridge(ctx context.Context, tx pgx.Tx, lookup lookupRoute, source, target customRoute) error {
	if !lookup.many || !validBridgeNames(lookup.bridge, lookup.bridgeSource, lookup.bridgeTarget) ||
		lookup.bridge == source.relation || lookup.bridge == target.relation {
		return fmt.Errorf("invalid many-to-many bridge")
	}
	bridge := customRoute{relation: lookup.bridge}
	if err := validateReferenceForeignKey(ctx, tx, bridge, lookupRoute{column: lookup.bridgeSource}, source); err != nil {
		return err
	}
	return validateReferenceForeignKey(ctx, tx, bridge, lookupRoute{column: lookup.bridgeTarget}, target)
}
