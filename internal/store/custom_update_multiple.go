package store

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// Standard (transactional) custom routes only. Resolve capability and exact
// type/primary metadata within the same mutation transaction. Do not infer
// schema, upsert absent keys, or resolve alternate-key record identities.
func updateMultipleInTx(ctx context.Context, tx pgx.Tx, p security.Principal, bulk records.RecordUpdateMultiple) error {
	if !recordIdentifier.MatchString(bulk.EntitySet) || len(bulk.Targets) == 0 || len(bulk.Targets) > records.MaxMutationUnits {
		return records.ErrInvalidUpdate
	}
	var logical, tableID string
	err := tx.QueryRow(ctx, `SELECT t.logical_name,t.id::text FROM catalog_tables t JOIN catalog_record_routes r ON r.table_id=t.id WHERE t.entity_set_name=$1 AND r.allow_update_multiple`, bulk.EntitySet).Scan(&logical, &tableID)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.ErrNotFound
	}
	if err != nil {
		return err
	}
	route, err := loadCustomRouteMode(ctx, tx, p, bulk.EntitySet, "write", true)
	if err != nil {
		return err
	}
	if route.tableID != tableID || !recordIdentifier.MatchString(logical) {
		return records.ErrInvalidUpdate
	}
	if err = validateCustomPrimary(ctx, tx, route); err != nil {
		return err
	}
	// Validate every target identity and input shape before DML. The
	// Web API does not accept alternate keys instead of a named primary.
	// A repeated canonical primary is ignored after the first target.
	type scalarPatch struct {
		id     string
		fields map[string]records.Scalar
	}
	seen := make(map[string]bool, len(bulk.Targets))
	patches := make([]scalarPatch, 0, len(bulk.Targets))
	for _, target := range bulk.Targets {
		if target.Alternate != nil || target.LogicalName != logical || len(target.Fields) == 0 || len(target.Fields) > records.MaxBulkFields {
			return records.ErrInvalidUpdate
		}
		id, ok := target.Fields[route.primary].Text()
		if !ok || !validCustomGUID(id) {
			return records.ErrInvalidUpdate
		}
		for field := range target.Fields {
			if !recordIdentifier.MatchString(field) {
				return records.ErrInvalidUpdate
			}
		}
		id = strings.ToLower(id)
		if seen[id] {
			continue
		}
		seen[id] = true
		fields := maps.Clone(target.Fields)
		delete(fields, route.primary)
		if len(fields) == 0 {
			return records.ErrInvalidUpdate
		}
		patches = append(patches, scalarPatch{id: id, fields: fields})
	}
	// Load the union of retained fields once per attempt. Ignore fields
	// on discarded duplicates exactly as before. Neither permissions
	// nor scalar values are cached; the same per-target validator and row
	// mutation path run under the same repeatable-read snapshot.
	requested := map[string]bool{}
	for _, patch := range patches {
		for field := range patch.fields {
			requested[field] = true
		}
	}
	columns, err := loadCustomWriteColumns(ctx, tx, route, "write", slices.Sorted(maps.Keys(requested)))
	if err != nil {
		return err
	}
	// Execute in request order. Each update uses the ordinary scoped row
	// and field policy; any failure aborts the entire enclosing transaction
	// including its successful prefix. Never expose an item-level result.
	for _, patch := range patches {
		if _, err := updateCustomRecordOnRoute(ctx, tx, p, route, bulk.EntitySet, patch.id, nil, records.RecordUpdate{Fields: patch.fields}, nil, true, columns); err != nil {
			return err
		}
	}
	return nil
}
