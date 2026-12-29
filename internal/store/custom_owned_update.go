package store

import (
	"context"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// Only the lifecycle trigger may run on UPDATE. No generated column,
// inherited/rewrite relation, or incoming mutating FK action can turn
// a scalar write into an implicit relationship or another row's update.
func ownedUpdateConfigurationSQL(relation string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname='record_data' AND c.relname=` + relation + `
		AND ` + isolatedNativeTableSQL("c") + `
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint fk WHERE fk.contype='f' AND fk.confrelid=c.oid AND fk.confupdtype NOT IN ('a','r'))
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute pa WHERE pa.attrelid=c.oid AND pa.attnum>0 AND NOT pa.attisdropped AND pa.attgenerated<>'')
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger tg WHERE tg.tgrelid=c.oid AND NOT tg.tgisinternal
			AND (tg.tgtype & 16)<>0 AND tg.tgname<>'ldv_owned_identity_row'))`
}

// Require an ordinary writable native field, not a physical FK member
// disguised as scalar metadata. Others use the existing typed validation.
// The caller supplies a trusted relation expression and catalog alias a.
func ownedScalarWriteValidSQL(relation string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class physical JOIN pg_catalog.pg_namespace ns ON ns.oid=physical.relnamespace
		JOIN pg_catalog.pg_attribute pa ON pa.attrelid=physical.oid AND pa.attname=a.logical_name
		WHERE ns.nspname='record_data' AND physical.relname=` + relation + `
		AND pa.attnum>0 AND NOT pa.attisdropped AND pa.attgenerated=''
		AND (a.attribute_type<>'String' OR pa.atttypid IN ('pg_catalog.text'::regtype,'pg_catalog.varchar'::regtype))
		AND (a.attribute_type<>'Uniqueidentifier' OR pa.atttypid='pg_catalog.uuid'::regtype)
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint fk WHERE fk.contype='f' AND fk.conrelid=physical.oid AND pa.attnum=ANY(fk.conkey)))`
}

// GUID update-only operations need Write, not Read, and never return row
// values. The same predicate gates the single native mutation and excludes
// invalid ownership or missing tracked incarnations, including admin.
func updateOwnedScalarRecord(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate, version *string) (string, error) {
	if !route.ownedRead || !route.ownedLifecycle || len(changes.Fields) == 0 {
		return "", records.ErrInvalidUpdate
	}
	if alternate != nil {
		return "", records.ErrInvalidAlternateKey
	}
	if version != nil {
		return "", records.ErrVersionUnsupported
	}
	if !validCustomGUID(id) || len(changes.References) != 0 || (changes.StructuralOnly && len(changes.Fields) != 1) {
		return "", records.ErrInvalidUpdate
	}
	// Do not reinterpret null as a relationship clear in this slice.
	fields, err := customWriteFields(ctx, tx, p, route, entitySet, "write", changes.Fields)
	if err != nil {
		return "", err
	}
	args := []any{id}
	assignments := customFieldAssignments(&args, fields)
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	where := key + "=$1::uuid AND " + ownedWritePredicate(p, entitySet, route, &args)
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	tag, err := tx.Exec(ctx, "UPDATE ONLY "+relation+" AS "+customRecordSource+" SET "+assignments+" WHERE "+where, args...)
	if err != nil {
		return "", customCreateError(err)
	}
	switch tag.RowsAffected() {
	case 0:
		return "", records.ErrNotFound
	case 1:
		return id, nil
	default:
		return "", fmt.Errorf("owned update did not affect exactly one row")
	}
}
