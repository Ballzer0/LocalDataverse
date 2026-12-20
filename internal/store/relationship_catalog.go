package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

var _ catalog.RelationshipReader = (*Store)(nil)

func (s *Store) Relationships(ctx context.Context, tableID string, direction catalog.RelationshipDirection, id, schemaName string) ([]catalog.Relationship, error) {
	if direction != catalog.OneToMany && direction != catalog.ManyToOne {
		return nil, fmt.Errorf("invalid relationship direction")
	}
	rows, err := s.pool.Query(ctx, `SELECT r.id::text,r.schema_name, parent.logical_name,parent.primary_id,
		child.logical_name,a.logical_name,r.referenced_navigation,r.referencing_navigation
		FROM catalog_one_to_many_relationships r
		JOIN catalog_attributes a ON a.id=r.referencing_attribute_id
		JOIN catalog_tables child ON child.id=a.table_id
		JOIN catalog_tables parent ON parent.id=r.referenced_table_id
		WHERE CASE WHEN $2::boolean THEN parent.id=$1::uuid ELSE child.id=$1::uuid END
		  AND ($3='' OR r.id::text=$3) AND ($4='' OR r.schema_name=$4)
		ORDER BY r.schema_name COLLATE "C"`, tableID, direction == catalog.OneToMany, id, schemaName)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (r catalog.Relationship, e error) {
		e = row.Scan(&r.ID, &r.SchemaName, &r.ReferencedEntity, &r.ReferencedAttribute,
			&r.ReferencingEntity, &r.ReferencingAttribute, &r.ReferencedNavigation, &r.ReferencingNavigation)
		return
	})
}
