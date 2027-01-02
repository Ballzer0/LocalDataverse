package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// UpsertMultiple is derived from both standard bulk capabilities. Reuse
// ordinary upsert's independent create/write grants, typed key validation,
// scoped ownership, lifecycle and retry semantics, never an unscoped probe.
func upsertMultipleInTx(ctx context.Context, tx pgx.Tx, p security.Principal, bulk records.RecordUpsertMultiple) error {
	if !recordIdentifier.MatchString(bulk.EntitySet) || len(bulk.Targets) == 0 || len(bulk.Targets) > records.MaxMutationUnits {
		return records.ErrInvalidUpdate
	}
	var logical, tableID string
	err := tx.QueryRow(ctx, `SELECT t.logical_name,t.id::text FROM catalog_tables t JOIN catalog_record_routes r ON r.table_id=t.id WHERE t.entity_set_name=$1 AND r.allow_create_multiple AND r.allow_update_multiple`, bulk.EntitySet).Scan(&logical, &tableID)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.ErrNotFound
	}
	if err != nil {
		return err
	}
	route, err := loadCustomRouteMode(ctx, tx, p, bulk.EntitySet, "create", true)
	if err != nil {
		return err
	}
	writeRoute, err := loadCustomRouteMode(ctx, tx, p, bulk.EntitySet, "write", true)
	if err != nil {
		return err
	}
	if route != writeRoute || route.tableID != tableID || !recordIdentifier.MatchString(logical) {
		return records.ErrInvalidUpdate
	}
	if err = validateCustomPrimary(ctx, tx, route); err != nil {
		return err
	}
	// Protect all alternate address members used by this action from
	// assignments by another target. Otherwise an earlier target could
	// rename a later target's address and hide a duplicate behind an insert.
	// Redundant own address members remain subject to ordinary upsert's
	// exact-value check and are never assigned on update.
	addressed := map[string]bool{}
	for _, target := range bulk.Targets {
		if target.LogicalName != logical || len(target.Fields) == 0 || len(target.Fields) > records.MaxBulkFields {
			return records.ErrInvalidUpdate
		}
		if target.Alternate != nil {
			if len(target.Alternate) == 0 || len(target.Alternate) > records.MaxAlternateKeyFields {
				return records.ErrInvalidAlternateKey
			}
			if _, present := target.Fields[route.primary]; present {
				return records.ErrInvalidUpdate
			}
			for name := range target.Alternate {
				if !recordIdentifier.MatchString(name) {
					return records.ErrInvalidAlternateKey
				}
				addressed[name] = true
			}
		} else {
			id, ok := target.Fields[route.primary].Text()
			if !ok || !validCustomGUID(id) {
				return records.ErrInvalidUpdate
			}
		}
		for field := range target.Fields {
			if !recordIdentifier.MatchString(field) {
				return records.ErrInvalidUpdate
			}
		}
	}
	// A native FK cascade or arbitrary trigger could change an
	// addressed column without an explicit assignment. Owned scalar routes
	// already disallow these effects. For organization-owned alias actions,
	// admit only isolated address columns and the reviewed version trigger.
	if len(addressed) > 0 && !route.ownedRead {
		if err := validateBulkAliasStability(ctx, tx, route, slices.Sorted(maps.Keys(addressed))); err != nil {
			return err
		}
	}
	type targetMutation struct {
		id        string
		alternate records.AlternateKey
		fields    map[string]records.Scalar
	}
	mutations := make([]targetMutation, 0, len(bulk.Targets))
	seenGUID := map[string]bool{}
	for _, target := range bulk.Targets {
		fields := maps.Clone(target.Fields)
		var id string
		if target.Alternate == nil {
			id, _ = fields[route.primary].Text()
			id = strings.ToLower(id)
			delete(fields, route.primary)
			if seenGUID[id] {
				return records.ErrInvalidUpdate
			}
			seenGUID[id] = true
		}
		for name := range fields {
			if addressed[name] {
				if _, own := target.Alternate[name]; !own {
					return records.ErrInvalidUpdate
				}
			}
		}
		if len(fields) == 0 {
			return records.ErrInvalidUpdate
		}
		mutations = append(mutations, targetMutation{id, target.Alternate, fields})
	}
	// Existing authorization is evaluated for each target. Canonical GUIDs
	// are visible only internally after an authorized mutation, including
	// an insert through a missing alternate key. Any duplicate aborts the
	// transaction; no successful prefix or branch result is exposed.
	seen := map[string]bool{}
	for _, target := range mutations {
		id, err := upsertCustomRecordInTx(ctx, tx, p, bulk.EntitySet, target.id, target.alternate, records.RecordUpdate{Fields: target.fields})
		if err != nil {
			return err
		}
		if !validCustomGUID(id) {
			return fmt.Errorf("invalid committed upsert identity")
		}
		id = strings.ToLower(id)
		if seen[id] {
			return records.ErrInvalidUpdate
		}
		seen[id] = true
	}
	return nil
}

// Do not allow indirect changes to addresses within one alias action.
// This is a conservative local gate, not a general cascade interpreter.
func validateBulkAliasStability(ctx context.Context, tx pgx.Tx, route customRoute, names []string) error {
	var safe bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname='record_data' AND c.relname=$1
 AND (SELECT count(*) FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped AND a.attname=ANY($2::text[]) AND a.attgenerated='')=cardinality($2::text[])
 AND NOT EXISTS(SELECT 1 FROM pg_constraint k WHERE k.contype='f' AND (k.conrelid=c.oid OR k.confrelid=c.oid) AND k.confupdtype NOT IN ('a','r'))
 AND NOT EXISTS(SELECT 1 FROM pg_trigger t WHERE t.tgrelid=c.oid AND NOT t.tgisinternal AND (t.tgtype & 20)<>0
 AND NOT (t.tgfoid=pg_catalog.to_regprocedure('record_data.refresh_record_version()') AND t.tgtype=23 AND t.tgnargs=0 AND t.tgattr::text='' AND t.tgqual IS NULL AND t.tgoldtable IS NULL AND t.tgnewtable IS NULL)))`, route.relation, names).Scan(&safe)
	if err != nil {
		return err
	}
	if !safe {
		return records.ErrInvalidUpdate
	}
	return nil
}
