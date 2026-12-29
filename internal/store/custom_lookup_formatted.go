package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

type lookupDisplayGroup struct {
	columns    []string
	ids        map[string]bool
	allowOwned bool
}

// addLookupAnnotations uses only the already-authorized source
// projection and the GUIDs actually returned on this page. Unlike the
// raw lookup, displaying the target's name requires independent target
// table and primary-name field access. No target record is queried before
// those checks. Group by target route to avoid per-record queries.
func addLookupAnnotations(ctx context.Context, tx pgx.Tx, p security.Principal, source customRoute, projected []customColumn, rows []records.Record, options records.AnnotationOptions) error {
	wanted := make(map[string]map[string]bool)
	owned := make(map[string]bool)
	for _, column := range projected {
		if column.kind != "LookupValue" {
			continue
		}
		owned[column.name] = column.ownedLookup
		for _, row := range rows {
			value := row.Values[column.wireName()]
			if value.IsNull() {
				continue
			}
			id, ok := value.Text()
			if !ok || !validCustomGUID(id) {
				return fmt.Errorf("invalid projected lookup GUID")
			}
			if wanted[column.name] == nil {
				wanted[column.name] = make(map[string]bool)
			}
			wanted[column.name][id] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	// Use exactly the same unambiguous forward navigation mappings as
	// direct navigation. This excludes polymorphic and colliding paths.
	mapped, err := tx.Query(ctx, lookupMappings+`SELECT c.logical_name,c.target_set,c.navigation,t.logical_name
		FROM candidates c JOIN catalog_tables t ON t.id=c.target_id
		WHERE c.source_id=$1::uuid AND c.logical_name=ANY($2::text[])
		AND NOT c.reverse AND NOT c.many AND c.matches=1`, source.tableID, slices.Sorted(maps.Keys(wanted)))
	if err != nil {
		return err
	}
	type mapping struct{ column, set, navigation, logicalName string }
	mappings, err := pgx.CollectRows(mapped, func(row pgx.CollectableRow) (m mapping, e error) {
		e = row.Scan(&m.column, &m.set, &m.navigation, &m.logicalName)
		return
	})
	if err != nil {
		return err
	}
	groups := make(map[string]*lookupDisplayGroup)
	seen := make(map[string]bool)
	for _, m := range mappings {
		if wanted[m.column] == nil || seen[m.column] || !recordIdentifier.MatchString(m.set) {
			return fmt.Errorf("invalid lookup display mapping")
		}
		seen[m.column] = true
		// The logical name and navigation are already-discoverable schema
		// metadata for this ordinary non-null lookup, not target row data.
		// Never read names merely because either identity term is requested.
		if options.LookupRequested() {
			if m.logicalName == "" || m.navigation == "" {
				return fmt.Errorf("invalid lookup identity metadata")
			}
			wire := "_" + m.column + "_value"
			for i := range rows {
				if rows[i].Values[wire].IsNull() {
					continue
				}
				if rows[i].LookupIdentities == nil {
					rows[i].LookupIdentities = make(map[string]records.LookupIdentity)
				}
				rows[i].LookupIdentities[wire] = records.LookupIdentity{Navigation: m.navigation, LogicalName: m.logicalName}
			}
		}
		if !options.Formatted {
			continue
		}
		group := groups[m.set]
		if group == nil {
			group = &lookupDisplayGroup{ids: make(map[string]bool)}
			groups[m.set] = group
		}
		group.allowOwned = group.allowOwned || owned[m.column]
		group.columns = append(group.columns, m.column)
		maps.Copy(group.ids, wanted[m.column])
	}
	for _, set := range slices.Sorted(maps.Keys(groups)) {
		group := groups[set]
		target, err := loadCustomRouteMode(ctx, tx, p, set, "read", group.allowOwned)
		if errors.Is(err, records.ErrForbidden) || errors.Is(err, records.ErrNotFound) {
			continue // preserve authorized source GUID; never expose name
		}
		if err != nil {
			return err
		}
		name, err := readablePrimaryName(ctx, tx, p, target, set)
		if err != nil {
			return err
		}
		if name == "" {
			continue
		}
		for _, column := range group.columns {
			if err := validateReferenceForeignKey(ctx, tx, source, lookupRoute{column: column}, target); err != nil {
				return err
			}
		}
		labels, err := readLookupNames(ctx, tx, p, target, set, name, group.ids)
		if err != nil {
			return err
		}
		for i := range rows {
			for _, column := range group.columns {
				wire := "_" + column + "_value"
				id, ok := rows[i].Values[wire].Text()
				if !ok {
					continue
				}
				if label, exists := labels[id]; exists {
					if rows[i].Formatted == nil {
						rows[i].Formatted = make(map[string]string)
					}
					rows[i].Formatted[wire] = label
				}
			}
		}
	}
	return nil
}

// Only an actual primary-name String attribute on the migration-defined
// relation can supply a display name. No fallback to arbitrary text
// columns, access via the source FK, or SQL casts of non-string values.
func readablePrimaryName(ctx context.Context, tx pgx.Tx, p security.Principal, target customRoute, set string) (string, error) {
	var name string
	var secured, physical bool
	err := tx.QueryRow(ctx, `SELECT a.logical_name,a.is_secured,EXISTS(
		SELECT 1 FROM pg_catalog.pg_attribute col
		JOIN pg_catalog.pg_class rel ON rel.oid=col.attrelid
		JOIN pg_catalog.pg_namespace ns ON ns.oid=rel.relnamespace
		WHERE ns.nspname='record_data' AND rel.relname=$2 AND col.attname=a.logical_name
		AND NOT col.attisdropped AND col.attnum>0
		AND col.atttypid IN ('pg_catalog.text'::regtype,'pg_catalog.varchar'::regtype)
	) FROM catalog_tables t JOIN catalog_attributes a ON a.table_id=t.id AND a.logical_name=t.primary_name
	WHERE t.id=$1::uuid AND a.attribute_type='String' AND NOT a.is_primary_id`, target.tableID, target.relation).Scan(&name, &secured, &physical)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !security.CanField(p, set, name, "read", secured) {
		return "", nil
	}
	if !physical || !recordIdentifier.MatchString(name) {
		return "", fmt.Errorf("invalid primary name mapping")
	}
	if err := validateCustomPrimary(ctx, tx, target); err != nil {
		return "", err
	}
	return name, nil
}

func readLookupNames(ctx context.Context, tx pgx.Tx, p security.Principal, target customRoute, set, name string, ids map[string]bool) (map[string]string, error) {
	// All identifiers are validated catalog identifiers, not URI data.
	relation := pgx.Identifier{"record_data", target.relation}.Sanitize()
	key := pgx.Identifier{customRecordSource, target.primary}.Sanitize()
	field := pgx.Identifier{customRecordSource, name}.Sanitize()
	args := []any{slices.Sorted(maps.Keys(ids))}
	where := key + "=ANY($1::uuid[])"
	if target.ownedRead {
		where += " AND " + ownedReadPredicate(p, set, target, &args)
	}
	found, err := tx.Query(ctx, "SELECT "+key+"::text,"+field+"::text FROM "+relation+" AS "+customRecordSource+" WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	labels := make(map[string]string)
	seen := make(map[string]bool)
	for found.Next() {
		var id string
		var label *string
		if err := found.Scan(&id, &label); err != nil {
			return nil, err
		}
		if !ids[id] || seen[id] {
			return nil, fmt.Errorf("invalid lookup display identity")
		}
		seen[id] = true
		if label != nil {
			labels[id] = *label
		}
	}
	if err := found.Err(); err != nil {
		return nil, err
	}
	return labels, nil
}
