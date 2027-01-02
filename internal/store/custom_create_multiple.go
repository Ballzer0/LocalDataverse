package store

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// Every target crosses the ordinary create policy; the enclosing shared
// executor owns the transaction, retries and returned committed identities.
func createMultipleInTx(ctx context.Context, tx pgx.Tx, p security.Principal, bulk records.RecordCreateMultiple) ([]string, error) {
	if !recordIdentifier.MatchString(bulk.EntitySet) || len(bulk.Targets) == 0 || len(bulk.Targets) > records.MaxMutationUnits {
		return nil, records.ErrInvalidUpdate
	}
	var logical, tableID string
	err := tx.QueryRow(ctx, `SELECT t.logical_name,t.id::text FROM catalog_tables t JOIN catalog_record_routes r ON r.table_id=t.id WHERE t.entity_set_name=$1 AND r.allow_create_multiple`, bulk.EntitySet).Scan(&logical, &tableID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, records.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	route, err := loadCustomRouteMode(ctx, tx, p, bulk.EntitySet, "create", true)
	if err != nil {
		return nil, err
	}
	if route.tableID != tableID || !recordIdentifier.MatchString(logical) {
		return nil, records.ErrInvalidUpdate
	}
	if err = validateCustomPrimary(ctx, tx, route); err != nil {
		return nil, err
	}
	for _, target := range bulk.Targets {
		if target.Alternate != nil || target.LogicalName != logical || len(target.Fields) == 0 || len(target.Fields) > records.MaxBulkFields {
			return nil, records.ErrInvalidUpdate
		}
		if value, ok := target.Fields[route.primary]; ok {
			id, ok := value.Text()
			if !ok || !validCustomGUID(id) {
				return nil, records.ErrInvalidUpdate
			}
		}
		for field := range target.Fields {
			if !recordIdentifier.MatchString(field) {
				return nil, records.ErrInvalidUpdate
			}
		}
	}
	ids := make([]string, 0, len(bulk.Targets))
	for _, target := range bulk.Targets {
		id, err := insertCustomRecordInTx(ctx, tx, p, bulk.EntitySet, "", nil, records.RecordUpdate{Fields: target.Fields})
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}
