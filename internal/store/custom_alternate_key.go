package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/Ballzer0/LocalDataverse/internal/temporal"
	"github.com/jackc/pgx/v5"
)

var _ records.CustomAlternateReader = (*Store)(nil)
var _ records.CustomAlternateWriter = (*Store)(nil)
var _ records.CustomAlternateConditionalCreator = (*Store)(nil)
var _ records.CustomAlternateUpserter = (*Store)(nil)

// A read resolves the key definition and the record in the same snapshot.
// There is no GUID-resolution endpoint or separate authorization path.
func (s *Store) CustomRecordByAlternateKey(ctx context.Context, p security.Principal, entitySet string, key records.AlternateKey, selected map[string]bool) (records.Record, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return records.Record{}, err
	}
	defer tx.Rollback(ctx)
	route, err := loadCustomRouteMode(ctx, tx, p, entitySet, "read", true)
	if err != nil {
		return records.Record{}, err
	}
	alternate, err := resolveAlternateReadKey(ctx, tx, p, route, entitySet, key)
	if err != nil {
		return records.Record{}, err
	}
	page, err := readCustomRouteByKey(ctx, tx, p, route, entitySet, "", &alternate, selected, records.PageRequest{}, nil)
	if err != nil {
		return records.Record{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return records.Record{}, err
	}
	return page.Rows[0], nil
}

type resolvedAlternateKey struct {
	predicate       string
	sourcePredicate string // exact same predicate qualified for joined source queries
	args            []any
	columns         []string
	values          records.AlternateKey
	temporalKinds   map[string]string
	readOnlyLookup  bool // owned lookup aliases may address reads, never mutations
}

// Read endpoints may use the migration-51 owned lookup property opt-in.
// Every caller uses a read-only transaction and applies the source row's
// authorization in the same SELECT as the resolved address predicate.
func resolveAlternateReadKey(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet string, key records.AlternateKey) (resolvedAlternateKey, error) {
	return resolveAlternateKeyMode(ctx, tx, p, route, entitySet, key, true)
}

// Mutation sources and targets retain the existing organization-owned
// lookup address contract. This deliberately remains the default resolver
// for every mutation, including create-only and unconditional upserts.
func resolveAlternateKey(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet string, key records.AlternateKey) (resolvedAlternateKey, error) {
	return resolveAlternateKeyMode(ctx, tx, p, route, entitySet, key, false)
}

// Resolve exact metadata membership, typed physical uniqueness and field
// Read permission without fetching any record or resolving a target GUID.
func resolveAlternateKeyMode(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet string, key records.AlternateKey, allowOwnedLookup bool) (resolvedAlternateKey, error) {
	var out resolvedAlternateKey
	if len(key) == 0 || len(key) > records.MaxAlternateKeyFields {
		return out, records.ErrInvalidAlternateKey
	}
	columns, err := loadCustomColumns(ctx, tx, route.tableID)
	if err != nil {
		return out, err
	}
	byName := make(map[string]customColumn, len(columns))
	for _, c := range columns {
		if c.kind == "LookupValue" {
			byName[c.wireName()] = c
		} else {
			byName[c.name] = c
		}
	}
	out.values = make(records.AlternateKey, len(key))
	out.temporalKinds = make(map[string]string)
	var textColumns, integerColumns, decimalColumns, dateColumns, instantColumns, wallColumns, lookupColumns []string
	for wire, value := range key {
		c, ok := byName[wire]
		name := c.name
		if !ok || !recordIdentifier.MatchString(c.name) {
			return out, records.ErrInvalidAlternateKey
		}
		if !security.CanField(p, entitySet, c.name, "read", c.secured) {
			return out, records.ErrForbidden
		}
		if c.secured || c.primary {
			return out, records.ErrInvalidAlternateKey
		}
		if _, duplicate := out.values[name]; duplicate {
			return out, records.ErrInvalidAlternateKey
		}
		out.values[name] = value
		switch c.kind {
		case "LookupValue":
			if c.ownedLookup {
				if !allowOwnedLookup {
					return out, records.ErrInvalidAlternateKey
				}
				out.readOnlyLookup = true
			}
			id, valid := value.GUID()
			if !valid || !validCustomGUID(id) {
				return out, records.ErrInvalidAlternateKey
			}
			lookupColumns = append(lookupColumns, name)
			out.values[name] = records.GUIDValue(strings.ToLower(id))
		case temporal.DateOnly, temporal.UserLocal, temporal.TimeZoneIndependent:
			raw, kind, ok := value.TemporalLiteral()
			if !ok {
				return out, records.ErrInvalidAlternateKey
			}
			parameter, _, ok := temporalOperand(c, records.ComparisonFilter{Kind: kind, Value: raw})
			if !ok {
				return out, records.ErrInvalidAlternateKey
			}
			out.temporalKinds[name] = c.kind
			switch c.kind {
			case temporal.DateOnly:
				dateColumns = append(dateColumns, name)
				out.values[name] = records.DateValue(parameter)
			case temporal.UserLocal:
				instantColumns = append(instantColumns, name)
				out.values[name] = records.DateTimeOffsetValue(parameter)
			case temporal.TimeZoneIndependent:
				wallColumns = append(wallColumns, name)
				out.values[name] = records.DateTimeOffsetValue(parameter + "Z")
			}
		case "String":
			text, ok := value.Text()
			if !ok || !records.ValidAlternateKeyValue(text) {
				return out, records.ErrInvalidAlternateKey
			}
			textColumns = append(textColumns, name)
		case "Integer", "Picklist":
			if _, ok := value.Integer(); !ok {
				return out, records.ErrInvalidAlternateKey
			}
			integerColumns = append(integerColumns, name)
		case "Decimal":
			d, ok := value.Decimal()
			if !ok || !d.FitsDataverse() {
				return out, records.ErrInvalidAlternateKey
			}
			out.values[name] = records.DecimalValue(d)
			decimalColumns = append(decimalColumns, name)
		default:
			return out, records.ErrInvalidAlternateKey
		}
	}
	definitions, err := loadEntityKeys(ctx, tx, catalog.EntityKeyQuery{TableIDs: []string{route.tableID}})
	if err != nil {
		return out, err
	}
	var matched *catalog.EntityKey
	for _, d := range definitions {
		if len(d.Attributes) != len(key) {
			continue
		}
		exact := true
		for _, name := range d.Attributes {
			if _, ok := out.values[name]; !ok {
				exact = false
				break
			}
		}
		if !exact {
			continue
		}
		if matched != nil {
			return out, fmt.Errorf("ambiguous alternate key definition")
		}
		copy := d
		matched = &copy
	}
	if matched == nil {
		return out, records.ErrInvalidAlternateKey
	}
	if matched.IndexStatus != "Active" {
		return out, fmt.Errorf("alternate key has no validated physical unique constraint")
	}
	// Verify exact physical types for every matched member. No implicit
	// conversion between the typed URL operand and a storage column.
	var valid bool
	err = tx.QueryRow(ctx, `SELECT count(*)=cardinality($2::text[]) FROM pg_catalog.pg_attribute a
        JOIN pg_catalog.pg_class c ON c.oid=a.attrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
        WHERE n.nspname='record_data' AND c.relname=$1 AND a.attname=ANY($2::text[])
        AND a.attnum>0 AND NOT a.attisdropped
        AND ((a.attname=ANY($3::text[]) AND a.atttypid IN ('pg_catalog.text'::regtype,'pg_catalog.varchar'::regtype))
          OR (a.attname=ANY($4::text[]) AND a.atttypid='pg_catalog.int4'::regtype)
          OR (a.attname=ANY($5::text[]) AND a.atttypid='pg_catalog.numeric'::regtype)
          OR (a.attname=ANY($6::text[]) AND a.atttypid='pg_catalog.date'::regtype)
          OR (a.attname=ANY($7::text[]) AND a.atttypid='pg_catalog.timestamptz'::regtype)
          OR (a.attname=ANY($8::text[]) AND a.atttypid='pg_catalog.timestamp'::regtype)
          OR (a.attname=ANY($9::text[]) AND a.atttypid='pg_catalog.uuid'::regtype))
        `, route.relation, matched.Attributes, textColumns, integerColumns, decimalColumns, dateColumns, instantColumns, wallColumns, lookupColumns).Scan(&valid)
	if err != nil {
		return out, err
	}
	if !valid {
		return out, fmt.Errorf("alternate key columns lack supported physical types")
	}
	terms := make([]string, 0, len(matched.Attributes))
	sourceTerms := make([]string, 0, len(matched.Attributes))
	for _, name := range matched.Attributes {
		value := out.values[name]
		parameter := value.Value()
		cast := "::text"
		if behavior, ok := out.temporalKinds[name]; ok {
			raw, kind, valid := value.TemporalLiteral()
			canonical, temporalCast, ok := temporalOperand(customColumn{kind: behavior}, records.ComparisonFilter{Kind: kind, Value: raw})
			if !valid || !ok {
				return out, fmt.Errorf("invalid resolved temporal key")
			}
			cast, parameter = temporalCast, canonical
		} else if _, ok := value.GUID(); ok {
			cast = "::uuid"
		} else if _, ok := value.Integer(); ok {
			cast = "::integer"
		} else if d, ok := parameter.(decimal.Value); ok {
			cast = "::text::numeric"
			parameter = d.String()
		}
		out.args = append(out.args, parameter)
		out.columns = append(out.columns, pgx.Identifier{name}.Sanitize())
		suffix := fmt.Sprintf("=$%d", len(out.args)) + cast
		terms = append(terms, out.columns[len(out.columns)-1]+suffix)
		sourceTerms = append(sourceTerms, pgx.Identifier{customRecordSource, name}.Sanitize()+suffix)
	}
	out.predicate = strings.Join(terms, " AND ")
	out.sourcePredicate = strings.Join(sourceTerms, " AND ")
	return out, nil
}

// The enclosing update/delete has already authorized its mutation and
// supplied fields. Read remains independently required because resolving
// an alternate key reveals the primary GUID. Keep resolution separate from
// row locking so update can reject every assignment to a key member first.
func resolveExistingMutationKey(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet string, key records.AlternateKey, version *string) (resolvedAlternateKey, error) {
	if !security.Can(p, entitySet, "read", security.Record{OrganizationOwned: true}) {
		return resolvedAlternateKey{}, records.ErrForbidden
	}
	resolved, err := resolveAlternateKey(ctx, tx, p, route, entitySet, key)
	if err != nil {
		return resolvedAlternateKey{}, err
	}
	if version != nil && !route.versioned {
		return resolvedAlternateKey{}, records.ErrVersionUnsupported
	}
	return resolved, nil
}

// Owned scalar mutation addresses require independent table/key-field
// Read and exclude lookup keys. For existing-row operations the caller
// must intersect the key predicate with row Read and the mutation scope;
// for creation both Create and Read must cover the proposed owner.
// This resolver inspects only metadata, never a record.
func resolveOwnedScalarMutationKey(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet string, key records.AlternateKey) (resolvedAlternateKey, error) {
	if !route.ownedRead || !route.ownedLifecycle {
		return resolvedAlternateKey{}, records.ErrInvalidAlternateKey
	}
	if !security.HasPrivilege(p, entitySet, "read") {
		return resolvedAlternateKey{}, records.ErrForbidden
	}
	resolved, err := resolveAlternateKey(ctx, tx, p, route, entitySet, key)
	if err != nil {
		return resolvedAlternateKey{}, err
	}
	for _, value := range resolved.values {
		if _, lookup := value.GUID(); lookup {
			return resolvedAlternateKey{}, records.ErrInvalidAlternateKey
		}
	}
	return resolved, nil
}

func lockResolvedAlternateRecord(ctx context.Context, tx pgx.Tx, route customRoute, resolved resolvedAlternateKey) (string, error) {
	return lockResolvedAlternateRecordMode(ctx, tx, route, resolved, false)
}

// Edge-only mutations do not write the endpoint. A share lock prevents
// concurrent renames and deletion while remaining compatible with other
// endpoint reader locks, including the opposite direction of an association.
func lockResolvedAlternateRecordShared(ctx context.Context, tx pgx.Tx, route customRoute, resolved resolvedAlternateKey) (string, error) {
	return lockResolvedAlternateRecordMode(ctx, tx, route, resolved, true)
}

func lockResolvedAlternateRecordMode(ctx context.Context, tx pgx.Tx, route customRoute, resolved resolvedAlternateKey, shared bool) (string, error) {
	if resolved.readOnlyLookup {
		return "", records.ErrInvalidAlternateKey
	}
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	primary := pgx.Identifier{route.primary}.Sanitize()
	lock := " FOR UPDATE"
	if shared {
		lock = " FOR SHARE"
	}
	rows, err := tx.Query(ctx, "SELECT "+primary+"::text FROM "+relation+" WHERE "+resolved.predicate+" LIMIT 2"+lock, resolved.args...)
	if err != nil {
		return "", err
	}
	id, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
	if errors.Is(err, pgx.ErrNoRows) {
		return "", records.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if !validCustomGUID(id) {
		return "", fmt.Errorf("invalid alternate record identity")
	}
	return id, nil
}

// Materialize URL members for the create branch without modifying the
// caller's object. The update branch must never assign the addressing key.
func alternateCreateValues(values map[string]records.Scalar, resolved resolvedAlternateKey) (map[string]records.Scalar, error) {
	key := resolved.values
	merged := maps.Clone(values)
	if merged == nil {
		merged = make(map[string]records.Scalar, len(key))
	}
	for name, value := range key {
		if behavior, ok := resolved.temporalKinds[name]; ok {
			wire, _, valid := value.TemporalLiteral()
			if !valid {
				return nil, records.ErrInvalidUpdate
			}
			if existing, present := merged[name]; present {
				raw, ok := existing.Text()
				if !ok {
					return nil, records.ErrInvalidUpdate
				}
				supplied, ok := temporal.Predicate(behavior, raw)
				requested, valid := temporal.Predicate(behavior, wire)
				if !ok || !valid || supplied != requested {
					return nil, records.ErrInvalidUpdate
				}
			}
			// Convert to JSON's string representation only after the
			// catalog assigned temporal semantics. Normal write validation
			// enforces bounds and physical precision on the create branch.
			merged[name] = records.TextValue(wire)
			continue
		}
		if existing, present := merged[name]; present {
			// Only the catalog-confirmed Decimal key admits equivalent
			// exact integer/decimal syntax (or negotiated decimal strings).
			if d, ok := value.Value().(decimal.Value); ok {
				other, ok := existing.Decimal()
				if !ok || d != other {
					return nil, records.ErrInvalidUpdate
				}
			} else if !existing.SameLiteral(value) {
				return nil, records.ErrInvalidUpdate
			}
		}
		merged[name] = value
	}
	return merged, nil
}

// alternateCreateInputs materializes URL lookup members as ordinary
// non-null navigation bindings, never as writable structural GUID fields.
// The caller must pass the result through customWriteFields and
// prepareCustomReferences with the create operation before any row lookup.
// Exact metadata and a single eligible navigation select the relationship;
// neither a guessed name nor an explicit duplicate body binding is accepted.
func alternateCreateInputs(ctx context.Context, tx pgx.Tx, route customRoute, changes records.RecordUpdate, resolved resolvedAlternateKey) (records.RecordUpdate, error) {
	if resolved.readOnlyLookup {
		return records.RecordUpdate{}, records.ErrInvalidAlternateKey
	}
	scalarKey := resolved
	scalarKey.values = maps.Clone(resolved.values)
	out := changes
	out.References = maps.Clone(changes.References)
	for _, name := range slices.Sorted(maps.Keys(resolved.values)) {
		id, lookup := resolved.values[name].GUID()
		if !lookup {
			continue
		}
		delete(scalarKey.values, name)
		if _, repeated := changes.Fields[name]; repeated {
			return records.RecordUpdate{}, records.ErrInvalidUpdate
		}
		if _, repeated := changes.Fields["_"+name+"_value"]; repeated {
			return records.RecordUpdate{}, records.ErrInvalidUpdate
		}
		rows, err := tx.Query(ctx, lookupMappings+`SELECT navigation,target_set FROM candidates
			WHERE source_id=$1::uuid AND logical_name=$2 AND NOT reverse AND NOT many AND matches=1`, route.tableID, name)
		if err != nil {
			return records.RecordUpdate{}, err
		}
		ref, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (r struct{ nav, target string }, err error) {
			err = row.Scan(&r.nav, &r.target)
			return
		})
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, pgx.ErrTooManyRows) {
			return records.RecordUpdate{}, records.ErrInvalidAlternateKey
		}
		if err != nil {
			return records.RecordUpdate{}, err
		}
		if _, repeated := changes.Fields[ref.nav]; repeated {
			return records.RecordUpdate{}, records.ErrInvalidUpdate
		}
		if _, repeated := out.References[ref.nav]; repeated || len(out.References) >= records.MaxReferenceChanges {
			return records.RecordUpdate{}, records.ErrInvalidUpdate
		}
		if out.References == nil {
			out.References = make(map[string]*records.RecordReference)
		}
		out.References[ref.nav] = &records.RecordReference{EntitySet: ref.target, ID: id}
	}
	var err error
	out.Fields, err = alternateCreateValues(changes.Fields, scalarKey)
	if err != nil {
		return records.RecordUpdate{}, err
	}
	return out, nil
}

// A migration-owned trigger must not change the address or identity of the
// row just inserted or updated through an alternate key.
func requireAlternateIdentity(ctx context.Context, tx pgx.Tx, route customRoute, resolved resolvedAlternateKey, expectedID string) error {
	actual, err := lockResolvedAlternateRecord(ctx, tx, route, resolved)
	if err != nil && !errors.Is(err, records.ErrNotFound) {
		return err
	}
	if actual != expectedID {
		return fmt.Errorf("alternate mutation did not preserve requested identity")
	}
	return nil
}
