package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

var runtimeRoleName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// Keep this allowlist explicit. A future catalog migration must intentionally
// add its runtime-readable tables here; arbitrary public tables are not grants.
var runtimeReadTables = []string{
	"business_units", "principals", "roles", "principal_roles", "group_roles", "group_teams",
	"role_grants", "role_field_grants", "account_shares", "custom_record_shares",
	"catalog_tables", "catalog_attributes", "catalog_lookup_targets",
	"catalog_choices", "catalog_choice_options", "catalog_boolean_options",
	"catalog_record_routes", "catalog_one_to_many_relationships",
	"catalog_many_to_many_relationships", "catalog_entity_keys", "catalog_entity_key_attributes",
}

type runtimeRelation struct {
	schema, name string
	write        bool
}

// GrantRuntime provisions an existing dedicated login in this database only.
// No passwords, roles or schema objects are created here. It adds the exact
// service grants atomically, rejecting elevated or unexpected effective
// rights instead of attempting to repair a shared or privileged identity.
// Run as the migration owner with the API stopped.
func (s *Store) GrantRuntime(ctx context.Context, role string) error {
	if !runtimeRoleName.MatchString(role) {
		return errors.New("expected a dedicated lowercase PostgreSQL login name")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL search_path=pg_catalog,public,pg_temp`); err != nil {
		return err
	}
	if err = grantRuntimeInTx(ctx, tx, role); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func runtimeIdentity(ctx context.Context, tx pgx.Tx, role string, self bool) (oid uint32, err error) {
	var safe bool
	err = tx.QueryRow(ctx, `SELECT r.oid, r.rolcanlogin AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
		AND ($2::boolean OR (r.rolname<>current_user::text AND r.rolname<>session_user::text))
		AND NOT EXISTS(SELECT 1 FROM pg_auth_members m WHERE m.member=r.oid OR m.roleid=r.oid)
		AND NOT EXISTS(SELECT 1 FROM pg_shdepend d WHERE d.refclassid='pg_authid'::regclass AND d.refobjid=r.oid AND d.deptype='o')
		FROM pg_roles r WHERE r.rolname=$1`, role, self).Scan(&oid, &safe)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !safe {
		return 0, errors.New("runtime login must exist, own no objects, have no role memberships or elevated attributes, and differ from the operator")
	}
	if err != nil {
		return 0, err
	}
	// PUBLIC has TEMP by default. Do not silently change other identities'
	// privileges; the database owner must explicitly revoke it on this
	// dedicated database before provisioning the service.
	err = tx.QueryRow(ctx, `SELECT NOT has_database_privilege($1::oid,current_database(),'CREATE,TEMPORARY')
		AND NOT has_database_privilege($1::oid,current_database(),'CONNECT WITH GRANT OPTION')
		AND NOT EXISTS(SELECT 1 FROM pg_namespace WHERE has_schema_privilege($1::oid,oid,'CREATE,USAGE WITH GRANT OPTION'))`, oid).Scan(&safe)
	if err != nil {
		return 0, err
	}
	if !safe {
		return 0, errors.New("runtime login has database CREATE/TEMPORARY or schema CREATE rights; revoke them before provisioning")
	}

	return oid, nil
}

func runtimeRelations(ctx context.Context, tx pgx.Tx) ([]runtimeRelation, map[uint32]runtimeRelation, error) {

	relations := make([]runtimeRelation, 0, len(runtimeReadTables)+1)
	for _, table := range runtimeReadTables {
		relations = append(relations, runtimeRelation{"public", table, false})
	}
	relations = append(relations, runtimeRelation{"public", "accounts", true}, runtimeRelation{"ldv_internal", "custom_record_identities", false})
	// Registration and bridge opt-in are migration-controlled. This is a
	// service capability, not an end-user grant. Go still authorizes each
	// operation, including denials on routes whose write opt-ins are off.
	var invalidRoute bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.catalog_record_routes r
		JOIN public.catalog_tables t ON t.id=r.table_id
		WHERE NOT `+nativeRecordTableSQL("r.relation_name", "t.primary_id")+`)`).Scan(&invalidRoute); err != nil {
		return nil, nil, err
	}
	if invalidRoute {
		return nil, nil, errors.New("invalid native record route")
	}
	rows, err := tx.Query(ctx, `SELECT relation_name FROM public.catalog_record_routes
		UNION SELECT intersect_entity_name FROM public.catalog_many_to_many_relationships WHERE allow_record_navigation
		ORDER BY 1`)
	if err != nil {
		return nil, nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		if !recordIdentifier.MatchString(name) {
			return nil, nil, errors.New("invalid registered runtime relation")
		}
		relations = append(relations, runtimeRelation{"record_data", name, true})
	}
	// Resolve exact native physical tables and form the allowlist before
	// granting. A missing or non-table route is a provisioning failure.
	allowed := make(map[uint32]runtimeRelation, len(relations))
	for _, r := range relations {
		var relOID uint32
		err = tx.QueryRow(ctx, `SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
			WHERE n.nspname=$1 AND c.relname=$2 AND `+isolatedNativeTableSQL("c"), r.schema, r.name).Scan(&relOID)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid physical runtime relation: %w", err)
		}
		allowed[relOID] = r
	}

	return relations, allowed, nil
}

func grantRuntimeInTx(ctx context.Context, tx pgx.Tx, role string) error {
	oid, err := runtimeIdentity(ctx, tx, role, false)
	if err != nil {
		return err
	}
	relations, allowed, err := runtimeRelations(ctx, tx)
	if err != nil {
		return err
	}

	ident := pgx.Identifier{role}.Sanitize()
	var database string
	if err = tx.QueryRow(ctx, `SELECT current_database()`).Scan(&database); err != nil {
		return err
	}
	for _, statement := range []string{
		"GRANT CONNECT ON DATABASE " + pgx.Identifier{database}.Sanitize() + " TO " + ident,
		"GRANT USAGE ON SCHEMA public,record_data,ldv_internal TO " + ident,
		"GRANT EXECUTE ON FUNCTION ldv_internal.lock_choice_options(uuid,integer[]),ldv_internal.lock_active_principal(uuid),ldv_internal.lock_active_group_team(uuid),ldv_internal.grant_owned_user_read_share(uuid,uuid,uuid,uuid),ldv_internal.grant_owned_team_read_share(uuid,uuid,uuid,uuid),ldv_internal.revoke_owned_read_share(uuid,uuid,uuid,uuid,boolean),ldv_internal.grant_owned_write_share(uuid,uuid,uuid,uuid,boolean),ldv_internal.grant_owned_delete_share(uuid,uuid,uuid,uuid,boolean),ldv_internal.grant_owned_assign_share(uuid,uuid,uuid,uuid,boolean),ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean),ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean),ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean),ldv_internal.grant_owned_append_share(uuid,uuid,uuid,uuid,boolean),ldv_internal.grant_owned_appendto_share(uuid,uuid,uuid,uuid,boolean),ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean,boolean,boolean),ldv_internal.serialize_owned_share_change(uuid,uuid,uuid) TO " + ident,
	} {
		if _, err = tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	for _, r := range relations {
		privileges := "SELECT"
		if r.write {
			privileges += ",INSERT,UPDATE,DELETE"
		}
		if _, err = tx.Exec(ctx, "GRANT "+privileges+" ON TABLE "+pgx.Identifier{r.schema, r.name}.Sanitize()+" TO "+ident); err != nil {
			return err
		}
	}

	return auditRuntimeACL(ctx, tx, oid, allowed)
}

func auditRuntimeACL(ctx context.Context, tx pgx.Tx, oid uint32, allowed map[uint32]runtimeRelation) error {

	// Audit effective privileges, including inherited PUBLIC and column ACLs.
	// Don't revoke potentially unrelated grants from an existing identity.
	rows, err := tx.Query(ctx, `WITH user_tables AS MATERIALIZED (
		SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE c.relkind IN ('r','p','v','m','f') AND n.nspname NOT IN ('pg_catalog','information_schema')
		AND n.nspname !~ '^pg_(toast|temp)(_|$)'
		) SELECT c.oid,
		has_table_privilege($1::oid,c.oid,'SELECT') OR has_any_column_privilege($1::oid,c.oid,'SELECT'),
		has_table_privilege($1::oid,c.oid,'SELECT'),
		has_table_privilege($1::oid,c.oid,'INSERT') AND has_table_privilege($1::oid,c.oid,'UPDATE') AND has_table_privilege($1::oid,c.oid,'DELETE'),
		has_table_privilege($1::oid,c.oid,'INSERT,UPDATE,DELETE') OR has_any_column_privilege($1::oid,c.oid,'INSERT,UPDATE'),
		has_table_privilege($1::oid,c.oid,'TRUNCATE,REFERENCES,TRIGGER,MAINTAIN,SELECT WITH GRANT OPTION,INSERT WITH GRANT OPTION,UPDATE WITH GRANT OPTION,DELETE WITH GRANT OPTION')
		OR has_any_column_privilege($1::oid,c.oid,'REFERENCES,SELECT WITH GRANT OPTION,INSERT WITH GRANT OPTION,UPDATE WITH GRANT OPTION')
		FROM user_tables c`, oid)
	if err != nil {
		return err
	}
	defer rows.Close()
	var safe bool
	for rows.Next() {
		var relOID uint32
		var read, allRead, allWrite, write, excess bool
		if err = rows.Scan(&relOID, &read, &allRead, &allWrite, &write, &excess); err != nil {
			return err
		}
		r, ok := allowed[relOID]
		if excess || !ok && (read || write) || ok && (!allRead || r.write && !allWrite || !r.write && write) {
			return errors.New("runtime login has unexpected table or column privileges")
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	// No implicit sequence privileges are needed by the UUID-based record
	// model. A migration that introduces sequence-backed defaults needs an
	// explicit privileged review rather than GRANT ON ALL SEQUENCES.
	err = tx.QueryRow(ctx, `WITH sequences AS MATERIALIZED (
		SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE c.relkind='S' AND n.nspname NOT IN ('pg_catalog','information_schema')
		) SELECT NOT EXISTS(SELECT 1 FROM sequences WHERE has_sequence_privilege($1::oid,oid,'SELECT,UPDATE,USAGE'))
		AND NOT EXISTS(SELECT 1 FROM pg_parameter_acl a WHERE has_parameter_privilege($1::oid,a.parname,'ALTER SYSTEM,SET WITH GRANT OPTION'))`, oid).Scan(&safe)
	if err != nil {
		return err
	}
	if !safe {
		return errors.New("runtime login has unexpected sequence or server configuration privileges")
	}
	err = tx.QueryRow(ctx, `SELECT has_schema_privilege($1::oid,'public','USAGE')
		AND has_schema_privilege($1::oid,'record_data','USAGE') AND has_schema_privilege($1::oid,'ldv_internal','USAGE')
		AND has_database_privilege($1::oid,current_database(),'CONNECT')`, oid).Scan(&safe)
	if err != nil {
		return err
	}
	if !safe {
		return errors.New("runtime login lacks schema usage or connect grants")
	}
	// Reject preexisting definer calls beyond the explicitly audited
	// helpers. They could otherwise bypass the table-level ACL checks.
	err = tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
		WHERE p.prosecdef AND n.nspname NOT IN ('pg_catalog','information_schema')
		AND has_schema_privilege($1::oid,n.oid,'USAGE') AND has_function_privilege($1::oid,p.oid,'EXECUTE')
		AND (p.oid NOT IN ('ldv_internal.lock_choice_options(uuid,integer[])'::regprocedure,'ldv_internal.lock_active_principal(uuid)'::regprocedure,'ldv_internal.lock_active_group_team(uuid)'::regprocedure,'ldv_internal.grant_owned_user_read_share(uuid,uuid,uuid,uuid)'::regprocedure,'ldv_internal.grant_owned_team_read_share(uuid,uuid,uuid,uuid)'::regprocedure,'ldv_internal.revoke_owned_read_share(uuid,uuid,uuid,uuid,boolean)'::regprocedure,'ldv_internal.grant_owned_write_share(uuid,uuid,uuid,uuid,boolean)'::regprocedure,'ldv_internal.grant_owned_delete_share(uuid,uuid,uuid,uuid,boolean)'::regprocedure,'ldv_internal.grant_owned_assign_share(uuid,uuid,uuid,uuid,boolean)'::regprocedure,'ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean)'::regprocedure,'ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean)'::regprocedure,'ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean)'::regprocedure,'ldv_internal.grant_owned_append_share(uuid,uuid,uuid,uuid,boolean)'::regprocedure,'ldv_internal.grant_owned_appendto_share(uuid,uuid,uuid,uuid,boolean)'::regprocedure,'ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean,boolean,boolean)'::regprocedure,'ldv_internal.serialize_owned_share_change(uuid,uuid,uuid)'::regprocedure) OR has_function_privilege($1::oid,p.oid,'EXECUTE WITH GRANT OPTION')))
		AND has_function_privilege($1::oid,'ldv_internal.lock_choice_options(uuid,integer[])','EXECUTE')
		AND has_function_privilege($1::oid,'ldv_internal.lock_active_principal(uuid)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.lock_active_group_team(uuid)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.grant_owned_user_read_share(uuid,uuid,uuid,uuid)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.grant_owned_team_read_share(uuid,uuid,uuid,uuid)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.grant_owned_write_share(uuid,uuid,uuid,uuid,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.grant_owned_delete_share(uuid,uuid,uuid,uuid,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.grant_owned_append_share(uuid,uuid,uuid,uuid,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.grant_owned_appendto_share(uuid,uuid,uuid,uuid,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean,boolean,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.grant_owned_assign_share(uuid,uuid,uuid,uuid,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.serialize_owned_share_change(uuid,uuid,uuid)','EXECUTE')
        AND has_function_privilege($1::oid,'ldv_internal.revoke_owned_read_share(uuid,uuid,uuid,uuid,boolean)','EXECUTE')`, oid).Scan(&safe)
	if err != nil {
		return err
	}
	if !safe {
		return errors.New("runtime login has missing or unexpected security-definer function privileges")
	}
	return nil
}

// ValidateRuntime refuses privileged or improperly provisioned credentials.
// It performs no grants or other writes. Serving must use a separate login.
func (s *Store) ValidateRuntime(ctx context.Context) error {
	return validateRuntimeSession(ctx, s.pool)
}

type runtimeSession interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

func validateRuntimeSession(ctx context.Context, sessionDB runtimeSession) error {
	tx, err := sessionDB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL search_path=pg_catalog,public,pg_temp`); err != nil {
		return err
	}
	var role, session string
	if err = tx.QueryRow(ctx, `SELECT current_user,session_user`).Scan(&role, &session); err != nil {
		return err
	}
	if role != session {
		return errors.New("runtime must connect directly as the dedicated login")
	}
	oid, err := runtimeIdentity(ctx, tx, role, true)
	if err != nil {
		return err
	}
	_, allowed, err := runtimeRelations(ctx, tx)
	if err != nil {
		return err
	}
	if err = auditRuntimeACL(ctx, tx, oid, allowed); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
