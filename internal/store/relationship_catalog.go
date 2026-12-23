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
		(q.TableID != "" && q.Direction != catalog.OneToMany && q.Direction != catalog.ManyToOne && q.Direction != catalog.ManyToMany) ||
		(q.Kind != "" && q.Kind != catalog.OneToManyKind && q.Kind != catalog.ManyToManyKind) {
		return nil, fmt.Errorf("invalid relationship scope")
	}
	// A unified root exposes both relationship kinds. Detect inconsistent
	// operator-defined IDs or schema names across kinds before applying any
	// filter, rather than returning an ambiguous metadata identity.
	rows, err := s.pool.Query(ctx, `WITH definitions AS (
		SELECT r.id,r.schema_name,'OneToMany' AS kind,parent.id AS table1,child.id AS table2,
			parent.logical_name AS entity1,parent.primary_id AS attribute1,r.referenced_navigation AS navigation1,
			child.logical_name AS entity2,a.logical_name AS attribute2,r.referencing_navigation AS navigation2,
			'' AS intersect_entity
		FROM catalog_one_to_many_relationships r
		JOIN catalog_attributes a ON a.id=r.referencing_attribute_id
		JOIN catalog_tables child ON child.id=a.table_id
		JOIN catalog_tables parent ON parent.id=r.referenced_table_id
		UNION ALL
		SELECT r.id,r.schema_name,'ManyToMany',e1.id,e2.id,
			e1.logical_name,r.entity1_intersect_attribute,r.entity1_navigation,
			e2.logical_name,r.entity2_intersect_attribute,r.entity2_navigation,r.intersect_entity_name
		FROM catalog_many_to_many_relationships r
		JOIN catalog_tables e1 ON e1.id=r.entity1_table_id
		JOIN catalog_tables e2 ON e2.id=r.entity2_table_id
	), checked AS (
		SELECT *,count(*) OVER (PARTITION BY id) AS same_id,
			count(*) OVER (PARTITION BY schema_name) AS same_name FROM definitions
	)
	SELECT id::text,schema_name,kind,entity1,attribute1,navigation1,entity2,attribute2,navigation2,intersect_entity,same_id,same_name
	FROM checked
	WHERE ($1='' OR CASE $2::integer
		WHEN 1 THEN kind='OneToMany' AND table1=NULLIF($1,'')::uuid
		WHEN 2 THEN kind='OneToMany' AND table2=NULLIF($1,'')::uuid
		WHEN 3 THEN kind='ManyToMany' AND (table1=NULLIF($1,'')::uuid OR table2=NULLIF($1,'')::uuid)
		ELSE false END)
	AND ($3='' OR id=NULLIF($3,'')::uuid) AND ($4='' OR schema_name=$4)
	AND ($5='' OR entity1=$5) AND ($6='' OR entity2=$6) AND ($7='' OR kind=$7)
	ORDER BY schema_name COLLATE "C"`, q.TableID, int(q.Direction), q.ID, q.SchemaName, q.Entity1, q.Entity2, q.Kind)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (r catalog.Relationship, e error) {
		var sameID, sameName int
		e = row.Scan(&r.ID, &r.SchemaName, &r.Kind, &r.Entity1, &r.Attribute1, &r.Navigation1,
			&r.Entity2, &r.Attribute2, &r.Navigation2, &r.IntersectEntity, &sameID, &sameName)
		if e == nil && (sameID != 1 || sameName != 1) {
			e = fmt.Errorf("ambiguous relationship catalog identity")
		}
		return
	})
}
