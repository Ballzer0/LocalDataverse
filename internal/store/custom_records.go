package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomReader = (*Store)(nil)
var _ records.ReadModel = (*Store)(nil)

var recordIdentifier = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

type customColumn struct {
	name, kind       string
	secured, primary bool
}

func (s *Store) CustomRecord(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool) (map[string]*string, error) {
	if id == "" {
		return nil, records.ErrNotFound
	}
	rows, err := s.readCustomRecords(ctx, p, entitySet, id, selected, -1)
	if err != nil {
		return nil, err
	}
	return rows[0], nil
}

func (s *Store) CustomRecords(ctx context.Context, p security.Principal, entitySet string, selected map[string]bool, top int) ([]map[string]*string, error) {
	if top < -1 || top > records.MaxCustomTop {
		return nil, records.ErrListLimit
	}
	return s.readCustomRecords(ctx, p, entitySet, "", selected, top)
}

func (s *Store) readCustomRecords(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool, top int) ([]map[string]*string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var tableID, relation, primary, ownership string
	err = tx.QueryRow(ctx, `SELECT t.id::text,r.relation_name,t.primary_id,t.ownership
		FROM catalog_record_routes r JOIN catalog_tables t ON t.id=r.table_id
		WHERE t.entity_set_name=$1`, entitySet).Scan(&tableID, &relation, &primary, &ownership)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, records.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// Organization-owned is the only supported model. No fallback to broad
	// access for a user-owned table, even when the caller is an administrator.
	if ownership != "OrganizationOwned" {
		return nil, records.ErrNotFound
	}
	if !security.Can(p, entitySet, "read", security.Record{OrganizationOwned: true}) {
		return nil, records.ErrForbidden
	}
	if !recordIdentifier.MatchString(relation) || !recordIdentifier.MatchString(primary) {
		return nil, fmt.Errorf("invalid custom record route")
	}
	rows, err := tx.Query(ctx, `SELECT logical_name,attribute_type,is_secured,is_primary_id FROM catalog_attributes
		WHERE table_id=$1::uuid ORDER BY logical_name`, tableID)
	if err != nil {
		return nil, err
	}
	columns, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c customColumn, e error) {
		e = r.Scan(&c.name, &c.kind, &c.secured, &c.primary)
		return
	})
	if err != nil {
		return nil, err
	}
	names, projection, err := customProjection(p, entitySet, primary, columns, selected)
	if err != nil {
		return nil, err
	}
	// The relation and every column come exclusively from the migration-owned
	// catalog, are checked and quoted, and are independent of request input.
	keyColumn := pgx.Identifier{primary}.Sanitize()
	q := "SELECT " + strings.Join(projection, ",") + " FROM " + pgx.Identifier{"record_data", relation}.Sanitize()
	if id != "" {
		rows, err = tx.Query(ctx, q+" WHERE "+keyColumn+"=$1::uuid LIMIT 2", id)
	} else {
		limit := top
		if top < 0 {
			limit = records.MaxCustomTop + 1
		}
		rows, err = tx.Query(ctx, q+" ORDER BY "+keyColumn+" LIMIT $1", limit)
	}
	if err != nil {
		return nil, err
	}
	decode := func(r pgx.CollectableRow) (map[string]*string, error) {
		values := make([]*string, len(names))
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := r.Scan(dest...); err != nil {
			return nil, err
		}
		out := make(map[string]*string, len(names))
		for i, name := range names {
			out[name] = values[i]
		}
		return out, nil
	}
	var result []map[string]*string
	if id != "" {
		var row map[string]*string
		row, err = pgx.CollectExactlyOneRow(rows, decode)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, records.ErrNotFound
		}
		result = []map[string]*string{row}
	} else {
		result, err = pgx.CollectRows(rows, decode)
		if len(result) > records.MaxCustomTop {
			return nil, records.ErrListLimit
		}
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if result == nil {
		result = []map[string]*string{}
	}
	return result, nil
}

func customProjection(p security.Principal, entitySet, primary string, columns []customColumn, selected map[string]bool) ([]string, []string, error) {
	available := make(map[string]bool, len(columns))
	var names, projection []string
	primaryFound := false
	for _, c := range columns {
		if !supportedCustomColumn(c) {
			continue
		}
		available[c.name] = true
		if c.name == primary {
			primaryFound = c.validPrimary()
		} else if selected != nil && !selected[c.name] {
			continue
		}
		if security.CanField(p, entitySet, c.name, "read", c.secured) {
			names = append(names, c.name)
			projection = append(projection, pgx.Identifier{c.name}.Sanitize()+"::text")
		}
	}
	if !primaryFound {
		return nil, nil, fmt.Errorf("custom route requires an unsecured UUID primary key")
	}
	for name := range selected {
		if !available[name] {
			return nil, nil, records.ErrInvalidProjection
		}
	}
	return names, projection, nil
}

func supportedCustomColumn(c customColumn) bool {
	return recordIdentifier.MatchString(c.name) && (c.kind == "String" || c.kind == "Uniqueidentifier")
}

func (c customColumn) validPrimary() bool {
	return supportedCustomColumn(c) && c.kind == "Uniqueidentifier" && c.primary && !c.secured
}

func (s *Store) CustomReadSets(ctx context.Context) ([]records.ReadSet, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.entity_set_name,t.logical_name,t.primary_id,
		COALESCE(a.logical_name,''),COALESCE(a.attribute_type,''),COALESCE(a.is_secured,false),COALESCE(a.is_primary_id,false)
		FROM catalog_record_routes r JOIN catalog_tables t ON t.id=r.table_id
		LEFT JOIN catalog_attributes a ON a.table_id=t.id
		WHERE t.ownership='OrganizationOwned'
		ORDER BY t.entity_set_name COLLATE "C",a.logical_name COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []records.ReadSet
	var current records.ReadSet
	validKey := false
	flush := func() {
		if validKey && recordIdentifier.MatchString(current.EntitySet) && recordIdentifier.MatchString(current.LogicalName) {
			out = append(out, current)
		}
	}
	for rows.Next() {
		var set, logical, key string
		var column customColumn
		if err := rows.Scan(&set, &logical, &key, &column.name, &column.kind, &column.secured, &column.primary); err != nil {
			return nil, err
		}
		if current.EntitySet != set {
			flush()
			current = records.ReadSet{EntitySet: set, LogicalName: logical, PrimaryKey: key}
			validKey = false
		}
		if supportedCustomColumn(column) {
			current.Properties = append(current.Properties, records.ReadProperty{Name: column.name, Kind: column.kind})
		}
		if column.name == key {
			validKey = column.validPrimary()
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	flush()
	return out, nil
}
