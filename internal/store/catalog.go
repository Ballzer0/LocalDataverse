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
	rows, err := s.pool.Query(ctx, `SELECT a.id::text,a.logical_name,a.schema_name,a.attribute_type,a.is_primary_id,a.is_secured,a.display_name,a.description,a.string_max_length,
			ARRAY(SELECT t.logical_name FROM catalog_lookup_targets l JOIN catalog_tables t ON t.id=l.target_table_id
				WHERE l.attribute_id=a.id ORDER BY t.logical_name COLLATE "C"),
			CASE WHEN c.id IS NOT NULL THEN jsonb_build_object('ID',c.id,'Name',c.name,'Options',
				COALESCE((SELECT jsonb_agg(jsonb_build_object('Value',o.value,'Label',o.label) ORDER BY o.position)
					FROM catalog_local_choice_options o WHERE o.choice_id=c.id),'[]'::jsonb))
			END
		FROM catalog_attributes a LEFT JOIN catalog_local_choices c ON c.attribute_id=a.id WHERE a.table_id=$1::uuid AND ($2='' OR a.logical_name=$2 OR a.id::text=$2) ORDER BY a.logical_name`, tableID, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]catalog.Attribute, 0)
	for rows.Next() {
		var a catalog.Attribute
		if err := rows.Scan(&a.ID, &a.LogicalName, &a.SchemaName, &a.Type, &a.PrimaryID, &a.Secured, &a.DisplayName, &a.Description, &a.StringMaxLength, &a.LookupTargets, &a.LocalChoice); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
