package store

import (
	"context"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

var _ catalog.Reader = (*Store)(nil)

func (s *Store) Tables(ctx context.Context, key string) ([]catalog.Table, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name,display_name,description
		FROM catalog_tables WHERE $1='' OR logical_name=$1 OR id::text=$1 ORDER BY logical_name`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]catalog.Table, 0)
	for rows.Next() {
		var t catalog.Table
		if err := rows.Scan(&t.ID, &t.LogicalName, &t.SchemaName, &t.EntitySetName, &t.PrimaryID, &t.PrimaryName, &t.Ownership, &t.LogicalCollectionName, &t.DisplayName, &t.Description); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) Attributes(ctx context.Context, tableID, key string) ([]catalog.Attribute, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text,logical_name,schema_name,attribute_type,is_primary_id,is_secured,display_name,description,string_max_length
		FROM catalog_attributes WHERE table_id=$1::uuid AND ($2='' OR logical_name=$2 OR id::text=$2) ORDER BY logical_name`, tableID, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]catalog.Attribute, 0)
	for rows.Next() {
		var a catalog.Attribute
		if err := rows.Scan(&a.ID, &a.LogicalName, &a.SchemaName, &a.Type, &a.PrimaryID, &a.Secured, &a.DisplayName, &a.Description, &a.StringMaxLength); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
