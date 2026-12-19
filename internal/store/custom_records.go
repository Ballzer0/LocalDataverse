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

var recordIdentifier = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

type customColumn struct {
	name, kind string
	secured    bool
}

func (s *Store) CustomRecord(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool) (map[string]*string, error) {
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
	rows, err := tx.Query(ctx, `SELECT logical_name,attribute_type,is_secured FROM catalog_attributes
		WHERE table_id=$1::uuid ORDER BY logical_name`, tableID)
	if err != nil {
		return nil, err
	}
	columns, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c customColumn, e error) {
		e = r.Scan(&c.name, &c.kind, &c.secured)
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
	q := "SELECT " + strings.Join(projection, ",") + " FROM " + pgx.Identifier{"record_data", relation}.Sanitize() +
		" WHERE " + pgx.Identifier{primary}.Sanitize() + "=$1::uuid LIMIT 2"
	rows, err = tx.Query(ctx, q, id)
	if err != nil {
		return nil, err
	}
	record, err := pgx.CollectExactlyOneRow(rows, func(r pgx.CollectableRow) (map[string]*string, error) {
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
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, records.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return record, nil
}

func customProjection(p security.Principal, entitySet, primary string, columns []customColumn, selected map[string]bool) ([]string, []string, error) {
	available := make(map[string]bool, len(columns))
	var names, projection []string
	primaryFound := false
	for _, c := range columns {
		if !recordIdentifier.MatchString(c.name) || (c.kind != "String" && c.kind != "Uniqueidentifier") {
			continue
		}
		available[c.name] = true
		if c.name == primary {
			primaryFound = c.kind == "Uniqueidentifier" && !c.secured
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
