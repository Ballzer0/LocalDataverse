package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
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

// The relationship opt-in authorizes changing only the private edge, never
// an endpoint row. Both endpoint tables must be readable, writable and
// appendable at global scope; additionally require Append To on the source.
// Apply the same conservative rule for removal until differential tests
// establish the exact Dataverse privilege matrix.
func changeManyToManyReference(ctx context.Context, tx pgx.Tx, p security.Principal, address records.RecordReference, source customRoute, lookup lookupRoute, reference records.RecordReference, remove bool) error {
	scope := security.Record{OrganizationOwned: true}
	for _, set := range []string{address.EntitySet, lookup.targetSet} {
		for _, operation := range []string{"write", "append"} {
			if !security.Can(p, set, operation, scope) {
				return records.ErrForbidden
			}
		}
	}
	if !security.Can(p, address.EntitySet, "appendto", scope) {
		return records.ErrForbidden
	}
	target, err := loadCustomRoute(ctx, tx, p, lookup.targetSet, "read")
	if err != nil {
		return err
	}
	if err := validateCustomPrimary(ctx, tx, source); err != nil {
		return err
	}
	if err := validateCustomPrimary(ctx, tx, target); err != nil {
		return err
	}
	if err := validateManyToManyBridge(ctx, tx, lookup, source, target); err != nil {
		return err
	}
	if err := validateWritableBridge(ctx, tx, lookup); err != nil {
		return err
	}
	// Validate the alternate identity before checking either endpoint's
	// existence. The edge stores only primary GUIDs.
	var alternate *resolvedAlternateKey
	if reference.Alternate != nil {
		resolved, err := resolveAlternateKey(ctx, tx, p, target, lookup.targetSet, reference.Alternate)
		if err != nil {
			return err
		}
		alternate = &resolved
	}
	var sourceAlternate *resolvedAlternateKey
	if address.Alternate != nil {
		resolved, err := resolveAlternateKey(ctx, tx, p, source, address.EntitySet, address.Alternate)
		if err != nil {
			return err
		}
		sourceAlternate = &resolved
	}
	sourceID := address.ID
	if sourceAlternate != nil {
		sourceID, err = lockResolvedAlternateRecordShared(ctx, tx, source, *sourceAlternate)
		if err != nil {
			return err
		}
	} else if err := lockCustomRecordKey(ctx, tx, source, sourceID); err != nil {
		return err
	}
	targetID := reference.ID
	if alternate != nil {
		// This changes only an edge, so shared locking is enough to
		// prevent key renames without deadlocking opposite directions.
		targetID, err = lockResolvedAlternateRecordShared(ctx, tx, target, *alternate)
		if err != nil {
			return err
		}
	} else if err := lockCustomRecordKey(ctx, tx, target, targetID); err != nil {
		return err
	}
	return mutateBridgeEdge(ctx, tx, lookup, sourceID, targetID, remove)
}

func mutateBridgeEdge(ctx context.Context, tx pgx.Tx, lookup lookupRoute, sourceID, targetID string, remove bool) error {
	relation := pgx.Identifier{"record_data", lookup.bridge}.Sanitize()
	left, right := pgx.Identifier{lookup.bridgeSource}.Sanitize(), pgx.Identifier{lookup.bridgeTarget}.Sanitize()
	if remove {
		// The bridge already forbids incoming foreign keys. The shared
		// guard additionally rejects inheritance paths to protected rows.
		if err := validateRecordEffectsOnOwnedRoutes(ctx, tx, "record_data", lookup.bridge, true); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "DELETE FROM ONLY "+relation+" WHERE "+left+"=$1::uuid AND "+right+"=$2::uuid", sourceID, targetID)
		if err != nil {
			return err
		}
		switch tag.RowsAffected() {
		case 0:
			return records.ErrNotFound
		case 1:
			return nil
		default:
			return fmt.Errorf("edge removal affected multiple rows")
		}
	}
	_, err := tx.Exec(ctx, "INSERT INTO "+relation+" ("+left+","+right+") VALUES ($1::uuid,$2::uuid) ON CONFLICT ("+left+","+right+") DO NOTHING", sourceID, targetID)
	return err
}

// An opted-in writable bridge must be a pure edge table with non-null
// endpoints and an immediate, validated unique pair. A read-only bridge
// may have duplicate edges; mutation must never silently normalize them.
func validateWritableBridge(ctx context.Context, tx pgx.Tx, lookup lookupRoute) error {
	var valid bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
        SELECT 1 FROM pg_catalog.pg_class c
        JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
        JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attname=$2
        JOIN pg_catalog.pg_attribute b ON b.attrelid=c.oid AND b.attname=$3
        JOIN pg_catalog.pg_constraint k ON k.conrelid=c.oid
        WHERE n.nspname='record_data' AND c.relname=$1 AND c.relkind='r'
        AND a.attnotnull AND b.attnotnull
        AND NOT c.relrowsecurity
        AND (SELECT count(*) FROM pg_catalog.pg_constraint fk WHERE fk.conrelid=c.oid AND fk.contype='f')=2
        AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint other WHERE other.conrelid=c.oid AND other.contype NOT IN ('p','u','f'))
        AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger tg WHERE tg.tgrelid=c.oid AND NOT tg.tgisinternal)
        AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_index idx WHERE idx.indrelid=c.oid AND (idx.indexprs IS NOT NULL OR idx.indpred IS NOT NULL))
        AND k.contype IN ('p','u') AND k.convalidated AND NOT k.condeferrable
        AND (k.conkey=ARRAY[a.attnum,b.attnum] OR k.conkey=ARRAY[b.attnum,a.attnum])
        AND (SELECT count(*) FROM pg_catalog.pg_attribute x
            WHERE x.attrelid=c.oid AND x.attnum>0 AND NOT x.attisdropped)=2
        AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_constraint fk
            WHERE fk.contype='f' AND fk.confrelid=c.oid)
    )`, lookup.bridge, lookup.bridgeSource, lookup.bridgeTarget).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("writable many-to-many bridge requires an isolated pure edge table with exactly two endpoint FKs, an immediate unique pair and no unrelated native effects")
	}
	return nil
}
