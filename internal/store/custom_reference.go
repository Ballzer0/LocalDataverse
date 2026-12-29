package store

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomReferenceWriter = (*Store)(nil)

func (s *Store) SetCustomReference(ctx context.Context, p security.Principal, source records.RecordReference, navigation string, ref *records.RecordReference) error {
	if source.EntitySet == "" || !validReferenceIdentity(source) {
		return records.ErrInvalidUpdate
	}
	_, err := s.retryCustomUpdate(ctx, p, source.EntitySet, source.ID, source.Alternate, records.RecordUpdate{
		References: map[string]*records.RecordReference{navigation: ref},
	}, nil)
	return err
}

func validReferenceIdentity(ref records.RecordReference) bool {
	if ref.PriorCreate != 0 {
		return false
	}
	if ref.Alternate == nil {
		return validCustomGUID(ref.ID)
	}
	return ref.ID == "" && len(ref.Alternate) > 0 && len(ref.Alternate) <= records.MaxAlternateKeyFields
}

// Bare null properties may name structural fields or single-valued
// navigations. Resolve only unambiguous catalog navigation names, using the
// same collision/eligibility rules as reads. Ordinary field validation still
// handles non-navigation properties. Do not mutate the caller's maps because
// the transaction can retry with a different catalog snapshot.
func resolveNullReferences(ctx context.Context, tx pgx.Tx, source customRoute, changes records.RecordUpdate) (records.RecordUpdate, error) {
	var nullable []string
	for name, value := range changes.Fields {
		if value.IsNull() {
			nullable = append(nullable, name)
		}
	}
	if len(nullable) == 0 {
		return changes, nil
	}
	rows, err := tx.Query(ctx, lookupMappings+`SELECT navigation FROM candidates
		WHERE source_id=$1::uuid AND navigation=ANY($2::text[]) AND matches=1`, source.tableID, nullable)
	if err != nil {
		return records.RecordUpdate{}, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return records.RecordUpdate{}, err
	}
	if len(names) == 0 {
		return changes, nil
	}
	out := records.RecordUpdate{Fields: maps.Clone(changes.Fields), References: maps.Clone(changes.References)}
	if out.References == nil {
		out.References = make(map[string]*records.RecordReference, len(names))
	}
	for _, name := range names {
		if _, duplicate := out.References[name]; duplicate || len(out.References) >= records.MaxReferenceChanges {
			return records.RecordUpdate{}, records.ErrInvalidUpdate
		}
		delete(out.Fields, name)
		out.References[name] = nil
	}
	return out, nil
}

type preparedReference struct {
	field     customWriteField
	target    customRoute
	alternate *resolvedAlternateKey
}

// Prepare all reference mutations before inspecting any target record.
// The mutation transaction owns the source route and operation authorization.
func prepareCustomReference(ctx context.Context, tx pgx.Tx, p security.Principal, source customRoute, entitySet, navigation, op string, ref *records.RecordReference) (preparedReference, error) {
	var out preparedReference
	if op != "write" && ref == nil {
		return out, records.ErrInvalidUpdate
	}
	if ref != nil && !validReferenceIdentity(*ref) {
		return out, records.ErrInvalidUpdate
	}
	lookup, err := loadLookupRoute(ctx, tx, source.tableID, navigation)
	if err != nil {
		return out, err
	}
	// An unconditional upsert must be allowed on both branches before
	// either source or target existence is checked.
	var operations []string
	switch op {
	case "write":
		operations = []string{"write"}
	case "create":
		operations = []string{"create"}
	case "upsert":
		operations = []string{"create", "write"}
	default:
		return out, records.ErrInvalidUpdate
	}
	if lookup.many || lookup.reverse {
		return out, records.ErrNotFound
	}
	for _, operation := range operations {
		if (operation == "write" && !lookup.writable) || (operation == "create" && !lookup.creatable) {
			return out, records.ErrNotFound
		}
	}
	if ref != nil && ref.EntitySet != lookup.targetSet {
		return out, records.ErrInvalidUpdate
	}
	// Organization-owned routes only. Require independent grants on both
	// ends and both read and mutation grants for secured lookup fields. Check all
	// permission gates before inspecting any record or locking target rows.
	scope := security.Record{OrganizationOwned: true}
	if !security.Can(p, entitySet, "read", scope) ||
		!security.Can(p, entitySet, "append", scope) ||
		!security.Can(p, lookup.targetSet, "appendto", scope) ||
		!security.CanField(p, entitySet, lookup.column, "read", lookup.secured) {
		return out, records.ErrForbidden
	}
	for _, operation := range operations {
		if !security.CanField(p, entitySet, lookup.column, operation, lookup.secured) {
			return out, records.ErrForbidden
		}
	}
	target, err := loadCustomRoute(ctx, tx, p, lookup.targetSet, "read")
	if err != nil {
		return out, err
	}
	if err := validateCustomPrimary(ctx, tx, target); err != nil {
		return out, err
	}
	if lookup.column == source.primary {
		return out, fmt.Errorf("invalid reference lookup key")
	}
	if err := validateReferenceForeignKey(ctx, tx, source, lookup, target); err != nil {
		return out, err
	}
	out = preparedReference{field: customWriteField{column: pgx.Identifier{lookup.column}.Sanitize(), cast: "::uuid"}, target: target}
	if ref != nil {
		if ref.Alternate != nil {
			// Validation only; no target row is inspected until all
			// supplied relationships have passed their permission checks.
			resolved, err := resolveAlternateKey(ctx, tx, p, target, lookup.targetSet, ref.Alternate)
			if err != nil {
				return preparedReference{}, err
			}
			out.alternate = &resolved
		} else {
			out.field.value = records.TextValue(ref.ID)
		}
	}
	return out, nil
}

// Only this step produces a writable lookup assignment. For alternate
// keys, lock the matching row and materialize its GUID in this transaction.
func (r preparedReference) lockTarget(ctx context.Context, tx pgx.Tx) (customWriteField, error) {
	field := r.field
	if r.alternate != nil {
		id, err := lockResolvedAlternateRecord(ctx, tx, r.target, *r.alternate)
		if err != nil {
			return customWriteField{}, err
		}
		field.value = records.TextValue(id)
	} else if id, ok := field.value.Text(); ok {
		// The physical FK also protects against concurrent deletion.
		if err := lockCustomRecordKey(ctx, tx, r.target, id); err != nil {
			return customWriteField{}, err
		}
	}
	return field, nil
}

func lockCustomRecordKey(ctx context.Context, tx pgx.Tx, route customRoute, id string) error {
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	key := pgx.Identifier{route.primary}.Sanitize()
	var exists int
	err := tx.QueryRow(ctx, "SELECT 1 FROM "+relation+" WHERE "+key+"=$1::uuid FOR KEY SHARE", id).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.ErrNotFound
	}
	return err
}

// Relationship metadata alone cannot authorize a write to arbitrary storage.
// Require the catalog column to be a physical UUID foreign key to this exact
// target primary column. Only reviewed migrations can establish this mapping.
// The arguments are trusted SQL expressions (bound parameters or catalog
// aliases), never names or values supplied by an HTTP client.
func referenceForeignKeySQL(sourceRelation, column, targetRelation, targetPrimary string) string {
	return `EXISTS (
		SELECT 1 FROM pg_catalog.pg_constraint fk
		JOIN pg_catalog.pg_class src ON src.oid=fk.conrelid
		JOIN pg_catalog.pg_namespace sn ON sn.oid=src.relnamespace
		JOIN pg_catalog.pg_class dst ON dst.oid=fk.confrelid
		JOIN pg_catalog.pg_namespace dn ON dn.oid=dst.relnamespace
		JOIN pg_catalog.pg_attribute sa ON sa.attrelid=src.oid AND sa.attname=` + column + `
		JOIN pg_catalog.pg_attribute da ON da.attrelid=dst.oid AND da.attname=` + targetPrimary + `
		WHERE sn.nspname='record_data' AND dn.nspname='record_data' AND src.relname=` + sourceRelation + ` AND dst.relname=` + targetRelation + `
		AND ` + isolatedNativeTableSQL("src") + ` AND ` + isolatedNativeTableSQL("dst") + `
		AND fk.contype='f' AND fk.convalidated AND fk.conkey=ARRAY[sa.attnum] AND fk.confkey=ARRAY[da.attnum]
		AND NOT sa.attisdropped AND NOT da.attisdropped AND sa.attgenerated=''
		AND sa.atttypid='pg_catalog.uuid'::regtype AND da.atttypid='pg_catalog.uuid'::regtype
	)`
}

func validateReferenceForeignKey(ctx context.Context, tx pgx.Tx, source customRoute, lookup lookupRoute, target customRoute) error {
	var valid bool
	err := tx.QueryRow(ctx, "SELECT "+referenceForeignKeySQL("$1", "$2", "$3", "$4"), source.relation, lookup.column, target.relation, target.primary).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("reference write requires a validated UUID foreign key")
	}
	return nil
}
