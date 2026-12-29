package store

import (
	"context"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// This first owned delete slice changes precisely one authorized row plus
// its private lifecycle/share facts. No business-data cascade, SET NULL,
// SET DEFAULT, inherited-table deletion, rewrite rule or other DELETE
// trigger is enabled until separately authorized semantics are implemented.
// The arguments are trusted SQL expressions, never caller-provided names.
func ownedDeleteConfigurationSQL(relation string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname='record_data' AND c.relname=` + relation + ` AND c.relkind='r'
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_inherits i WHERE i.inhparent=c.oid OR i.inhrelid=c.oid)
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint fk WHERE fk.contype='f' AND fk.confrelid=c.oid AND fk.confdeltype NOT IN ('a','r'))
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_rewrite r WHERE r.ev_class=c.oid)
		AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger tg WHERE tg.tgrelid=c.oid AND NOT tg.tgisinternal
			AND (tg.tgtype & 8)<>0 AND tg.tgname<>'ldv_owned_identity_row'))`
}

// Do not let a deletion of another record bypass owned row authorization
// through native FK actions, even through unregistered intermediates.
// Follow delete and update effects conservatively: SET NULL/DEFAULT may
// itself alter another referencing row through an ON UPDATE action.
// Arbitrary migration-owned business triggers remain a trust boundary.
// Work backwards from protected relations. Materialize the resulting
// unsafe delete roots once in CSDL, rather than recursing per attribute.
const deleteEffectCTEs = `WITH RECURSIVE effects(parent,child,on_delete,deletes_child) AS (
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
	), unsafe_delete_roots AS MATERIALIZED (
		SELECT DISTINCT e.parent AS id FROM effects e JOIN protected p ON p.id=e.child
		AND p.deletes=e.deletes_child WHERE e.on_delete
	)`

func safeDeleteRootSQL(schema, relation string) string {
	return `NOT EXISTS(SELECT 1 FROM unsafe_delete_roots u
		JOIN pg_catalog.pg_class c ON c.oid=u.id
		JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname=` + schema + ` AND c.relname=` + relation + `)`
}

func validateDeleteEffectsOnOwnedRoutes(ctx context.Context, tx pgx.Tx, schema, relation string) error {
	var safe bool
	err := tx.QueryRow(ctx, deleteEffectCTEs+" SELECT "+safeDeleteRootSQL("$1", "$2"), schema, relation).Scan(&safe)
	if err != nil {
		return err
	}
	if !safe {
		return fmt.Errorf("delete could mutate a user-owned record through a foreign key or inheritance")
	}
	return nil
}

// Exactly one native GUID or validated scalar alternate key and a Delete
// row scope participate in one statement. Alternate addresses additionally
// require independent key-field and row Read scope; a read share can only
// satisfy the latter, never Delete. No unscoped identity probe occurs.
// The row trigger cleans the tracked generation and shares in the same tx.
func deleteOwnedRecord(ctx context.Context, tx pgx.Tx, p security.Principal, route customRoute, entitySet, id string, alternate records.AlternateKey) error {
	if !route.ownedRead || !route.ownedLifecycle {
		return records.ErrInvalidUpdate
	}
	relation := pgx.Identifier{"record_data", route.relation}.Sanitize()
	var args []any
	var where string
	if alternate == nil {
		if !validCustomGUID(id) {
			return records.ErrInvalidUpdate
		}
		key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
		args = []any{id}
		where = key + "=$1::uuid"
	} else {
		if id != "" {
			return records.ErrInvalidAlternateKey
		}
		if !security.HasPrivilege(p, entitySet, "read") {
			return records.ErrForbidden
		}
		resolved, err := resolveAlternateKey(ctx, tx, p, route, entitySet, alternate)
		if err != nil {
			return err
		}
		// This first alternate DELETE contract is scalar-only, even if a
		// future metadata configuration admits an ordinary lookup alias.
		for _, value := range resolved.values {
			if _, lookup := value.GUID(); lookup {
				return records.ErrInvalidAlternateKey
			}
		}
		args = resolved.args
		where = "(" + resolved.predicate + ") AND " + ownedReadPredicate(p, entitySet, route, &args)
	}
	where += " AND " + ownedDeletePredicate(p, entitySet, route, &args)
	tag, err := tx.Exec(ctx, "DELETE FROM ONLY "+relation+" AS "+customRecordSource+" WHERE "+where, args...)
	if err != nil {
		return err
	}
	switch tag.RowsAffected() {
	case 0:
		return records.ErrNotFound
	case 1:
		return nil
	default:
		return fmt.Errorf("owned deletion did not affect exactly one row")
	}
}
