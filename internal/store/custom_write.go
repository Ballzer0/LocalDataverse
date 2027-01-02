package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/doublenum"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/Ballzer0/LocalDataverse/internal/temporal"
)

var _ records.CustomUpdater = (*Store)(nil)

func (s *Store) UpdateCustomRecord(ctx context.Context, p security.Principal, entitySet, id string, changes records.RecordUpdate, version *string) error {
	_, err := s.retryCustomUpdate(ctx, p, entitySet, id, nil, changes, version)
	return err
}

func (s *Store) UpdateCustomRecordByAlternateKey(ctx context.Context, p security.Principal, entitySet string, key records.AlternateKey, changes records.RecordUpdate, version *string) (string, error) {
	if len(key) == 0 {
		return "", records.ErrInvalidAlternateKey
	}
	return s.retryCustomUpdate(ctx, p, entitySet, "", key, changes, version)
}

func (s *Store) retryCustomUpdate(ctx context.Context, p security.Principal, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate, version *string) (string, error) {
	for attempt := 0; ; attempt++ {
		key, err := s.updateCustomRecord(ctx, p, entitySet, id, alternate, changes, version)
		if attempt == 2 || ctx.Err() != nil || !customSerializationFailure(err) {
			return key, err
		}
	}
}

func (s *Store) updateCustomRecord(ctx context.Context, p security.Principal, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate, version *string) (string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	key, err := updateCustomRecordInTx(ctx, tx, p, entitySet, id, alternate, changes, version)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return key, nil
}

func updateCustomRecordInTx(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate, version *string) (string, error) {
	if id == "" && alternate == nil {
		return "", records.ErrNotFound
	}
	if (alternate == nil && !validCustomGUID(id)) || len(changes.References) > records.MaxReferenceChanges || len(changes.Fields)+len(changes.References) == 0 {
		return "", records.ErrInvalidUpdate
	}
	route, err := loadCustomRouteMode(ctx, tx, p, entitySet, "write", true)
	if err != nil {
		return "", err
	}
	if err := validateCustomPrimary(ctx, tx, route); err != nil {
		return "", err
	}
	return updateCustomRecordOnRoute(ctx, tx, p, route, entitySet, id, alternate, changes, version, false, nil)
}

// The single-record and bulk paths use the same authorized native update.
// Bulk supplies a route validated once in this transaction and restricts
// inputs to scalar fields; it cannot turn a null into a relationship clear.
func updateCustomRecordOnRoute(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate, version *string, scalarOnly bool, columns *writeColumnFacts) (string, error) {
	if columns != nil && !scalarOnly {
		return "", records.ErrInvalidUpdate
	}
	if scalarOnly && (len(changes.References) != 0 || len(changes.Fields) == 0 || !validCustomGUID(id) || alternate != nil) {
		return "", records.ErrInvalidUpdate
	}
	if route.ownedRead {
		return updateOwnedScalarRecord(ctx, tx, p, route, entitySet, id, alternate, changes, version, scalarOnly, columns)
	}
	var err error
	if changes.StructuralOnly {
		if len(changes.Fields) != 1 || len(changes.References) != 0 {
			return "", records.ErrInvalidUpdate
		}
		// A property DELETE must not reinterpret a bare null as a
		// navigation clear; only the scalar column path is permitted.
	} else if !scalarOnly {
		changes, err = resolveNullReferences(ctx, tx, route, changes)
		if err != nil {
			return "", err
		}
	}
	fields, err := customWriteFieldsWithColumns(ctx, tx, p, route, entitySet, "write", changes.Fields, columns)
	if err != nil {
		return "", err
	}
	references, err := prepareCustomReferences(ctx, tx, p, route, entitySet, "write", fields, changes)
	if err != nil {
		return "", err
	}
	var resolved resolvedAlternateKey
	if alternate != nil {
		resolved, err = resolveExistingMutationKey(ctx, tx, p, route, entitySet, alternate, version)
		if err != nil {
			return "", err
		}
		// Compare physical columns, not URL or navigation names: a bind,
		// a null navigation clear and a structural update must all preserve
		// every member of the exact addressing key. Do this before row locks.
		for _, field := range fields {
			if slices.Contains(resolved.columns, field.column) {
				return "", records.ErrInvalidUpdate
			}
		}
		for _, ref := range references {
			if slices.Contains(resolved.columns, ref.field.column) {
				return "", records.ErrInvalidUpdate
			}
		}
		id, err = lockResolvedAlternateRecord(ctx, tx, route, resolved)
		if err != nil {
			return "", err
		}
	}
	if err := requireCustomVersion(ctx, tx, route, id, version); err != nil {
		return "", err
	}
	referenceFields, err := lockReferenceFields(ctx, tx, references)
	if err != nil {
		return "", err
	}
	fields = append(fields, referenceFields...)
	if err := updateCustomFields(ctx, tx, route, id, fields); err != nil {
		return "", err
	}
	if alternate != nil {
		if err := requireAlternateIdentity(ctx, tx, route, resolved, id); err != nil {
			return "", err
		}
	}
	return id, nil
}

func prepareCustomReferences(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, op string, fields []customWriteField, changes records.RecordUpdate) ([]preparedReference, error) {
	if len(changes.References) > records.MaxReferenceChanges {
		return nil, records.ErrInvalidUpdate
	}
	// Resolve all lookup permissions and catalog mappings before reading a
	// target or the source version. Combine scalar and lookup assignments
	// in one SQL mutation; any failed grant or target aborts every change.
	columns := make(map[string]bool, len(fields)+len(changes.References))
	for _, field := range fields {
		columns[field.column] = true
	}
	references := make([]preparedReference, 0, len(changes.References))
	for _, nav := range slices.Sorted(maps.Keys(changes.References)) {
		ref, err := prepareCustomReference(ctx, tx, p, route, entitySet, nav, op, changes.References[nav])
		if err != nil {
			return nil, err
		}
		if columns[ref.field.column] {
			return nil, records.ErrInvalidUpdate
		}
		columns[ref.field.column] = true
		references = append(references, ref)
	}
	return references, nil
}

func lockReferenceFields(ctx context.Context, tx pgx.Tx, references []preparedReference) ([]customWriteField, error) {
	fields := make([]customWriteField, 0, len(references))
	for _, ref := range references {
		field, err := ref.lockTarget(ctx, tx)
		if err != nil {
			return nil, err
		}
		fields = append(fields, field)
	}
	return fields, nil
}

func customFieldAssignments(args *[]any, fields []customWriteField) string {
	assignments := make([]string, 0, len(fields))
	for _, f := range fields {
		*args = append(*args, f.parameter())
		assignments = append(assignments, f.column+fmt.Sprintf("=$%d", len(*args))+f.cast)
	}
	return strings.Join(assignments, ",")
}

func updateCustomFields(ctx context.Context, tx pgx.Tx, route customRoute, id string, fields []customWriteField) error {
	args := []any{id}
	assignments := customFieldAssignments(&args, fields)
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	column := pgx.Identifier{route.primary}.Sanitize()
	tag, err := tx.Exec(ctx, "UPDATE "+relation+" SET "+assignments+" WHERE "+column+"=$1::uuid", args...)
	if err != nil {
		return customCreateError(err)
	}

	switch tag.RowsAffected() {
	case 0:
		return records.ErrNotFound
	case 1:
		return nil
	default:
		return fmt.Errorf("custom record update did not affect exactly one row")
	}
}

func validateCustomPrimary(ctx context.Context, tx pgx.Tx, route customRoute) error {
	var key customColumn
	err := tx.QueryRow(ctx, `SELECT logical_name,attribute_type,is_secured,is_primary_id FROM catalog_attributes
		WHERE table_id=$1::uuid AND logical_name=$2`, route.tableID, route.primary).
		Scan(&key.name, &key.kind, &key.secured, &key.primary)
	if err != nil {
		return err
	}
	if !key.validPrimary() {
		return fmt.Errorf("invalid custom record primary key")
	}

	return nil

}

type customWriteField struct {
	column, cast string
	value        records.Scalar
	multiSelect  []int32 // validated native array; nil binds SQL NULL
}

func (f customWriteField) parameter() any {
	if f.cast == "::integer[]" {
		return f.multiSelect
	}
	if d, ok := f.value.Value().(decimal.Value); ok {
		return d.String()
	}
	return f.value.Value()
}

// Both write paths allow only explicitly enabled catalog fields and enforce
// the matching field privilege before assembling SQL from catalog identifiers.
// Writable-column facts are loaded from the migration catalog and physical
// relation in the current transaction. Never cache these across attempts,
// requests, operations, or principals.
type writableColumn struct {
	customColumn
	maxLength                       *int
	minValue, maxValue              *int32
	bigMin, bigMax                  *int64
	decimalMin, decimalMax          *string
	decimalPrecision, physicalScale *int32
	doubleMin, doubleMax            *float64
	doublePrecision                 *int32
	physicalTypeMatches             bool
	temporalMin, temporalMax        *time.Time
	temporalPrecision               *int32
	choiceID                        *string
}

// Bind the facts to the exact validated route and operation. The only
// retained instance belongs to the stack of one UpdateMultiple attempt.
type writeColumnFacts struct {
	route     customRoute
	operation string
	columns   map[string]writableColumn
}

func loadCustomWriteColumns(ctx context.Context, tx pgx.Tx, route customRoute, op string, fields []string) (*writeColumnFacts, error) {
	rows, err := tx.Query(ctx, `SELECT a.logical_name,CASE WHEN a.allow_multiselect_read THEN 'MultiSelect' WHEN a.attribute_type='DateTime' THEN COALESCE(a.datetime_behavior,'DateTime') ELSE a.attribute_type END,a.is_secured,a.is_primary_id,a.string_max_length,a.integer_min_value,a.integer_max_value,a.bigint_min_value,a.bigint_max_value,a.decimal_min_value::text,a.decimal_max_value::text,a.decimal_precision,a.double_min_value,a.double_max_value,a.double_precision,
		CASE WHEN a.attribute_type='Decimal' THEN (
			SELECT c.numeric_scale FROM information_schema.columns c JOIN catalog_record_routes r ON r.table_id=a.table_id
			WHERE c.table_schema='record_data' AND c.table_name=r.relation_name AND c.column_name=a.logical_name
		) END,
        a.datetime_min_supported_value,a.datetime_max_supported_value,
        CASE WHEN a.attribute_type='DateTime' AND a.datetime_behavior IN ('UserLocal','TimeZoneIndependent') THEN (
            SELECT c.datetime_precision FROM information_schema.columns c JOIN catalog_record_routes r ON r.table_id=a.table_id
            WHERE c.table_schema='record_data' AND c.table_name=r.relation_name AND c.column_name=a.logical_name
        ) END,CASE WHEN a.allow_multiselect_read THEN `+multiSelectReadValidSQL+` ELSE `+scalarPhysicalColumnSQL+` END, `+choiceDefinitionSQL+`::text
        FROM catalog_attributes a WHERE a.table_id=$1::uuid AND a.logical_name=ANY($2::text[])
 AND (($3='write' AND allow_custom_update) OR ($3='create' AND allow_custom_create))
 AND (NOT $4::boolean OR `+ownedScalarInputValidSQL("$5")+`)`, route.tableID, fields, op, route.ownedRead, route.relation)
	if err != nil {
		return nil, err
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c writableColumn, e error) {
		e = row.Scan(&c.name, &c.kind, &c.secured, &c.primary, &c.maxLength, &c.minValue, &c.maxValue, &c.bigMin, &c.bigMax, &c.decimalMin, &c.decimalMax, &c.decimalPrecision, &c.doubleMin, &c.doubleMax, &c.doublePrecision, &c.physicalScale, &c.temporalMin, &c.temporalMax, &c.temporalPrecision, &c.physicalTypeMatches, &c.choiceID)
		return
	})
	if err != nil {
		return nil, err
	}
	byName := make(map[string]writableColumn, len(columns))
	for _, c := range columns {
		byName[c.name] = c
	}
	return &writeColumnFacts{route: route, operation: op, columns: byName}, nil
}

func customWriteFields(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, op string, changes map[string]records.Scalar) ([]customWriteField, error) {
	return customWriteFieldsWithColumns(ctx, tx, p, route, entitySet, op, changes, nil)
}

// Both singleton and bulk use the same field authorization and value
// validation. The optional facts are from this exact route, operation and
// transaction, never pre-authorized values. Each target still checks its
// own fields, types, option membership and native write policy.
func customWriteFieldsWithColumns(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, op string, changes map[string]records.Scalar, facts *writeColumnFacts) ([]customWriteField, error) {
	fields := slices.Sorted(maps.Keys(changes))
	if facts == nil {
		var err error
		facts, err = loadCustomWriteColumns(ctx, tx, route, op, fields)
		if err != nil {
			return nil, err
		}
	}
	if facts.route != route || facts.operation != op {
		return nil, records.ErrInvalidUpdate
	}
	out := make([]customWriteField, 0, len(changes))
	for _, field := range fields {
		c, ok := facts.columns[field]
		if !ok || c.primary || c.name == route.primary || !supportedCustomColumn(c.customColumn) {
			return nil, records.ErrInvalidUpdate
		}
		if !security.CanField(p, entitySet, c.name, op, c.secured) {
			return nil, records.ErrForbidden
		}
		value := changes[field]
		cast := "::text"
		var multiSelect []int32
		text, isText := value.Text()
		switch c.kind {
		case "MultiSelect":
			if !c.physicalTypeMatches || c.choiceID == nil {
				return nil, fmt.Errorf("invalid enabled multi-select record mapping")
			}
			if !value.IsNull() {
				if !isText {
					return nil, records.ErrInvalidUpdate
				}
				var valid bool
				multiSelect, valid = parseMultiSelectWrite(text)
				if !valid {
					return nil, records.ErrInvalidUpdate
				}
				if err := requireChoiceOptions(ctx, tx, *c.choiceID, multiSelect); err != nil {
					return nil, err
				}
			}
			cast = "::integer[]"
		case temporal.DateOnly, temporal.UserLocal, temporal.TimeZoneIndependent:
			if !c.physicalTypeMatches || (c.kind != temporal.DateOnly && (c.temporalPrecision == nil || *c.temporalPrecision < 0 || *c.temporalPrecision > 6)) {
				return nil, fmt.Errorf("custom DateTime attribute does not match its physical PostgreSQL type or precision")
			}
			if !value.IsNull() {
				if !isText {
					return nil, records.ErrInvalidUpdate
				}
				parameter, ok := temporal.WriteParameter(c.kind, text, c.temporalPrecision, c.temporalMin, c.temporalMax)
				if !ok {
					return nil, records.ErrInvalidUpdate
				}
				value = records.TextValue(parameter)
			}
			switch c.kind {
			case temporal.DateOnly:
				cast = "::text::date"
			case temporal.UserLocal:
				cast = "::text::timestamptz"
			case temporal.TimeZoneIndependent:
				cast = "::text::timestamp"
			}
		case "Double":
			if !c.physicalTypeMatches {
				return nil, fmt.Errorf("custom Double attribute does not match its physical PostgreSQL type")
			}
			if !value.IsNull() {
				raw, valid := value.DoubleNumericText()
				if !valid {
					return nil, records.ErrInvalidUpdate
				}
				n, ok := doublenum.ParseWrite(raw, c.doublePrecision, c.doubleMin, c.doubleMax)
				if !ok {
					return nil, records.ErrInvalidUpdate
				}
				value = records.DoubleValue(n)
			}
			cast = "::double precision"
		case "Decimal":
			if !c.physicalTypeMatches {
				return nil, fmt.Errorf("custom Decimal attribute does not match its physical PostgreSQL type")
			}
			if !value.IsNull() {
				d, ok := value.Decimal()
				if !ok || !d.FitsDataverse() ||
					(c.decimalPrecision != nil && d.Scale() > int(*c.decimalPrecision)) ||
					(c.physicalScale != nil && d.Scale() > int(*c.physicalScale)) {
					return nil, records.ErrInvalidUpdate
				}
				lo, err := nullableDecimal(c.decimalMin)
				if err != nil {
					return nil, err
				}
				hi, err := nullableDecimal(c.decimalMax)
				if err != nil {
					return nil, err
				}
				if (lo != nil && d.Compare(*lo) < 0) || (hi != nil && d.Compare(*hi) > 0) {
					return nil, records.ErrInvalidUpdate
				}
				value = records.DecimalValue(d)
			}
			cast = "::text::numeric"
		case "BigInt":
			if !c.physicalTypeMatches {
				return nil, fmt.Errorf("custom BigInt attribute does not match its physical PostgreSQL type")
			}
			n, isBigInt := value.BigInt()
			if !value.IsNull() {
				if !isBigInt || (c.bigMin != nil && n < *c.bigMin) || (c.bigMax != nil && n > *c.bigMax) {
					return nil, records.ErrInvalidUpdate
				}
				// Bind an int64 even when the body fits in Int32.
				value = records.BigIntValue(n)
			}
			cast = "::bigint"
		case "Integer", "Picklist":
			if !c.physicalTypeMatches {
				return nil, fmt.Errorf("custom scalar attribute does not match its physical PostgreSQL type")
			}
			integer, isInteger := value.Integer()
			if !value.IsNull() && !isInteger {
				return nil, records.ErrInvalidUpdate
			}
			if c.kind == "Integer" && isInteger &&
				((c.minValue != nil && integer < *c.minValue) || (c.maxValue != nil && integer > *c.maxValue)) {
				return nil, records.ErrInvalidUpdate
			}
			if c.kind == "Picklist" {
				if c.choiceID == nil {
					return nil, fmt.Errorf("custom Picklist attribute lacks a local or global choice definition")
				}
				if !value.IsNull() {
					if err := requireChoiceOption(ctx, tx, *c.choiceID, integer); err != nil {
						return nil, err
					}
				}
			}
			cast = "::integer"
		case "Boolean":
			if !c.physicalTypeMatches {
				return nil, fmt.Errorf("custom scalar attribute does not match its physical PostgreSQL type")
			}
			if _, isBoolean := value.Boolean(); !value.IsNull() && !isBoolean {
				return nil, records.ErrInvalidUpdate
			}
			cast = "::boolean"
		case "Uniqueidentifier":
			cast = "::uuid"
			if !value.IsNull() && (!isText || !validCustomGUID(text)) {
				return nil, records.ErrInvalidUpdate
			}
		case "String", "Memo":
			if c.kind == "Memo" && !c.physicalTypeMatches {
				return nil, fmt.Errorf("custom Memo attribute does not match its physical PostgreSQL type")
			}
			if !value.IsNull() && (!isText || !utf8.ValidString(text) || strings.ContainsRune(text, 0) ||
				(c.maxLength != nil && utf8.RuneCountInString(text) > *c.maxLength)) {
				return nil, records.ErrInvalidUpdate
			}
		default:
			return nil, records.ErrInvalidUpdate
		}
		out = append(out, customWriteField{column: pgx.Identifier{c.name}.Sanitize(), cast: cast, value: value, multiSelect: multiSelect})
	}
	return out, nil
}

func validCustomGUID(v string) bool {
	var uuid pgtype.UUID
	return len(v) == 36 && v[8] == '-' && v[13] == '-' && v[18] == '-' && v[23] == '-' && uuid.Scan(v) == nil
}

func customWriteError(err error) error {

	if err != nil {
		var dbErr *pgconn.PgError
		if errors.As(err, &dbErr) {
			switch dbErr.Code {
			case "23502", "23514", "22001", "22003":
				return records.ErrInvalidUpdate
			}
		}
		return err
	}
	return nil
}

var (
	_ records.CustomCreator            = (*Store)(nil)
	_ records.CustomConditionalCreator = (*Store)(nil)
	_ records.CustomUpserter           = (*Store)(nil)
)

func (s *Store) CreateCustomRecord(ctx context.Context, p security.Principal, entitySet string, changes records.RecordUpdate) (string, error) {
	return s.retryCustomInsert(ctx, p, entitySet, "", nil, changes)
}

func (s *Store) CreateCustomRecordIfAbsent(ctx context.Context, p security.Principal, entitySet, key string, changes records.RecordUpdate) (string, error) {
	if !validCustomGUID(key) {
		return "", records.ErrInvalidUpdate
	}
	return s.retryCustomInsert(ctx, p, entitySet, key, nil, changes)
}

func (s *Store) CreateCustomRecordByAlternateKeyIfAbsent(ctx context.Context, p security.Principal, entitySet string, key records.AlternateKey, changes records.RecordUpdate) (string, error) {
	if len(key) == 0 || len(key) > records.MaxAlternateKeyFields {
		return "", records.ErrInvalidAlternateKey
	}
	return s.retryCustomInsert(ctx, p, entitySet, "", key, changes)
}

func (s *Store) retryCustomInsert(ctx context.Context, p security.Principal, entitySet, key string, alternate records.AlternateKey, changes records.RecordUpdate) (string, error) {
	// A concurrent INSERT can invalidate a repeatable-read snapshot. Retry
	// the whole transaction so the route and field checks run again too.
	for attempt := 0; ; attempt++ {
		id, err := s.insertCustomRecord(ctx, p, entitySet, key, alternate, changes)
		// An overlapping unique constraint can win the race before the
		// chosen ON CONFLICT arbiter. Recheck the requested GUID or alias from a
		// fresh authorized snapshot; unrelated conflicts still return 409.
		retry := customSerializationFailure(err) || ((key != "" || alternate != nil) && errors.Is(err, records.ErrCreateConflict))
		if attempt == 2 || ctx.Err() != nil || !retry {
			return id, err
		}
	}
}

func customSerializationFailure(err error) bool {
	var dbErr *pgconn.PgError
	return errors.As(err, &dbErr) && dbErr.Code == "40001"
}

func (s *Store) UpsertCustomRecord(ctx context.Context, p security.Principal, entitySet, id string, changes records.RecordUpdate) (string, error) {
	if !validCustomGUID(id) {
		return "", records.ErrInvalidUpdate
	}
	return s.retryCustomUpsert(ctx, p, entitySet, strings.ToLower(id), nil, changes)
}

func (s *Store) UpsertCustomRecordByAlternateKey(ctx context.Context, p security.Principal, entitySet string, key records.AlternateKey, changes records.RecordUpdate) (string, error) {
	if len(key) == 0 || len(key) > records.MaxAlternateKeyFields {
		return "", records.ErrInvalidAlternateKey
	}
	return s.retryCustomUpsert(ctx, p, entitySet, "", key, changes)
}

func (s *Store) retryCustomUpsert(ctx context.Context, p security.Principal, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate) (string, error) {
	for attempt := 0; ; attempt++ {
		key, err := s.upsertCustomRecord(ctx, p, entitySet, id, alternate, changes)
		retry, overlapping := customUpsertRetry(err)
		if !retry {
			return key, err
		}
		if attempt == 2 || ctx.Err() != nil {
			if overlapping {
				return "", err
			}
			return "", fmt.Errorf("custom upsert contention: retry budget exhausted")
		}
	}
}

// A concurrent insert can conflict at the primary or alternate-key
// arbiter, or at an overlapping unique constraint. Both standalone and
// grouped writes retry only the complete authorized transaction.
func customUpsertRetry(err error) (retry, overlapping bool) {
	overlapping = errors.Is(err, records.ErrCreateConflict)
	return customSerializationFailure(err) || errors.Is(err, records.ErrRecordExists) || overlapping, overlapping
}

func (s *Store) upsertCustomRecord(ctx context.Context, p security.Principal, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate) (string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	key, err := upsertCustomRecordInTx(ctx, tx, p, entitySet, id, alternate, changes)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", customCreateError(err)
	}
	return key, nil
}

func upsertCustomRecordInTx(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet, id string, alternate records.AlternateKey, changes records.RecordUpdate) (string, error) {
	if changes.StructuralOnly || len(changes.Fields)+len(changes.References) == 0 || len(changes.References) > records.MaxReferenceChanges {
		return "", records.ErrInvalidUpdate
	}
	// Require both migration opt-ins and grants before probing existence.
	route, err := loadCustomRouteMode(ctx, tx, p, entitySet, "create", true)
	if err != nil {
		return "", err
	}
	writeRoute, err := loadCustomRouteMode(ctx, tx, p, entitySet, "write", true)
	if err != nil {
		return "", err
	}
	if route != writeRoute {
		return "", fmt.Errorf("inconsistent custom record route")
	}
	if err := validateCustomPrimary(ctx, tx, route); err != nil {
		return "", err
	}
	if route.ownedRead {
		return upsertOwnedScalarRecord(ctx, tx, p, route, entitySet, id, alternate, changes)
	}
	createInputs := changes
	updateValues := changes.Fields
	var resolved resolvedAlternateKey
	if alternate != nil {
		if !security.Can(p, entitySet, "read", security.Record{OrganizationOwned: true}) {
			return "", records.ErrForbidden
		}
		resolved, err = resolveAlternateKey(ctx, tx, p, route, entitySet, alternate)
		if err != nil {
			return "", err
		}
		createInputs, err = alternateCreateInputs(ctx, tx, route, changes, resolved)
		if err != nil {
			return "", err
		}
		updateValues = maps.Clone(changes.Fields)
		for name := range resolved.values {
			delete(updateValues, name)
		}
		if len(updateValues)+len(changes.References) == 0 {
			return "", records.ErrInvalidUpdate
		}
	}
	createFields, err := customWriteFields(ctx, tx, p, route, entitySet, "create", createInputs.Fields)
	if err != nil {
		return "", err
	}
	updateFields, err := customWriteFields(ctx, tx, p, route, entitySet, "write", updateValues)
	if err != nil {
		return "", err
	}
	// The body fields require both grants. URL members are immutable
	// addressing inputs on update, but require create grants on insert.
	references, err := prepareCustomReferences(ctx, tx, p, route, entitySet, "upsert", createFields, changes)
	if err != nil {
		return "", err
	}
	// Explicit bindings are mutation inputs on BOTH branches. The URL's
	// implicit bindings require create authorization only and must never
	// enter the update assignments. Validate both sets before any row lock.
	for _, ref := range references {
		if slices.Contains(resolved.columns, ref.field.column) {
			return "", records.ErrInvalidUpdate
		}
	}
	implicit := records.RecordUpdate{References: make(map[string]*records.RecordReference)}
	for nav, ref := range createInputs.References {
		if _, explicit := changes.References[nav]; !explicit {
			implicit.References[nav] = ref
		}
	}
	keyReferences, err := prepareCustomReferences(ctx, tx, p, route, entitySet, "create", createFields, implicit)
	if err != nil {
		return "", err
	}
	for _, ref := range keyReferences {
		if !slices.Contains(resolved.columns, ref.field.column) {
			return "", fmt.Errorf("implicit reference is not an addressing member")
		}
	}
	referenceFields, err := lockReferenceFields(ctx, tx, references)
	if err != nil {
		return "", err
	}
	keyFields, err := lockReferenceFields(ctx, tx, keyReferences)
	if err != nil {
		return "", err
	}
	createFields = append(createFields, referenceFields...)
	createFields = append(createFields, keyFields...)
	updateFields = append(updateFields, referenceFields...)

	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	column := pgx.Identifier{route.primary}.Sanitize()
	var exists bool
	suppliedID := &id
	conflictColumns := []string{column}
	if alternate != nil {
		id, err = lockResolvedAlternateRecord(ctx, tx, route, resolved)
		if err != nil && !errors.Is(err, records.ErrNotFound) {
			return "", err
		}
		exists = err == nil
		suppliedID = nil
		conflictColumns = resolved.columns
	} else if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM "+relation+" WHERE "+column+"=$1::uuid)", id).Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		if err := updateCustomFields(ctx, tx, route, id, updateFields); err != nil {
			return "", err
		}
	} else {
		// A real INSERT avoids forcing insert defaults and constraints onto
		// an existing row. Alternate-key inserts generate their primary ID.
		created, err := insertCustomFields(ctx, tx, route, suppliedID, conflictColumns, createFields)
		if err != nil {
			return "", err
		}
		if alternate == nil && created != id {
			return "", fmt.Errorf("upsert changed the requested primary key")
		}
		id = created
	}
	if alternate != nil {
		if err := requireAlternateIdentity(ctx, tx, route, resolved, id); err != nil {
			return "", err
		}
	}
	return id, nil
}

func (s *Store) insertCustomRecord(ctx context.Context, p security.Principal, entitySet, urlKey string, alternate records.AlternateKey, changes records.RecordUpdate) (string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	created, err := insertCustomRecordInTx(ctx, tx, p, entitySet, urlKey, alternate, changes)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", customCreateError(err)
	}
	return created, nil
}

func insertCustomRecordInTx(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet, urlKey string, alternate records.AlternateKey, changes records.RecordUpdate) (string, error) {
	if changes.StructuralOnly {
		return "", records.ErrInvalidUpdate
	}
	values := changes.Fields
	route, err := loadCustomRouteMode(ctx, tx, p, entitySet, "create", true)
	if err != nil {
		return "", err
	}
	if err := validateCustomPrimary(ctx, tx, route); err != nil {
		return "", err
	}
	// The validated, unsecured primary key is an identity input on POST,
	// never an ordinary writable field. Leave the caller's map untouched.
	var suppliedID *string
	if primaryValue, explicitID := values[route.primary]; explicitID {
		id, isText := primaryValue.Text()
		if urlKey != "" || alternate != nil || !isText || !validCustomGUID(id) {
			return "", records.ErrInvalidUpdate
		}
		suppliedID = &id
		values = maps.Clone(values)
		delete(values, route.primary)
	}
	if route.ownedRead {
		return insertOwnedScalarRecord(ctx, tx, p, route, entitySet, suppliedID, urlKey, alternate, values, changes.References)
	}
	var conflictColumns []string
	var resolved resolvedAlternateKey
	if urlKey != "" {
		suppliedID = &urlKey
		conflictColumns = []string{pgx.Identifier{route.primary}.Sanitize()}
	}
	if alternate != nil {
		// The URL members are real create inputs, not implicit grants.
		// Reject conflicting body values so a created row matches its URL.
		if !security.Can(p, entitySet, "read", security.Record{OrganizationOwned: true}) {
			return "", records.ErrForbidden
		}
		resolved, err = resolveAlternateKey(ctx, tx, p, route, entitySet, alternate)
		if err != nil {
			return "", err
		}
		changes.Fields = values
		changes, err = alternateCreateInputs(ctx, tx, route, changes, resolved)
		if err != nil {
			return "", err
		}
		values = changes.Fields
	}
	fields, err := customWriteFields(ctx, tx, p, route, entitySet, "create", values)
	if err != nil {
		return "", err
	}
	references, err := prepareCustomReferences(ctx, tx, p, route, entitySet, "create", fields, changes)
	if err != nil {
		return "", err
	}
	referenceFields, err := lockReferenceFields(ctx, tx, references)
	if err != nil {
		return "", err
	}
	fields = append(fields, referenceFields...)
	if alternate != nil {
		// Authorize all fields and references before probing existence.
		if _, err = lockResolvedAlternateRecord(ctx, tx, route, resolved); err == nil {
			return "", records.ErrRecordExists
		} else if !errors.Is(err, records.ErrNotFound) {
			return "", err
		}
		conflictColumns = resolved.columns
	}
	created, err := insertCustomFields(ctx, tx, route, suppliedID, conflictColumns, fields)
	if err != nil {
		return "", err
	}
	if alternate != nil {
		if err := requireAlternateIdentity(ctx, tx, route, resolved, created); err != nil {
			return "", err
		}
	}
	return created, nil
}

// insertCustomFields is shared by POST, create-only PATCH and upsert.
// An explicit conditional insert never updates the conflicting row.
func insertCustomFields(ctx context.Context, tx pgx.Tx, route customRoute, suppliedID *string, conflictColumns []string, fields []customWriteField) (string, error) {
	key := pgx.Identifier{route.primary}.Sanitize()
	columns, params := []string{key}, []string{"gen_random_uuid()"}
	args := make([]any, 0, len(fields)+1)
	if suppliedID != nil {
		args = append(args, *suppliedID)
		params[0] = "$1::uuid"
	}
	for _, f := range fields {
		columns = append(columns, f.column)
		args = append(args, f.parameter())
		params = append(params, fmt.Sprintf("$%d", len(args))+f.cast)
	}
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	query := "INSERT INTO " + relation + " (" + strings.Join(columns, ",") + ") VALUES (" + strings.Join(params, ",") + ")"
	if len(conflictColumns) > 0 {
		query += " ON CONFLICT (" + strings.Join(conflictColumns, ",") + ") DO NOTHING"
	}
	query += " RETURNING " + key + "::text"
	var id string
	if err := tx.QueryRow(ctx, query, args...).Scan(&id); err != nil {
		if len(conflictColumns) > 0 && errors.Is(err, pgx.ErrNoRows) {
			return "", records.ErrRecordExists
		}
		return "", customCreateError(err)
	}
	return id, nil
}

func customCreateError(err error) error {
	// Return a generic conflict, never a constraint name or existing value.
	var dbErr *pgconn.PgError
	if errors.As(err, &dbErr) && dbErr.Code == "23505" {
		return records.ErrCreateConflict
	}
	return customWriteError(err)
}
