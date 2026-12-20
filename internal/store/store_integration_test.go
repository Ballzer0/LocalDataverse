package store

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

// Uses an otherwise empty disposable integration database.
func TestPostgresRoleResolutionAndProtectedFields(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("set LOCALDATAVERSE_STORE_TEST_DSN to a disposable PostgreSQL database")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.Migrate(); err != nil {
		t.Fatal(err)
	}
	var progress []MigrationProgress
	if err = s.MigrateWithProgress(func(p MigrationProgress) { progress = append(progress, p) }); err != nil {
		t.Fatalf("migrations must be repeatable: %v", err)
	}
	if len(progress) != 2 || progress[0].Phase != "applying" || progress[1].Phase != "no-change" ||
		progress[0].Dirty || progress[1].Dirty || progress[0].Target == 0 ||
		progress[0].Target != progress[1].Target || progress[0].Current != progress[1].Current ||
		progress[1].Current == "unversioned" {
		t.Fatalf("unexpected no-change diagnostics: %+v", progress)
	}
	const root = "10000000-0011-4000-8000-000000000001"
	const admin = "10000000-0011-4000-8000-000000000002"
	const reader = "10000000-0011-4000-8000-000000000003"
	const group = "10000000-0011-4000-8000-000000000004"
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM accounts WHERE owner_id='` + admin + `'`,
			`DELETE FROM principal_roles WHERE principal_id='` + admin + `'`,
			`DELETE FROM group_roles WHERE group_id='` + group + `'`,
			`DELETE FROM role_grants WHERE role_id='store-test-reader'`,
			`DELETE FROM roles WHERE id='store-test-reader'`,
			`DELETE FROM principals WHERE id IN ('` + admin + `','` + reader + `')`,
			`DELETE FROM business_units WHERE id='` + root + `'`,
		} {
			if _, err := s.pool.Exec(ctx, q); err != nil {
				t.Error(err)
			}
		}
	})
	fixtures := []string{
		`INSERT INTO business_units(id) VALUES ('` + root + `')`,
		`INSERT INTO principals(id,business_unit) VALUES ('` + admin + `','` + root + `'),('` + reader + `','` + root + `')`,
		`INSERT INTO roles(id) VALUES ('store-test-reader')`,
		`INSERT INTO principal_roles VALUES ('` + admin + `','systemadministrator')`,
		`INSERT INTO group_roles(group_id,role_id,business_unit) VALUES ('` + group + `','store-test-reader','` + root + `')`,
		`INSERT INTO role_grants VALUES ('store-test-reader','accounts','read','global')`,
	}
	for _, q := range fixtures {
		if _, err = s.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.Principal(ctx, admin, nil)
	if err != nil || !a.Admin {
		t.Fatalf("admin resolution: %v, %t", err, a.Admin)
	}
	private := "confidential"
	rec, err := s.CreateAccount(ctx, a, "sample", &private)
	if err != nil || rec.Secret == nil || *rec.Secret != private {
		t.Fatalf("administrator could not create and read secured value: %v", err)
	}
	p, err := s.Principal(ctx, reader, []string{group})
	if err != nil || p.Admin {
		t.Fatalf("group grant resolution: %v", err)
	}
	list, err := s.Accounts(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range list {
		if row.ID == rec.ID {
			found = true
			if row.Secret != nil {
				t.Fatal("protected field exposed in list")
			}
		}
	}
	if !found {
		t.Fatal("group list should include the created row")
	}
	got, err := s.Account(ctx, p, rec.ID)
	if err != nil || got.Secret != nil {
		t.Fatalf("single read must mask secured field: %v", err)
	}
	if err = s.DeleteAccount(ctx, p, rec.ID); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("read role must not delete: %v", err)
	}
	unaffiliated, err := s.Principal(ctx, reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Accounts(ctx, unaffiliated); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("group membership removed: %v", err)
	}
}

func TestBootstrapAdmin(t *testing.T) {
	// Validation does not consult the database.
	if err := (&Store{}).BootstrapAdmin(context.Background(), "not-a-guid"); err == nil {
		t.Fatal("invalid object ID was accepted")
	}
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	const object = "abcdef01-1111-4444-8888-123456abcdef"
	t.Cleanup(func() {
		if _, err := s.pool.Exec(ctx, "DELETE FROM principal_roles WHERE principal_id=$1", object); err != nil {
			t.Error(err)
		}
		if _, err := s.pool.Exec(ctx, "DELETE FROM principals WHERE id=$1", object); err != nil {
			t.Error(err)
		}
	})
	for _, input := range []string{"ABCDEF01-1111-4444-8888-123456ABCDEF", object} {
		if err := s.BootstrapAdmin(ctx, input); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.Principal(ctx, object, nil)
	if err != nil || !p.Admin || p.ID != object {
		t.Fatalf("expected local admin assignment; got %#v, %v", p, err)
	}
}
