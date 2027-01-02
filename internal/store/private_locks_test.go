package store

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Uses a restricted effective PostgreSQL role to exercise the real
// application calls, not a mock of locking or table permissions.
func TestPrivateCatalogLocksUnderRestrictedRole(t *testing.T) {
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
	const role = "ldv_lock_fixture_actor"
	const choice = "740c09a1-2331-4dd5-8e99-23e525616101"
	const unit = "740c09a1-2331-4dd5-8e99-23e525616102"
	const principal = "740c09a1-2331-4dd5-8e99-23e525616103"
	const inactive = "740c09a1-2331-4dd5-8e99-23e525616104"
	const table = "740c09a1-2331-4dd5-8e99-23e525616105"
	const team = "740c09a1-2331-4dd5-8e99-23e525616106"
	const group = "740c09a1-2331-4dd5-8e99-23e525616107"
	const disabledTeam = "740c09a1-2331-4dd5-8e99-23e525616108"
	exec("CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS")
	defer func() {
		exec("DROP OWNED BY " + role)
		exec("DROP ROLE " + role)
	}()
	exec(`INSERT INTO business_units(id) VALUES($1)`, unit)
	exec(`INSERT INTO principals(id,business_unit,active) VALUES($1,$3,true),($2,$3,false)`, principal, inactive, unit)
	exec(`INSERT INTO principal_roles VALUES($1,'systemadministrator')`, principal)
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name,active) VALUES($1,$2,$3,'Lock fixture team',true),($4,$4,$3,'Inactive fixture team',false)`, team, group, unit, disabledTeam)
	exec(`INSERT INTO catalog_choices(id,name) VALUES($1,'private_lock_fixture')`, choice)
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position) VALUES($1,1,0),($1,2,1),($1,3,2)`, choice)
	defer func() {
		exec(`DELETE FROM accounts WHERE owner_id=$1`, principal)
		exec(`DELETE FROM principal_roles WHERE principal_id=$1`, principal)
		exec(`DELETE FROM principals WHERE id IN ($1,$2)`, principal, inactive)
		// Disposable operator cleanup; normal runtime cannot remove identities.
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, q := range []string{`ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`, `DELETE FROM group_teams WHERE id IN ('` + team + `','` + disabledTeam + `')`, `ALTER TABLE group_teams ENABLE ALWAYS TRIGGER ldv_group_team_identity`} {
			if _, err = tx.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		exec(`DELETE FROM business_units WHERE id=$1`, unit)
		exec(`DELETE FROM catalog_choices WHERE id=$1`, choice)
	}()
	// One synthetic route uses both primitive choice write representations.
	exec(`CREATE TABLE record_data.lock_fixture_rows(id uuid PRIMARY KEY DEFAULT gen_random_uuid(),title text,stage integer,options integer[])`)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES($1,'lock_fixture_row','LockFixtureRow','lock_fixture_rows','id','title','OrganizationOwned','lock_fixture_rows')`, table)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,virtual_attribute_type_name,is_primary_id,is_secured,global_choice_id,allow_multiselect_read,allow_custom_create,allow_custom_update) VALUES
		(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',NULL,true,false,NULL,false,false,false),
		(gen_random_uuid(),$1,'title','Title','String',NULL,false,false,NULL,false,true,true),
		(gen_random_uuid(),$1,'stage','Stage','Picklist',NULL,false,false,$2,false,true,true),
		(gen_random_uuid(),$1,'options','Options','Virtual','MultiSelectPicklistType',false,false,$2,true,true,true)`, table, choice)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_create,allow_update) VALUES($1,'lock_fixture_rows',true,true)`, table)
	defer func() {
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.lock_fixture_rows`)
	}()
	// No write or ownership grants on catalog or security policy tables.
	exec("GRANT USAGE ON SCHEMA public,ldv_internal TO " + role)
	exec("GRANT SELECT ON ALL TABLES IN SCHEMA public TO " + role)
	exec("GRANT USAGE ON SCHEMA record_data TO " + role)
	exec("GRANT SELECT,INSERT,UPDATE,DELETE ON record_data.lock_fixture_rows TO " + role)
	exec("GRANT SELECT,INSERT,UPDATE,DELETE ON public.accounts TO " + role)
	actorTx := func() pgx.Tx {
		t.Helper()
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+role); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		return tx
	}
	expectCode := func(err error, code string) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != code {
			t.Fatalf("expected SQLSTATE %s, got %v", code, err)
		}
	}
	denied := func(q string, args ...any) {
		t.Helper()
		tx := actorTx()
		defer tx.Rollback(ctx)
		_, err := tx.Exec(ctx, q, args...)
		expectCode(err, "42501")
	}
	// Merely granting schema usage does not permit default PUBLIC execution.
	denied(`SELECT * FROM ldv_internal.lock_choice_options($1,ARRAY[1])`, choice)
	denied(`SELECT * FROM ldv_internal.lock_active_principal($1)`, principal)
	denied(`SELECT * FROM ldv_internal.lock_active_group_team($1)`, team)
	denied(`SELECT ldv_internal.grant_owned_user_read_share($1,$1,$1,$1)`, team)
	denied(`SELECT ldv_internal.grant_owned_delete_share($1,$1,$1,$1,true)`, team)
	denied(`SELECT ldv_internal.grant_owned_append_share($1,$1,$1,$1,true)`, team)
	denied(`SELECT ldv_internal.grant_owned_appendto_share($1,$1,$1,$1,true)`, team)
	denied(`SELECT ldv_internal.prune_owned_share($1,$1,$1,$1,true,true,false,true,true,true,true)`, team)
	denied(`SELECT ldv_internal.grant_owned_assign_share($1,$1,$1,$1,true)`, team)
	denied(`SELECT ldv_internal.prune_owned_share($1,$1,$1,$1,true,true,false,true,true)`, team)
	denied(`SELECT ldv_internal.prune_owned_share($1,$1,$1,$1,true,true,false,true)`, team)
	denied(`SELECT ldv_internal.grant_owned_write_share($1,$1,$1,$1,true)`, team)
	denied(`SELECT ldv_internal.prune_owned_share($1,$1,$1,$1,true,true,false)`, team)
	denied(`SELECT ldv_internal.serialize_owned_share_change($1,$1,$1)`, team)
	denied(`SELECT ldv_internal.grant_owned_team_read_share($1,$1,$1,$1)`, team)
	denied(`SELECT ldv_internal.revoke_owned_read_share($1,$1,$1,$1,true)`, team)
	exec("GRANT EXECUTE ON FUNCTION ldv_internal.lock_choice_options(uuid,integer[]),ldv_internal.lock_active_principal(uuid),ldv_internal.lock_active_group_team(uuid) TO " + role)
	denied(`SELECT value FROM public.catalog_choice_options WHERE choice_id=$1 FOR KEY SHARE`, choice)
	denied(`SELECT id FROM public.principals WHERE id=$1 FOR SHARE`, principal)
	denied(`SELECT id FROM public.group_teams WHERE id=$1 FOR SHARE`, team)
	denied(`UPDATE public.group_teams SET active=false WHERE id=$1`, team)
	denied(`ALTER FUNCTION ldv_internal.lock_active_group_team(uuid) SECURITY INVOKER`)
	denied(`UPDATE public.catalog_choice_options SET label='[]' WHERE choice_id=$1`, choice)
	denied(`UPDATE public.principals SET active=false WHERE id=$1`, principal)
	denied(`INSERT INTO public.principal_roles VALUES($1,'systemadministrator')`, inactive)
	denied(`DELETE FROM public.catalog_choice_options WHERE choice_id=$1`, choice)
	denied(`CREATE TABLE ldv_internal.unapproved(id integer)`)
	denied(`CREATE TABLE record_data.unapproved(id integer)`)
	denied(`ALTER TABLE record_data.lock_fixture_rows ADD COLUMN unapproved text`)
	denied(`UPDATE public.catalog_attributes SET allow_custom_update=false WHERE table_id=$1`, table)
	denied(`ALTER FUNCTION ldv_internal.lock_active_principal(uuid) SECURITY INVOKER`)
	for _, invalid := range []string{"ARRAY[]::integer[]", "ARRAY[1,1]", "ARRAY[1,NULL]::integer[]", "ARRAY[[1,2],[3,4]]", "'[0:1]={1,2}'::integer[]", "ARRAY(SELECT generate_series(1,151))"} {
		tx := actorTx()
		_, err := tx.Exec(ctx, "SELECT * FROM ldv_internal.lock_choice_options($1,"+invalid+")", choice)
		_ = tx.Rollback(ctx)
		expectCode(err, "22023")
	}
	tx := actorTx()
	defer tx.Rollback(ctx)
	// The definer functions must not consult untrusted temporary relations.
	if _, err = tx.Exec(ctx, `CREATE TEMP TABLE catalog_choice_options(choice_id uuid,value integer) ON COMMIT DROP;
		CREATE TEMP TABLE principals(id uuid,business_unit uuid,active boolean) ON COMMIT DROP;
        CREATE TEMP TABLE group_teams(id uuid,business_unit uuid,entra_group_id uuid,active boolean) ON COMMIT DROP`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO pg_temp.catalog_choice_options VALUES($1,99)`, choice); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO pg_temp.principals VALUES($1,$2,true)`, inactive, unit); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO pg_temp.group_teams VALUES($1,$2,$1,true)`, disabledTeam, unit); err != nil {
		t.Fatal(err)
	}
	if err = requireChoiceOptions(ctx, tx, choice, []int32{2, 1}); err != nil {
		t.Fatal(err)
	}
	if err = requireChoiceOption(ctx, tx, choice, 99); !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatalf("shadowed option accepted: %v", err)
	}
	var bu string
	if err = tx.QueryRow(ctx, `SELECT b::text FROM ldv_internal.lock_active_principal($1) AS x(b)`, principal).Scan(&bu); err != nil || bu != unit {
		t.Fatalf("real principal: %s %v", bu, err)
	}
	if err = tx.QueryRow(ctx, `SELECT b::text FROM ldv_internal.lock_active_principal($1) AS x(b)`, inactive).Scan(&bu); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("inactive principal shadow bypass: %v", err)
	}
	var mapped string
	if err = tx.QueryRow(ctx, `SELECT business_unit::text,entra_group_id::text FROM ldv_internal.lock_active_group_team($1)`, team).Scan(&bu, &mapped); err != nil || bu != unit || mapped != group {
		t.Fatalf("registered lock %s %s %v", bu, mapped, err)
	}
	for _, invalid := range []string{group, disabledTeam} {
		if err = tx.QueryRow(ctx, `SELECT business_unit::text,entra_group_id::text FROM ldv_internal.lock_active_group_team($1)`, invalid).Scan(&bu, &mapped); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("invalid team lock %v", err)
		}
	}
	// All locks last until the surrounding caller transaction ends; an
	// unrelated option remains available. NOWAIT avoids timing assumptions.
	for _, tc := range []struct {
		q      string
		args   []any
		locked bool
	}{
		{`SELECT value FROM public.catalog_choice_options WHERE choice_id=$1 AND value=1 FOR UPDATE NOWAIT`, []any{choice}, true},
		{`SELECT value FROM public.catalog_choice_options WHERE choice_id=$1 AND value=3 FOR UPDATE NOWAIT`, []any{choice}, false},
		{`SELECT id FROM public.principals WHERE id=$1 FOR UPDATE NOWAIT`, []any{principal}, true},
		{`SELECT id FROM public.group_teams WHERE id=$1 FOR UPDATE NOWAIT`, []any{team}, true},
		{`SELECT id FROM public.group_teams WHERE id=$1 FOR UPDATE NOWAIT`, []any{disabledTeam}, false},
	} {
		other, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = other.Exec(ctx, tc.q, tc.args...)
		_ = other.Rollback(ctx)
		if tc.locked {
			expectCode(err, "55P03")
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// Run the real account creation path through a pool with the restricted
	// effective role; its API administrator still has no policy DML rights.
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	restricted := &Store{pool: pool}
	p, err := restricted.Principal(ctx, principal, nil)
	if err != nil || !p.Admin {
		t.Fatalf("role resolution: %v", err)
	}
	rec, err := restricted.CreateAccount(ctx, p, "restricted actor", nil)
	if err != nil || rec.ID == "" {
		t.Fatalf("account write with no principal UPDATE: %v", err)
	}
	created, err := restricted.CreateCustomRecord(ctx, p, "lock_fixture_rows", records.RecordUpdate{Fields: map[string]records.Scalar{
		"title": records.TextValue("valid"), "stage": records.IntegerValue(1), "options": records.TextValue("2,1"),
	}})
	if err != nil || created == "" {
		t.Fatalf("restricted native choice create: %v", err)
	}
	if err = restricted.UpdateCustomRecord(ctx, p, "lock_fixture_rows", created, records.RecordUpdate{Fields: map[string]records.Scalar{"stage": records.IntegerValue(2), "options": records.TextValue("1,3")}}, nil); err != nil {
		t.Fatalf("restricted native choice patch: %v", err)
	}
	row, err := restricted.CustomRecord(ctx, p, "lock_fixture_rows", created, nil)
	if err != nil || row.Values["stage"].Value() != int32(2) || row.Values["options"].Value() != "1,3" {
		t.Fatalf("restricted choice roundtrip: %+v %v", row, err)
	}
	err = restricted.UpdateCustomRecord(ctx, p, "lock_fixture_rows", created, records.RecordUpdate{Fields: map[string]records.Scalar{"title": records.TextValue("changed"), "options": records.TextValue("1,99")}}, nil)
	if !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatalf("restricted invalid choice: %v", err)
	}
	row, err = restricted.CustomRecord(ctx, p, "lock_fixture_rows", created, nil)
	if err != nil || row.Values["title"].Value() != "valid" || row.Values["options"].Value() != "1,3" {
		t.Fatalf("failed choice changed row: %+v %v", row, err)
	}
	exec(`UPDATE public.principals SET active=false WHERE id=$1`, principal)
	if _, err = restricted.CreateAccount(ctx, p, "inactive", nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("inactive write: %v", err)
	}
}
