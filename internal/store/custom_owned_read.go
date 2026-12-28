package store

import (
	"fmt"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// A reviewed migration supplies three private native UUID ownership columns.
// They are not legal logical record property names. Require a physical table
// with the expected types and nullability before execution or advertisement.
func ownedReadConfigurationSQL(relation, primary string) string {
	return `EXISTS(SELECT 1 FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname='record_data' AND c.relname=` + relation + ` AND c.relkind='r'
		AND EXISTS (SELECT 1 FROM pg_catalog.pg_attribute pk JOIN pg_catalog.pg_constraint k
			ON k.conrelid=pk.attrelid AND k.contype='p' AND k.conkey=ARRAY[pk.attnum]
			WHERE pk.attrelid=c.oid AND pk.attname=` + primary + `
			AND pk.atttypid='pg_catalog.uuid'::regtype AND pk.attnotnull AND NOT pk.attisdropped)
		AND (SELECT count(*) FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid
		AND a.attnum>0 AND NOT a.attisdropped AND a.attgenerated='' AND a.atttypid='pg_catalog.uuid'::regtype
		AND ((a.attname='_ldv_business_unit' AND a.attnotnull) OR
		(a.attname IN ('_ldv_owner_id','_ldv_owner_team') AND NOT a.attnotnull)))=3)`
}

// ownedReadPredicate uses the same local policy grant applicability as Can.
// It never fetches unauthorized row values or uses a client-provided owner
// or BU. Missing, double or orphaned owner/BU facts fail closed even for an
// administrator. The signed group ID supplies team membership; the explicit
// stored owning BU can differ from the owner's home unit.
func ownedReadPredicate(p security.Principal, entity string, route customRoute, args *[]any) string {
	const owner = customRecordSource + `._ldv_owner_id`
	const team = customRecordSource + `._ldv_owner_team`
	const bu = customRecordSource + `._ldv_business_unit`
	const valid = "((" + owner + " IS NULL) <> (" + team + " IS NULL)) AND EXISTS(SELECT 1 FROM public.business_units b WHERE b.id=" + bu + ") AND (" + owner + " IS NULL OR EXISTS(SELECT 1 FROM public.principals u WHERE u.id=" + owner + "))"
	scope := security.ScopeForRead(p, entity)
	if !scope.Granted {
		return "FALSE"
	}
	if scope.Global {
		return "(" + valid + ")"
	}
	bind := func(value any) string { *args = append(*args, value); return fmt.Sprintf("$%d", len(*args)) }
	var classes []string
	if scope.Own {
		classes = append(classes, owner+"::text="+bind(p.ID)+"::text")
	}
	if len(scope.OwnerTeams) > 0 {
		classes = append(classes, team+"::text=ANY("+bind(scope.OwnerTeams)+"::text[])")
	}
	if len(scope.LocalUnits) > 0 {
		classes = append(classes, bu+"::text=ANY("+bind(scope.LocalUnits)+"::text[])")
	}
	if len(scope.DeepUnits) > 0 {
		classes = append(classes, bu+" IN (WITH RECURSIVE descendants(id) AS (SELECT id FROM public.business_units WHERE id::text=ANY("+bind(scope.DeepUnits)+"::text[]) UNION SELECT child.id FROM public.business_units child JOIN descendants parent ON child.parent_id=parent.id) SELECT id FROM descendants)")
	}
	if scope.Shared {
		// A share is scoped to the immutable catalog table ID and native
		// record key, never just the GUID or a caller-controlled alias.
		grantee := "(NOT sh.grantee_is_team AND sh.grantee_id::text=" + bind(p.ID) + "::text)"
		if len(p.Teams) > 0 {
			grantee += " OR (sh.grantee_is_team AND sh.grantee_id::text=ANY(" + bind(p.Teams) + "::text[]))"
		}
		key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
		classes = append(classes, "EXISTS(SELECT 1 FROM public.custom_record_shares sh WHERE sh.table_id="+bind(route.tableID)+"::uuid AND sh.record_id="+key+" AND sh.operation='read' AND ("+grantee+"))")
	}
	if len(classes) == 0 {
		return "FALSE"
	}
	return "(" + valid + " AND (" + strings.Join(classes, " OR ") + "))"
}
