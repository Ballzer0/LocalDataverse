package store

import (
	"context"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
	"github.com/jackc/pgx/v5"
)

var _ catalog.EntityKeyReader = (*Store)(nil)

// Use one set-oriented query for keyed reads and collection expansion.
// The key's members must belong to its table (enforced by composite FKs).
// Reject incomplete/secured/unsupported definitions instead of advertising
// an invalid key. Index status is only a physical uniqueness observation,
// not a promise that alternate-key record routing is implemented.
func (s *Store) EntityKeys(ctx context.Context, q catalog.EntityKeyQuery) ([]catalog.EntityKey, error) {
	return loadEntityKeys(ctx, s.pool, q)
}

type entityKeyQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func loadEntityKeys(ctx context.Context, db entityKeyQuerier, q catalog.EntityKeyQuery) ([]catalog.EntityKey, error) {
	rows, err := db.Query(ctx, `WITH definitions AS (
        SELECT k.id,k.table_id,t.logical_name AS entity_name,k.logical_name,k.schema_name,k.display_name,
            r.relation_name,
            ARRAY(SELECT a.logical_name FROM catalog_entity_key_attributes m JOIN catalog_attributes a ON a.id=m.attribute_id
                WHERE m.key_id=k.id ORDER BY m.position) AS members,
            (SELECT count(*)>0 AND max(m.position)=count(*) AND bool_and(NOT a.is_secured AND NOT a.is_primary_id
                AND a.attribute_type IN ('String','Decimal','Integer','DateTime','Lookup','Picklist'))
             FROM catalog_entity_key_attributes m JOIN catalog_attributes a ON a.id=m.attribute_id
             WHERE m.key_id=k.id) AS valid
        FROM catalog_entity_keys k JOIN catalog_tables t ON t.id=k.table_id
        LEFT JOIN catalog_record_routes r ON r.table_id=k.table_id
        WHERE k.table_id=ANY($1::uuid[]) AND ($2='' OR k.id=NULLIF($2,'')::uuid)
            AND ($3='' OR k.logical_name=$3) AND ($4='' OR k.schema_name=$4)
    )
    SELECT id::text,table_id::text,entity_name,logical_name,schema_name,display_name,members,COALESCE(valid,false),
        CASE WHEN relation_name IS NULL THEN 'Pending' WHEN EXISTS (
            SELECT 1 FROM pg_catalog.pg_class c
            JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
            JOIN pg_catalog.pg_constraint u ON u.conrelid=c.oid
            JOIN pg_catalog.pg_index i ON i.indexrelid=u.conindid
            WHERE n.nspname='record_data' AND c.relname=d.relation_name
                AND u.contype='u' AND u.convalidated AND NOT u.condeferrable
                AND i.indisunique AND i.indisvalid AND i.indisready AND i.indislive
                AND i.indpred IS NULL AND i.indexprs IS NULL
                AND cardinality(u.conkey)=cardinality(d.members)
                AND ARRAY(SELECT a.attname::text FROM pg_catalog.pg_attribute a
                    WHERE a.attrelid=c.oid AND a.attnum=ANY(u.conkey) AND NOT a.attisdropped
                    ORDER BY a.attname::text COLLATE "C")
                    = ARRAY(SELECT m FROM unnest(d.members) m ORDER BY m COLLATE "C")
        ) THEN 'Active' ELSE 'Failed' END
        FROM definitions d ORDER BY entity_name COLLATE "C",schema_name COLLATE "C"`, q.TableIDs, q.ID, q.LogicalName, q.SchemaName)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (k catalog.EntityKey, err error) {
		var valid bool
		err = row.Scan(&k.ID, &k.TableID, &k.EntityLogicalName, &k.LogicalName, &k.SchemaName, &k.DisplayName, &k.Attributes, &valid, &k.IndexStatus)
		if err == nil && !valid {
			err = fmt.Errorf("invalid alternate key catalog definition")
		}
		return
	})
}
