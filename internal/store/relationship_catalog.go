package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

var _ catalog.RelationshipReader = (*Store)(nil)

func (s *Store) Relationships(ctx context.Context, q catalog.RelationshipQuery) ([]catalog.Relationship, error) {
	if (q.TableID == "" && q.Direction != 0) ||
		(q.TableID != "" && q.Direction != catalog.OneToMany && q.Direction != catalog.ManyToOne) {
		return nil, fmt.Errorf("invalid relationship direction")
	}
	rows, err := s.pool.Query(ctx, `SELECT r.id::text,r.schema_name, parent.logical_name,parent.primary_id,
		child.logical_name,a.logical_name,r.referenced_navigation,r.referencing_navigation
		FROM catalog_one_to_many_relationships r
		JOIN catalog_attributes a ON a.id=r.referencing_attribute_id
		JOIN catalog_tables child ON child.id=a.table_id
		JOIN catalog_tables parent ON parent.id=r.referenced_table_id
		WHERE ($1='' OR CASE WHEN $2::boolean THEN parent.id=NULLIF($1,'')::uuid ELSE child.id=NULLIF($1,'')::uuid END)
		  AND ($3='' OR r.id=NULLIF($3,'')::uuid) AND ($4='' OR r.schema_name=$4)
		  AND ($5='' OR parent.logical_name=$5) AND ($6='' OR child.logical_name=$6)
		ORDER BY r.schema_name COLLATE "C"`, q.TableID, q.Direction == catalog.OneToMany, q.ID, q.SchemaName, q.ReferencedEntity, q.ReferencingEntity)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (r catalog.Relationship, e error) {
		e = row.Scan(&r.ID, &r.SchemaName, &r.ReferencedEntity, &r.ReferencedAttribute,
			&r.ReferencingEntity, &r.ReferencingAttribute, &r.ReferencedNavigation, &r.ReferencingNavigation)
		return
	})
}
