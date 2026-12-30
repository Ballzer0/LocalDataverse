package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5"
)

// Exact, unconditional, always-enabled version trigger. Do not admit a
// trigger just because its name matches; it must be the same migration
// function and fire on every row INSERT and UPDATE.
func ownedVersionTriggerSQL(trigger string) string {
	return "(" + trigger + ".tgname='ldv_version' AND " + trigger + ".tgfoid='record_data.refresh_record_version()'::regprocedure" +
		" AND NOT " + trigger + ".tgisinternal AND " + trigger + ".tgtype=23 AND " + trigger + ".tgenabled='A'" +
		" AND " + trigger + ".tgnargs=0 AND " + trigger + ".tgattr=''::int2vector AND " + trigger + ".tgqual IS NULL" +
		" AND " + trigger + ".tgoldtable IS NULL AND " + trigger + ".tgnewtable IS NULL)"
}

// Shared route/CSDL/metadata validation on the already-resolved physical
// table OID. The caller supplies a trusted catalog expression, never a URL.
func ownedVersionConfigurationSQL(relationOID string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_attribute va
		JOIN pg_catalog.pg_trigger vt ON vt.tgrelid=va.attrelid
		WHERE va.attrelid=` + relationOID + `
		AND va.attname='_ldv_version' AND va.atttypid='pg_catalog.uuid'::regtype
		AND va.attnum>0 AND va.attnotnull AND NOT va.attisdropped AND va.attgenerated=''
		AND ` + ownedVersionTriggerSQL("vt") + `)`
}

// Only the reviewed owned opt-in can allow this extra trigger in the
// scalar INSERT/UPDATE configuration. Read-route validation separately
// requires its native column and lifecycle conditions.
func allowedOwnedVersionTriggerSQL(relation, trigger string) string {
	return "(" + ownedVersionTriggerSQL(trigger) + " AND EXISTS(SELECT 1 FROM public.catalog_record_routes vr WHERE vr.relation_name=" + relation + " AND vr.allow_owned_version))"
}

// The caller constructs the FULL scoped address (and authorizes fields)
// before locking any row. A stale token on an inaccessible row is 404,
// not an existence or version oracle. A successful check holds the row
// lock through the unchanged scoped mutation in this transaction.
func requireOwnedVersion(ctx context.Context, tx pgx.Tx, route customRoute, where string, args []any, version *string) error {
	if version == nil {
		return nil
	}
	if !route.versioned {
		return records.ErrVersionUnsupported
	}
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	rows, err := tx.Query(ctx, "SELECT "+customRecordSource+"._ldv_version::text FROM ONLY "+relation+" AS "+customRecordSource+" WHERE "+where+" FOR UPDATE", args...)
	if err != nil {
		return err
	}
	current, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
	if errors.Is(err, pgx.ErrNoRows) {
		return records.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !validCustomGUID(current) {
		return fmt.Errorf("invalid owned record version")
	}
	if current != *version {
		return records.ErrVersionMismatch
	}
	return nil
}
