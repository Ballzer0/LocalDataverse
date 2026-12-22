package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomReferenceWriter = (*Store)(nil)

func (s *Store) SetCustomReference(ctx context.Context, p security.Principal, entitySet, id, navigation string, ref *records.RecordReference) error {
	if !validCustomGUID(id) || (ref != nil && !validCustomGUID(ref.ID)) {
		return records.ErrInvalidUpdate
	}
	for attempt := 0; ; attempt++ {
		err := s.setCustomReference(ctx, p, entitySet, id, navigation, ref)
		if attempt == 2 || ctx.Err() != nil || !customSerializationFailure(err) {
			return err
		}
	}
}

func (s *Store) setCustomReference(ctx context.Context, p security.Principal, entitySet, id, navigation string, ref *records.RecordReference) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	source, err := loadCustomRoute(ctx, tx, p, entitySet, "write")
	if err != nil {
		return err
	}
	lookup, err := loadLookupRoute(ctx, tx, source.tableID, navigation)
	if err != nil {
		return err
	}
	if lookup.reverse || !lookup.writable {
		return records.ErrNotFound
	}
	if ref != nil && ref.EntitySet != lookup.targetSet {
		return records.ErrInvalidUpdate
	}
	// Organization-owned routes only. Require independent grants on both
	// ends and both read/write grants for secured lookup fields. Check all
	// permission gates before inspecting any record or locking target rows.
	scope := security.Record{OrganizationOwned: true}
	if !security.Can(p, entitySet, "read", scope) ||
		!security.Can(p, entitySet, "append", scope) ||
		!security.Can(p, lookup.targetSet, "appendto", scope) ||
		!security.CanField(p, entitySet, lookup.column, "read", lookup.secured) ||
		!security.CanField(p, entitySet, lookup.column, "write", lookup.secured) {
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
	if lookup.column == source.primary {
		return fmt.Errorf("invalid reference lookup key")
	}
	if err := validateReferenceForeignKey(ctx, tx, source, lookup, target); err != nil {
		return err
	}
	var value *string
	if ref != nil {
		// Lock only the authorized target's primary key until commit.
		// The physical FK additionally protects consistency against other writers.
		relation := pgx.Identifier{"record_data", target.relation}.Sanitize()
		key := pgx.Identifier{target.primary}.Sanitize()
		var exists int
		err := tx.QueryRow(ctx, "SELECT 1 FROM "+relation+" WHERE "+key+"=$1::uuid FOR KEY SHARE", ref.ID).Scan(&exists)
		if errors.Is(err, pgx.ErrNoRows) {
			return records.ErrNotFound
		}
		if err != nil {
			return err
		}
		value = &ref.ID
	}
	fields := []customWriteField{{column: pgx.Identifier{lookup.column}.Sanitize(), cast: "::uuid", value: value}}
	if err := updateCustomFields(ctx, tx, source, id, fields); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Relationship metadata alone cannot authorize a write to arbitrary storage.
// Require the catalog column to be a physical UUID foreign key to this exact
// target primary column. Only reviewed migrations can establish this mapping.
func validateReferenceForeignKey(ctx context.Context, tx pgx.Tx, source customRoute, lookup lookupRoute, target customRoute) error {
	var valid bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_catalog.pg_constraint fk
		JOIN pg_catalog.pg_class src ON src.oid=fk.conrelid
		JOIN pg_catalog.pg_namespace sn ON sn.oid=src.relnamespace
		JOIN pg_catalog.pg_class dst ON dst.oid=fk.confrelid
		JOIN pg_catalog.pg_namespace dn ON dn.oid=dst.relnamespace
		JOIN pg_catalog.pg_attribute sa ON sa.attrelid=src.oid AND sa.attname=$2
		JOIN pg_catalog.pg_attribute da ON da.attrelid=dst.oid AND da.attname=$4
		WHERE sn.nspname='record_data' AND dn.nspname='record_data' AND src.relname=$1 AND dst.relname=$3
		AND fk.contype='f' AND fk.convalidated AND fk.conkey=ARRAY[sa.attnum] AND fk.confkey=ARRAY[da.attnum]
		AND NOT sa.attisdropped AND NOT da.attisdropped AND sa.attgenerated=''
		AND sa.atttypid='pg_catalog.uuid'::regtype AND da.atttypid='pg_catalog.uuid'::regtype
	)`, source.relation, lookup.column, target.relation, target.primary).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("reference write requires a validated UUID foreign key")
	}
	return nil
}
