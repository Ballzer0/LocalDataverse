package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRuntimeGrantsDedicatedLogin(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var entropy [16]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		t.Fatal(err)
	}
	role := "ldv_grants_" + hex.EncodeToString(entropy[:8])
	password := hex.EncodeToString(entropy[:])
	ident := pgx.Identifier{role}.Sanitize()
	exec("CREATE ROLE " + ident + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '" + password + "'")
	defer func() { exec("DROP OWNED BY " + ident); exec("DROP ROLE " + ident) }()
	var database, operator string
	if err = s.pool.QueryRow(ctx, `SELECT current_database(),current_user`).Scan(&database, &operator); err != nil {
		t.Fatal(err)
	}
	dbIdent := pgx.Identifier{database}.Sanitize()
	// No implicit revocation of PUBLIC rights. An operator explicitly opts
	// into dedicated-database hardening; restore the original test state.
	var publicTemp bool
	if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_database d, LATERAL aclexplode(COALESCE(d.datacl,acldefault('d',d.datdba))) a
		WHERE d.datname=current_database() AND a.grantee=0 AND a.privilege_type='TEMPORARY')`).Scan(&publicTemp); err != nil {
		t.Fatal(err)
	}
	if publicTemp {
		if err = s.GrantRuntime(ctx, role); err == nil {
			t.Fatal("unrestricted temporary DDL accepted")
		}
		exec("REVOKE TEMPORARY ON DATABASE " + dbIdent + " FROM PUBLIC")
		defer exec("GRANT TEMPORARY ON DATABASE " + dbIdent + " TO PUBLIC")
	}
	for _, bad := range []string{operator, "missing_runtime_fixture_role", "malicious;DROP TABLE accounts"} {
		if err = s.GrantRuntime(ctx, bad); err == nil {
			t.Fatalf("unsafe login accepted: %q", bad)
		}
	}
	exec("GRANT " + ident + " TO " + pgx.Identifier{operator}.Sanitize())
	if err = s.GrantRuntime(ctx, role); err == nil {
		t.Fatal("shared runtime role accepted")
	}
	exec("REVOKE " + ident + " FROM " + pgx.Identifier{operator}.Sanitize())

	const table = "7a0a4321-cb72-42c8-9c03-dbafa4123001"
	const unit = "7a0a4321-cb72-42c8-9c03-dbafa4123002"
	const principal = "7a0a4321-cb72-42c8-9c03-dbafa4123003"
	exec(`CREATE TABLE record_data.runtime_grants_rows(id uuid PRIMARY KEY DEFAULT gen_random_uuid(),title text)`)
	exec(`CREATE TABLE record_data.runtime_grants_private(id uuid PRIMARY KEY)`)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES($1,'runtime_grants_row','RuntimeGrantsRow','runtime_grants_rows','id','title','OrganizationOwned','runtime_grants_rows')`, table)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured,allow_custom_create,allow_custom_update) VALUES
		(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true,false,false,false),
		(gen_random_uuid(),$1,'title','Title','String',false,false,true,true)`, table)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_create,allow_update,allow_delete) VALUES($1,'runtime_grants_rows',true,true,true)`, table)
	exec(`CREATE TABLE record_data.runtime_grants_bridge(left_id uuid REFERENCES record_data.runtime_grants_rows(id),right_id uuid REFERENCES record_data.runtime_grants_rows(id),PRIMARY KEY(left_id,right_id))`)
	const bridge = "7a0a4321-cb72-42c8-9c03-dbafa4123004"
	exec(`INSERT INTO catalog_many_to_many_relationships(id,schema_name,entity1_table_id,entity2_table_id,entity1_intersect_attribute,entity2_intersect_attribute,entity1_navigation,entity2_navigation,intersect_entity_name,allow_record_navigation,allow_reference_write)
		VALUES($1,'RuntimeGrantsBridge',$2,$2,'left_id','right_id','outgoing','incoming','runtime_grants_bridge',true,true)`, bridge, table)
	exec(`INSERT INTO business_units(id) VALUES($1)`, unit)
	exec(`INSERT INTO principals(id,business_unit) VALUES($1,$2)`, principal, unit)
	exec(`INSERT INTO principal_roles VALUES($1,'systemadministrator')`, principal)
	defer func() {
		exec(`DELETE FROM accounts WHERE owner_id=$1`, principal)
		exec(`DELETE FROM principal_roles WHERE principal_id=$1`, principal)
		exec(`DELETE FROM principals WHERE id=$1`, principal)
		exec(`DELETE FROM business_units WHERE id=$1`, unit)
		exec(`DELETE FROM catalog_many_to_many_relationships WHERE id=$1`, bridge)
		exec(`DROP TABLE record_data.runtime_grants_bridge`)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.runtime_grants_rows,record_data.runtime_grants_private`)
	}()
	exec(`CREATE TABLE record_data.runtime_grants_inherited () INHERITS (record_data.runtime_grants_rows)`)
	if err = s.GrantRuntime(ctx, role); err == nil {
		t.Fatal("inherited registered runtime route accepted")
	}
	exec(`DROP TABLE record_data.runtime_grants_inherited`)
	exec(`CREATE TABLE record_data.runtime_grants_inherited_edge () INHERITS (record_data.runtime_grants_bridge)`)
	if err = s.GrantRuntime(ctx, role); err == nil {
		t.Fatal("inherited private bridge accepted")
	}
	exec(`DROP TABLE record_data.runtime_grants_inherited_edge`)
	cleanupLifecycle := setupOwnedLifecycleFixture(t, ctx, s, principal, unit)
	defer cleanupLifecycle()
	// Preexisting column-level grants and unrelated data grants must fail,
	// and even the ordinary service grants must roll back.
	exec("GRANT UPDATE(active) ON public.principals TO " + ident)
	if err = s.GrantRuntime(ctx, role); err == nil {
		t.Fatal("catalog/policy write accepted")
	}
	var has bool
	if err = s.pool.QueryRow(ctx, `SELECT has_table_privilege($1,'public.accounts','SELECT')`, role).Scan(&has); err != nil || has {
		t.Fatalf("partial grants leaked: %t %v", has, err)
	}
	exec("REVOKE UPDATE(active) ON public.principals FROM " + ident)
	exec("GRANT SELECT ON record_data.runtime_grants_private TO " + ident)
	if err = s.GrantRuntime(ctx, role); err == nil {
		t.Fatal("unregistered table grant accepted")
	}
	exec("REVOKE SELECT ON record_data.runtime_grants_private FROM " + ident)
	// Even catalog-adjacent sequence or grant-option rights are rejected.
	exec(`CREATE SEQUENCE record_data.runtime_grants_sequence`)
	defer exec(`DROP SEQUENCE record_data.runtime_grants_sequence`)
	exec("GRANT USAGE ON SEQUENCE record_data.runtime_grants_sequence TO " + ident)
	if err = s.GrantRuntime(ctx, role); err == nil {
		t.Fatal("unexpected sequence grant accepted")
	}
	exec("REVOKE USAGE ON SEQUENCE record_data.runtime_grants_sequence FROM " + ident)
	exec("GRANT SELECT ON public.principals TO " + ident + " WITH GRANT OPTION")
	if err = s.GrantRuntime(ctx, role); err == nil {
		t.Fatal("unexpected delegation privilege accepted")
	}
	exec("REVOKE ALL ON public.principals FROM " + ident)
	exec(`CREATE FUNCTION public.runtime_grants_unsafe() RETURNS integer LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'`)
	defer exec(`DROP FUNCTION public.runtime_grants_unsafe()`)
	if err = s.GrantRuntime(ctx, role); err == nil {
		t.Fatal("unexpected definer function accepted")
	}
	exec(`REVOKE ALL ON FUNCTION public.runtime_grants_unsafe() FROM PUBLIC`)
	for i := 0; i < 2; i++ {
		if err = s.GrantRuntime(ctx, role); err != nil {
			t.Fatalf("provision %d: %v", i, err)
		}
	}
	// Connect as the real login, not SET ROLE inside an operator session.
	// The disposable server may use trust auth; the session and effective
	// identity must both be the restricted login regardless of auth method.
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User = role
	cfg.ConnConfig.Password = password
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var session, effective string
	if err = pool.QueryRow(ctx, `SELECT session_user,current_user`).Scan(&session, &effective); err != nil || session != role || effective != role {
		t.Fatalf("incorrect runtime session identity: %s %s %v", session, effective, err)
	}
	restricted := &Store{pool: pool}
	// Upgraded runtime must explicitly provision the new narrow lock.
	exec("REVOKE EXECUTE ON FUNCTION ldv_internal.lock_active_group_team(uuid) FROM " + ident)
	if err = restricted.ValidateRuntime(ctx); err == nil {
		t.Fatal("missing team-lock grant accepted")
	}
	if err = s.GrantRuntime(ctx, role); err != nil {
		t.Fatal(err)
	}
	if err = restricted.ValidateRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	exec("GRANT EXECUTE ON FUNCTION ldv_internal.lock_active_group_team(uuid) TO " + ident + " WITH GRANT OPTION")
	if err = restricted.ValidateRuntime(ctx); err == nil {
		t.Fatal("team-lock delegation accepted")
	}
	exec("REVOKE GRANT OPTION FOR EXECUTE ON FUNCTION ldv_internal.lock_active_group_team(uuid) FROM " + ident)
	if err = restricted.ValidateRuntime(ctx); err != nil {
		t.Fatal(err)
	}

	for _, funcName := range []string{"ldv_internal.grant_owned_user_read_share(uuid,uuid,uuid,uuid)", "ldv_internal.grant_owned_team_read_share(uuid,uuid,uuid,uuid)", "ldv_internal.revoke_owned_read_share(uuid,uuid,uuid,uuid,boolean)", "ldv_internal.grant_owned_write_share(uuid,uuid,uuid,uuid,boolean)", "ldv_internal.grant_owned_delete_share(uuid,uuid,uuid,uuid,boolean)", "ldv_internal.grant_owned_assign_share(uuid,uuid,uuid,uuid,boolean)", "ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean)", "ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean)", "ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean)", "ldv_internal.grant_owned_append_share(uuid,uuid,uuid,uuid,boolean)", "ldv_internal.grant_owned_appendto_share(uuid,uuid,uuid,uuid,boolean)", "ldv_internal.prune_owned_share(uuid,uuid,uuid,uuid,boolean,boolean,boolean,boolean,boolean,boolean,boolean)", "ldv_internal.serialize_owned_share_change(uuid,uuid,uuid)"} {
		exec("REVOKE EXECUTE ON FUNCTION " + funcName + " FROM " + ident)
		if err = restricted.ValidateRuntime(ctx); err == nil {
			t.Fatal("missing read-share helper grant accepted")
		}
		if err = s.GrantRuntime(ctx, role); err != nil {
			t.Fatal(err)
		}
		exec("GRANT EXECUTE ON FUNCTION " + funcName + " TO " + ident + " WITH GRANT OPTION")
		if err = restricted.ValidateRuntime(ctx); err == nil {
			t.Fatal("share-helper delegation accepted")
		}
		exec("REVOKE GRANT OPTION FOR EXECUTE ON FUNCTION " + funcName + " FROM " + ident)
		if err = restricted.ValidateRuntime(ctx); err != nil {
			t.Fatal(err)
		}
	}

	p, err := restricted.Principal(ctx, principal, nil)
	if err != nil || !p.Admin {
		t.Fatalf("runtime principal: %v", err)
	}
	account, err := restricted.CreateAccount(ctx, p, "runtime account", nil)
	if err != nil || account.ID == "" {
		t.Fatalf("runtime account create: %v", err)
	}
	id, err := restricted.CreateCustomRecord(ctx, p, "runtime_grants_rows", records.RecordUpdate{Fields: map[string]records.Scalar{"title": records.TextValue("first")}})
	if err != nil || id == "" {
		t.Fatalf("runtime custom create: %v", err)
	}
	if err = restricted.UpdateCustomRecord(ctx, p, "runtime_grants_rows", id, records.RecordUpdate{Fields: map[string]records.Scalar{"title": records.TextValue("second")}}, nil); err != nil {
		t.Fatalf("runtime update: %v", err)
	}
	row, err := restricted.CustomRecord(ctx, p, "runtime_grants_rows", id, nil)
	if err != nil || row.Values["title"].Value() != "second" {
		t.Fatalf("runtime read: %+v %v", row, err)
	}
	// Registered private bridge gets service data rights; unregistered
	// relations do not. Route-specific access remains the Go policy's job.
	if _, err = pool.Exec(ctx, `INSERT INTO record_data.runtime_grants_bridge(left_id,right_id) VALUES($1,$1)`, id); err != nil {
		t.Fatalf("bridge grant missing: %v", err)
	}
	if _, err = pool.Exec(ctx, `DELETE FROM record_data.runtime_grants_bridge WHERE left_id=$1`, id); err != nil {
		t.Fatalf("bridge delete grant missing: %v", err)
	}
	if err = restricted.DeleteCustomRecord(ctx, p, "runtime_grants_rows", id, nil); err != nil {
		t.Fatalf("runtime delete: %v", err)
	}
	if _, err = pool.Exec(ctx, "SELECT * FROM public.custom_record_shares"); err != nil {
		t.Fatalf("runtime share read: %v", err)
	}
	for _, q := range []string{
		"INSERT INTO public.custom_record_shares(table_id,record_id,grantee_id,operation) VALUES(gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),'read')",
		"UPDATE public.custom_record_shares SET operation='read'", "DELETE FROM public.custom_record_shares",
		"CREATE TEMP TABLE unsafe(id int)", "CREATE SCHEMA unsafe", "CREATE TABLE public.unsafe(id int)",
		"CREATE TABLE record_data.unsafe(id int)", "ALTER TABLE record_data.runtime_grants_rows ADD COLUMN unsafe int",
		"INSERT INTO public.group_teams(id,entra_group_id,business_unit,name) VALUES(gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),'denied')",
		"UPDATE public.group_teams SET active=false", "DELETE FROM public.group_teams", "TRUNCATE public.group_teams",
		"UPDATE public.principals SET active=false", "UPDATE public.catalog_attributes SET allow_custom_update=true",
		"DELETE FROM public.role_grants", "SELECT * FROM record_data.runtime_grants_private", "TRUNCATE public.accounts",
		"UPDATE public.schema_migrations SET dirty=true",
	} {
		_, err = pool.Exec(ctx, q)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("runtime statement not denied: %s: %v", q, err)
		}
	}
	testOwnedLifecycleRuntime(t, ctx, s, restricted, principal, unit)
	testGroupTeamRuntime(t, ctx, s, restricted, unit)
	if err = restricted.BootstrapAdmin(ctx, principal); err == nil || strings.Contains(err.Error(), password) {
		t.Fatal("runtime operator bootstrap accepted or leaked password")
	}
}
