package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomUpdater = (*Store)(nil)

func (s *Store) UpdateCustomRecord(ctx context.Context, p security.Principal, entitySet, id string, changes map[string]*string) error {
	if id == "" {
		return records.ErrNotFound
	}
	if len(changes) == 0 {
		return records.ErrInvalidUpdate
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	route, err := loadCustomRoute(ctx, tx, p, entitySet, "write")
	if err != nil {
		return err
	}
	var key customColumn
	err = tx.QueryRow(ctx, `SELECT logical_name,attribute_type,is_secured,is_primary_id FROM catalog_attributes
		WHERE table_id=$1::uuid AND logical_name=$2`, route.tableID, route.primary).
		Scan(&key.name, &key.kind, &key.secured, &key.primary)
	if err != nil {
		return err
	}
	if !key.validPrimary() {
		return fmt.Errorf("invalid custom record primary key")
	}

	type writableColumn struct {
		customColumn
		maxLength *int
	}
	fields := slices.Sorted(maps.Keys(changes))
	rows, err := tx.Query(ctx, `SELECT logical_name,attribute_type,is_secured,is_primary_id,string_max_length
		FROM catalog_attributes WHERE table_id=$1::uuid AND allow_custom_update AND logical_name=ANY($2::text[])`, route.tableID, fields)
	if err != nil {
		return err
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c writableColumn, e error) {
		e = row.Scan(&c.name, &c.kind, &c.secured, &c.primary, &c.maxLength)
		return
	})
	if err != nil {
		return err
	}
	byName := make(map[string]writableColumn, len(columns))
	for _, c := range columns {
		byName[c.name] = c
	}
	args := []any{id}
	assignments := make([]string, 0, len(changes))
	for _, field := range fields {
		c, ok := byName[field]
		if !ok || c.primary || c.name == route.primary || !supportedCustomColumn(c.customColumn) {
			return records.ErrInvalidUpdate
		}
		if !security.CanField(p, entitySet, c.name, "write", c.secured) {
			return records.ErrForbidden
		}
		value := changes[field]
		cast := "::text"
		if c.kind == "Uniqueidentifier" {
			cast = "::uuid"
			if value != nil {
				var uuid pgtype.UUID
				v := *value
				if len(v) != 36 || v[8] != '-' || v[13] != '-' || v[18] != '-' || v[23] != '-' || uuid.Scan(v) != nil {
					return records.ErrInvalidUpdate
				}
			}
		} else if value != nil && (!utf8.ValidString(*value) || strings.ContainsRune(*value, 0) ||
			(c.maxLength != nil && utf8.RuneCountInString(*value) > *c.maxLength)) {
			return records.ErrInvalidUpdate
		}
		args = append(args, value)
		assignments = append(assignments, pgx.Identifier{c.name}.Sanitize()+fmt.Sprintf("=$%d", len(args))+cast)
	}
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	column := pgx.Identifier{route.primary}.Sanitize()
	tag, err := tx.Exec(ctx, "UPDATE "+relation+" SET "+strings.Join(assignments, ",")+" WHERE "+column+"=$1::uuid", args...)
	if err != nil {
		var dbErr *pgconn.PgError
		if errors.As(err, &dbErr) {
			switch dbErr.Code {
			case "23502", "23514", "22001":
				return records.ErrInvalidUpdate
			}
		}
		return err
	}
	switch tag.RowsAffected() {
	case 0:
		return records.ErrNotFound
	case 1:
		return tx.Commit(ctx)
	default:
		return fmt.Errorf("custom record update did not affect exactly one row")
	}
}
