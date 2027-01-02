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
		WHERE n.nspname='record_data' AND c.relname=` + relation + ` AND ` + isolatedNativeTableSQL("c") + `
		AND ` + nativeGUIDPrimarySQL("c", primary) + `
		AND (SELECT count(*) FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid
		AND a.attnum>0 AND NOT a.attisdropped AND a.attgenerated='' AND a.atttypid='pg_catalog.uuid'::regtype
		AND ((a.attname='_ldv_business_unit' AND a.attnotnull) OR
		(a.attname IN ('_ldv_owner_id','_ldv_owner_team') AND NOT a.attnotnull)))=3
		AND (NOT EXISTS(SELECT 1 FROM public.catalog_record_routes r
		    WHERE r.relation_name=c.relname AND r.allow_owned_lifecycle)
		    OR ` + ownedLifecycleTriggersSQL("c.oid") + `)
        AND (NOT EXISTS(SELECT 1 FROM public.catalog_record_routes vr WHERE vr.relation_name=c.relname AND vr.allow_owned_version)
            OR ` + ownedVersionConfigurationSQL("c.oid") + `))`
}

// Require the exact always-enabled, unconditional row and truncate triggers.
// A disabled, column-specific, filtered or replaced trigger cannot support
// a tracked route. The catalog checks are shared by CSDL and execution.
func ownedLifecycleTriggersSQL(relationOID string) string {
	return `(SELECT count(*)=2 FROM pg_catalog.pg_trigger tg
	    WHERE tg.tgrelid=` + relationOID + `
	    AND tg.tgfoid='ldv_internal.track_owned_identity()'::regprocedure
	    AND NOT tg.tgisinternal AND tg.tgenabled='A' AND tg.tgnargs=0
	    AND tg.tgattr=''::int2vector AND tg.tgqual IS NULL
	    AND tg.tgoldtable IS NULL AND tg.tgnewtable IS NULL
	    AND ((tg.tgname='ldv_owned_identity_row' AND tg.tgtype=29)
	      OR (tg.tgname='ldv_owned_identity_truncate' AND tg.tgtype=34)))`
}

// ownedReadPredicate uses the same local policy grant applicability as Can.
// It never fetches unauthorized row values or uses a client-provided owner
// or BU. Missing, double or orphaned owner/BU facts fail closed even for an
// administrator. The signed group ID supplies team membership; the explicit
// stored owning BU can differ from the owner's home unit.
func ownedReadPredicate(p security.Principal, entity string, route customRoute, args *[]any) string {
	return ownedRowPredicate(p, route, security.ScopeForRead(p, entity), args)
}

func ownedDeletePredicate(p security.Principal, entity string, route customRoute, args *[]any) string {
	scope := security.ScopeForDelete(p, entity)
	if route.deleteShares && route.ownedLifecycle && route.registeredTeams {
		scope = security.ScopeForSharedDelete(p, entity)
	}
	return ownedRowPredicate(p, route, scope, args)
}

func ownedWritePredicate(p security.Principal, entity string, route customRoute, args *[]any) string {
	return ownedRowPredicate(p, route, security.ScopeForWrite(p, entity), args)
}

// Scalar updates are the only route that may consume a Write share
// in this slice. Assignment and future relationship effects keep
// their existing independent ordinary Write dependencies.
func ownedScalarWritePredicate(p security.Principal, entity string, route customRoute, args *[]any) string {
	scope := security.ScopeForWrite(p, entity)
	if route.writeShares && route.ownedLifecycle && route.registeredTeams {
		scope = security.ScopeForScalarWrite(p, entity)
	}
	return ownedRowPredicate(p, route, scope, args)
}

// A directional share never supplies underlying table privilege or
// ordinary Write. Require exact tracked and revocable endpoint configuration.
func ownedAppendPredicate(p security.Principal, entity string, route customRoute, args *[]any) string {
	scope := security.ScopeForAppend(p, entity)
	if route.appendShares && route.ownedLifecycle && route.registeredTeams && route.revokeRead {
		scope = security.ScopeForSharedAppend(p, entity)
	}
	return ownedRowPredicate(p, route, scope, args)
}

func ownedAppendToPredicate(p security.Principal, entity string, route customRoute, args *[]any) string {
	scope := security.ScopeForAppendTo(p, entity)
	if route.appendToShares && route.ownedLifecycle && route.registeredTeams && route.revokeRead {
		scope = security.ScopeForSharedAppendTo(p, entity)
	}
	return ownedRowPredicate(p, route, scope, args)
}

func ownedRowPredicate(p security.Principal, route customRoute, scope security.RowScope, args *[]any) string {
	const owner = customRecordSource + `._ldv_owner_id`
	const team = customRecordSource + `._ldv_owner_team`
	const bu = customRecordSource + `._ldv_business_unit`
	valid := "((" + owner + " IS NULL) <> (" + team + " IS NULL)) AND EXISTS(SELECT 1 FROM public.business_units b WHERE b.id=" + bu + ") AND (" + owner + " IS NULL OR EXISTS(SELECT 1 FROM public.principals u WHERE u.id=" + owner + "))"
	// A tracked route can require actual registered owner team IDs.
	// Inactive owners remain valid record identities for independently
	// authorized users; their membership grants are not active.
	if route.registeredTeams {
		valid += " AND (" + team + " IS NULL OR EXISTS(SELECT 1 FROM public.group_teams gt WHERE gt.id=" + team + "))"
	}
	if !scope.Granted {
		return "FALSE"
	}
	if route.ownedLifecycle {
		*args = append(*args, route.tableID)
		key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
		valid += fmt.Sprintf(" AND EXISTS(SELECT 1 FROM ldv_internal.custom_record_identities ri WHERE ri.table_id=$%d::uuid AND ri.record_id=%s)", len(*args), key)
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
		teamScope := team + "::text=ANY(" + bind(scope.OwnerTeams) + "::text[])"
		if route.registeredTeams {
			teamScope += " AND EXISTS(SELECT 1 FROM public.group_teams gt WHERE gt.id=" + team + " AND gt.active)"
		}
		classes = append(classes, "("+teamScope+")")
	}
	if len(scope.LocalUnits) > 0 {
		classes = append(classes, bu+"::text=ANY("+bind(scope.LocalUnits)+"::text[])")
	}
	if len(scope.DeepUnits) > 0 {
		classes = append(classes, bu+" IN (WITH RECURSIVE descendants(id) AS (SELECT id FROM public.business_units WHERE id::text=ANY("+bind(scope.DeepUnits)+"::text[]) UNION SELECT child.id FROM public.business_units child JOIN descendants parent ON child.parent_id=parent.id) SELECT id FROM descendants)")
	}
	if scope.ShareOperation == "read" || (route.ownedLifecycle && route.registeredTeams &&
		((scope.ShareOperation == "write" && route.writeShares) || (scope.ShareOperation == "delete" && route.deleteShares) || (scope.ShareOperation == "assign" && route.assignShares) ||
			(scope.ShareOperation == "append" && route.appendShares && route.revokeRead) || (scope.ShareOperation == "appendto" && route.appendToShares && route.revokeRead))) {
		// A share is scoped to the immutable catalog table ID and native
		// record key, never just the GUID or a caller-controlled alias.
		grantee := "(NOT sh.grantee_is_team AND sh.grantee_id::text=" + bind(p.ID) + "::text)"
		if len(p.Teams) > 0 {
			teamShare := "sh.grantee_is_team AND sh.grantee_id::text=ANY(" + bind(p.Teams) + "::text[])"
			if route.registeredTeams {
				teamShare += " AND EXISTS(SELECT 1 FROM public.group_teams gt WHERE gt.id=sh.grantee_id AND gt.active)"
			}
			grantee += " OR (" + teamShare + ")"
		}
		key := pgx.Identifier{customRecordSource, route.primary}.Sanitize()
		share := "EXISTS(SELECT 1 FROM public.custom_record_shares sh WHERE sh.table_id=" + bind(route.tableID) + "::uuid AND sh.record_id=" + key + " AND sh.operation=" + bind(scope.ShareOperation) + "::text AND (" + grantee + ")"
		if route.ownedLifecycle {
			share += " AND sh.lifecycle AND EXISTS(SELECT 1 FROM ldv_internal.custom_record_identities ri WHERE ri.table_id=sh.table_id AND ri.record_id=sh.record_id AND ri.generation_id=sh.lifecycle_generation)"
		}
		classes = append(classes, share+")")
	}
	if len(classes) == 0 {
		return "(" + valid + " AND FALSE)"
	}
	return "(" + valid + " AND (" + strings.Join(classes, " OR ") + "))"
}
