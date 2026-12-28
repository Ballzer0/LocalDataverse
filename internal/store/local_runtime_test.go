package store

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestLocalRuntimeSetupAndStartup(t *testing.T) {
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
	var present, publicTemp bool
	var database string
	if err = s.pool.QueryRow(ctx, `SELECT current_database(),EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1),
		EXISTS(SELECT 1 FROM pg_database d,LATERAL aclexplode(COALESCE(d.datacl,acldefault('d',d.datdba))) a
		WHERE d.datname=current_database() AND a.grantee=0 AND a.privilege_type='TEMPORARY')`, localRuntimeRole).Scan(&database, &present, &publicTemp); err != nil {
		t.Fatal(err)
	}
	if present {
		t.Fatal("local runtime test requires disposable cluster without preexisting runtime login")
	}
	// Preserve the disposable suite's original PUBLIC TEMPORARY setting.
	defer func() {
		if publicTemp {
			exec("GRANT TEMPORARY ON DATABASE " + quoteTestIdentifier(database) + " TO PUBLIC")
		}
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1)`, localRuntimeRole).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			exec("DROP OWNED BY " + localRuntimeRole)
			exec("DROP ROLE " + localRuntimeRole)
		}
	}()
	for _, invalid := range []string{"", "short", "abc12345' ; SELECT 1;--"} {
		if err = s.SetupLocalRuntime(ctx, invalid); err == nil || invalid != "" && strings.Contains(err.Error(), invalid) {
			t.Fatal("invalid secret accepted or included in error")
		}
	}
	if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1)`, localRuntimeRole).Scan(&present); err != nil || present {
		t.Fatal("invalid setup changed roles")
	}
	// A colliding, elevated role must not be altered or granted anything.
	exec("CREATE ROLE " + localRuntimeRole + " LOGIN SUPERUSER")
	if err = s.SetupLocalRuntime(ctx, "test-runtime-secret-123"); err == nil {
		t.Fatal("elevated existing login accepted")
	}
	var superuser bool
	if err = s.pool.QueryRow(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname=$1`, localRuntimeRole).Scan(&superuser); err != nil || !superuser {
		t.Fatal("existing role unexpectedly modified")
	}
	exec("DROP ROLE " + localRuntimeRole)
	if db, err := OpenRuntime(ctx, dsn); err == nil {
		db.Close()
		t.Fatal("migration-owner URL accepted for serving")
	}
	const unit = "0e2de875-e4dc-4ddc-90c2-77be01ba9901"
	const principal = "0e2de875-e4dc-4ddc-90c2-77be01ba9902"
	const account = "0e2de875-e4dc-4ddc-90c2-77be01ba9903"
	exec(`INSERT INTO business_units(id) VALUES($1)`, unit)
	exec(`INSERT INTO principals(id,business_unit) VALUES($1,$2)`, principal, unit)
	exec(`INSERT INTO principal_roles VALUES($1,'systemadministrator')`, principal)
	exec(`INSERT INTO accounts(id,owner_id,business_unit,name) VALUES($1,$2,$3,'existing record')`, account, principal, unit)
	defer func() {
		exec(`DELETE FROM accounts WHERE owner_id=$1`, principal)
		exec(`DELETE FROM principal_roles WHERE principal_id=$1`, principal)
		exec(`DELETE FROM principals WHERE id=$1`, principal)
		exec(`DELETE FROM business_units WHERE id=$1`, unit)
	}()
	const password = "test-runtime-secret-123"
	for i := 0; i < 2; i++ {
		if err = s.SetupLocalRuntime(ctx, password); err != nil {
			t.Fatalf("setup pass %d: %v", i, err)
		}
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("integration DSN must be a PostgreSQL URL")
	}
	u.User = url.UserPassword(localRuntimeRole, password)
	q := u.Query()
	q.Set("search_path", "pg_temp")
	u.RawQuery = q.Encode()
	runtime, err := OpenRuntime(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	var role, path string
	if err = runtime.pool.QueryRow(ctx, `SELECT session_user,current_setting('search_path')`).Scan(&role, &path); err != nil || role != localRuntimeRole || path != "pg_catalog,public,pg_temp" {
		t.Fatalf("runtime role/path: %s %s %v", role, path, err)
	}
	p, err := runtime.Principal(ctx, principal, nil)
	if err != nil || !p.Admin {
		t.Fatalf("runtime identity: %v", err)
	}
	r, err := runtime.Account(ctx, p, account)
	if err != nil || r.Name != "existing record" {
		t.Fatalf("existing record not preserved: %v", err)
	}
	// A password-authenticated fixture can prove that an incorrect
	// configured password does not rotate the existing login or grant ACLs.
	if os.Getenv("LOCALDATAVERSE_TEST_SCRAM") == "1" {
		const wrong = "wrong-runtime-secret-123"
		exec("REVOKE SELECT ON public.catalog_tables FROM " + localRuntimeRole)
		if err = s.SetupLocalRuntime(ctx, wrong); err == nil || strings.Contains(err.Error(), wrong) {
			t.Fatal("wrong password accepted or leaked")
		}
		var granted bool
		if err = s.pool.QueryRow(ctx, `SELECT has_table_privilege($1,'public.catalog_tables','SELECT')`, localRuntimeRole).Scan(&granted); err != nil || granted {
			t.Fatal("wrong password setup left partial grants")
		}
		if err = s.SetupLocalRuntime(ctx, password); err != nil {
			t.Fatalf("original password was not preserved: %v", err)
		}
	}
	if _, err = runtime.CreateAccount(ctx, p, "new record", nil); err != nil {
		t.Fatalf("runtime account insert: %v", err)
	}
	// Revoke a required grant or introduce a policy write. Both startup and
	// setup must fail closed; a repeat setup restores only missing grants.
	exec("REVOKE SELECT ON public.catalog_tables FROM " + localRuntimeRole)
	if db, err := OpenRuntime(ctx, u.String()); err == nil {
		db.Close()
		t.Fatal("missing catalog read accepted")
	}
	if err = s.SetupLocalRuntime(ctx, password); err != nil {
		t.Fatalf("repeat provision: %v", err)
	}
	exec("GRANT UPDATE(active) ON public.principals TO " + localRuntimeRole)
	if db, err := OpenRuntime(ctx, u.String()); err == nil {
		db.Close()
		t.Fatal("extra policy write accepted")
	}
	if err = s.SetupLocalRuntime(ctx, password); err == nil {
		t.Fatal("unsafe preexisting grant accepted")
	}
	runtime.pool.Reset()
	if err = runtime.pool.Ping(ctx); err == nil {
		t.Fatal("reconnected runtime with unsafe privilege accepted")
	}
	exec("REVOKE UPDATE(active) ON public.principals FROM " + localRuntimeRole)
	if err = s.SetupLocalRuntime(ctx, password); err != nil {
		t.Fatalf("corrected provisioning: %v", err)
	}
	if r, err = runtime.Account(ctx, p, account); err != nil || r.Name != "existing record" {
		t.Fatalf("failed setup damaged data: %v", err)
	}
}

func quoteTestIdentifier(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}
