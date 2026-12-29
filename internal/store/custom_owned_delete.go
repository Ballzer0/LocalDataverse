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
