package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Prevent native FK and inheritance effects from crossing authorization
// boundaries, even through unregistered intermediate tables. Walk backwards
// from protected relations, tracking whether an effect deletes or updates
// the child. Delete SET NULL/DEFAULT can lead to further UPDATE effects.
// This conservative relation-level graph does not interpret trigger code
// or depend on caller-supplied columns. Materialize once for CSDL.
const recordEffectCTEs = `WITH RECURSIVE effects(parent,child,on_delete,deletes_child) AS (
		SELECT confrelid,conrelid,true,confdeltype='c' FROM pg_catalog.pg_constraint
			WHERE contype='f' AND confdeltype IN ('c','n','d')
		UNION SELECT confrelid,conrelid,false,false FROM pg_catalog.pg_constraint
			WHERE contype='f' AND confupdtype IN ('c','n','d')
		UNION SELECT inhparent,inhrelid,true,true FROM pg_catalog.pg_inherits
		UNION SELECT inhparent,inhrelid,false,false FROM pg_catalog.pg_inherits
	), protected(id,deletes) AS (
		SELECT c.oid,v.deletes FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		LEFT JOIN public.catalog_record_routes r ON n.nspname='record_data' AND r.relation_name=c.relname
		LEFT JOIN public.catalog_tables t ON t.id=r.table_id
		CROSS JOIN (VALUES(true),(false)) v(deletes)
		WHERE (n.nspname='record_data' AND t.ownership='UserOwned')
			OR (n.nspname='public' AND c.relname='accounts')
		UNION SELECT e.parent,e.on_delete FROM effects e JOIN protected p
			ON p.id=e.child AND p.deletes=e.deletes_child
	), unsafe_effect_roots AS MATERIALIZED (
		SELECT DISTINCT e.parent AS id,e.on_delete AS deletes FROM effects e JOIN protected p ON p.id=e.child
		AND p.deletes=e.deletes_child
	)`

// schema and relation are trusted SQL expressions, not request input.
func safeRecordEffectRootSQL(schema, relation string, deletes bool) string {
	effect := "false"
	if deletes {
		effect = "true"
	}
	return `NOT EXISTS(SELECT 1 FROM unsafe_effect_roots u
		JOIN pg_catalog.pg_class c ON c.oid=u.id
		JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE u.deletes=` + effect + ` AND n.nspname=` + schema + ` AND c.relname=` + relation + `)`
}

func validateRecordEffectsOnOwnedRoutes(ctx context.Context, tx pgx.Tx, schema, relation string, deletes bool) error {
	var safe bool
	err := tx.QueryRow(ctx, recordEffectCTEs+" SELECT "+safeRecordEffectRootSQL("$1", "$2", deletes), schema, relation).Scan(&safe)
	if err != nil {
		return err
	}
	if !safe {
		return fmt.Errorf("mutation could affect a user-owned record through a foreign key or inheritance")
	}
	return nil
}
