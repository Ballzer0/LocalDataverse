package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// Only the lifecycle and explicitly validated version triggers may run on UPDATE. No generated column,
// inherited/rewrite relation, or incoming mutating FK action can turn
// a scalar write into an implicit relationship or another row's update.
func ownedUpdateConfigurationSQL(relation string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname='record_data' AND c.relname=` + relation + `
		AND ` + isolatedNativeTableSQL("c") + `
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint fk WHERE fk.contype='f' AND fk.confrelid=c.oid AND fk.confupdtype NOT IN ('a','r'))
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute pa WHERE pa.attrelid=c.oid AND pa.attnum>0 AND NOT pa.attisdropped AND pa.attgenerated<>'')
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger tg WHERE tg.tgrelid=c.oid AND NOT tg.tgisinternal
			AND (tg.tgtype & 16)<>0 AND tg.tgname<>'ldv_owned_identity_row' AND NOT ` + allowedOwnedVersionTriggerSQL("c.relname", "tg") + `))`
}

// Require an ordinary writable native field, not a physical FK member
// disguised as scalar metadata. Others use the existing typed validation.
// The caller supplies a trusted relation expression and catalog alias a.
func ownedScalarInputValidSQL(relation string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class physical JOIN pg_catalog.pg_namespace ns ON ns.oid=physical.relnamespace
		JOIN pg_catalog.pg_attribute pa ON pa.attrelid=physical.oid AND pa.attname=a.logical_name
		WHERE ns.nspname='record_data' AND physical.relname=` + relation + `
		AND pa.attnum>0 AND NOT pa.attisdropped AND pa.attgenerated=''
		AND (a.attribute_type<>'String' OR pa.atttypid IN ('pg_catalog.text'::regtype,'pg_catalog.varchar'::regtype))
		AND (a.attribute_type<>'Uniqueidentifier' OR pa.atttypid='pg_catalog.uuid'::regtype)
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint fk WHERE fk.contype='f' AND fk.conrelid=physical.oid AND pa.attnum=ANY(fk.conkey)))`
}

// GUID update-only operations need Write, not Read. Alternate addresses
// additionally require independent key-field and row Read. Both use one
// mutation predicate; no unscoped identity probe occurs before the update.
func updateOwnedScalarRecord(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate, version *string, scalarOnly bool, columns *writeColumnFacts) (string, error) {
	if route.assignUser || route.assignTeam {
		if assignee, present := changes.References["ownerid"]; present {
			return assignOwnedRecord(ctx, tx, p, route, entitySet, id, alternate, changes, assignee, version)
		}
	}
	// Only a separately opted-in ordinary navigation may interpret a
	// lone bare null as a relationship clear. Structural property paths
	// and owner assignment do not enter this normalization.
	if !scalarOnly && !changes.StructuralOnly && len(changes.Fields) == 1 && len(changes.References) == 0 {
		for navigation, value := range changes.Fields {
			if !value.IsNull() {
				break
			}
			lookup, err := loadLookupRoute(ctx, tx, route.tableID, navigation)
			if err == nil && !lookup.many && !lookup.reverse && lookup.ownedReplace {
				changes.Fields = nil
				changes.References = map[string]*records.RecordReference{navigation: nil}
			} else if err != nil && !errors.Is(err, records.ErrNotFound) {
				return "", err
			}
		}
	}
	// Ordinary owned reference changes are independently opted in and
	// are never routed through the scalar Write-share path.
	if len(changes.References) == 1 {
		for navigation, reference := range changes.References {
			lookup, err := loadLookupRoute(ctx, tx, route.tableID, navigation)
			if err == nil && !lookup.many && !lookup.reverse && lookup.ownedWritable {
				return changeOwnedLookup(ctx, tx, p, route, entitySet, id, alternate, changes, lookup, reference, version, nil)
			}
			if err != nil && !errors.Is(err, records.ErrNotFound) {
				return "", err
			}
		}
	}
	if !route.ownedRead || !route.ownedLifecycle || len(changes.Fields) == 0 {
		return "", records.ErrInvalidUpdate
	}
	if version != nil && !route.versioned {
		return "", records.ErrVersionUnsupported
	}
	if (alternate == nil && !validCustomGUID(id)) || (alternate != nil && id != "") ||
		len(changes.References) != 0 || (changes.StructuralOnly && len(changes.Fields) != 1) {
		return "", records.ErrInvalidUpdate
	}
	// Other null inputs remain ordinary scalar fields.
	fields, err := customWriteFieldsWithColumns(ctx, tx, p, route, entitySet, "write", changes.Fields, columns)
	if err != nil {
		return "", err
	}
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	var resolved resolvedAlternateKey
	var args []any
	var where string
	if alternate == nil {
		args = []any{id}
		where = key + "=$1::uuid"
	} else {
		resolved, err = resolveOwnedScalarMutationKey(ctx, tx, p, route, entitySet, alternate)
		if err != nil {
			return "", err
		}
		// The physical address cannot be assigned, even to the same
		// value, through PATCH, PUT or structural DELETE.
		for _, field := range fields {
			if slices.Contains(resolved.columns, field.column) {
				return "", records.ErrInvalidUpdate
			}
		}
		args = append([]any(nil), resolved.args...)
		where = "(" + resolved.predicate + ") AND " + ownedReadPredicate(p, entitySet, route, &args)
	}
	actual, err := updateOwnedFields(ctx, tx, p, route, entitySet, where, args, fields, version)
	if err != nil {
		return "", err
	}
	if alternate != nil {
		// Check only the already-authorized updated row's address, in the
		// same transaction; never use this check to resolve permissions.
		if err := requireAlternateIdentity(ctx, tx, route, resolved, actual); err != nil {
			return "", err
		}
	} else if !strings.EqualFold(actual, id) {
		return "", fmt.Errorf("owned update changed requested identity")
	}
	return actual, nil
}

// The supplied address predicate and arguments must originate from a
// validated GUID or resolved scalar key (with Read scope for the latter).
// Write scope is always applied here, including in upserts.
func updateOwnedFields(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, where string, args []any, fields []customWriteField, version *string) (string, error) {
	key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
	where += " AND " + ownedScalarWritePredicate(p, entitySet, route, &args)
	if err := requireOwnedVersion(ctx, tx, route, where, args, version); err != nil {
		return "", err
	}
	assignments := customFieldAssignments(&args, fields)
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	rows, err := tx.Query(ctx, "UPDATE ONLY "+relation+" AS "+customRecordSource+" SET "+assignments+" WHERE "+where+" RETURNING "+key+"::text", args...)
	if err != nil {
		return "", customCreateError(err)
	}
	actual, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	if err != nil {
		return "", customCreateError(err)
	}
	if !validCustomGUID(actual) {
		return "", fmt.Errorf("owned update returned an invalid identity")
	}
	return actual, nil
}
