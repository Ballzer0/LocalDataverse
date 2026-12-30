package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5/pgconn"
)

// This runs with the real restricted service login and existing tracked
// fixture, after earlier owned mutation cases have restored its policy.
func testGroupTeamRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, bu string) {
	t.Helper()
	const team = "7a0a4321-cb72-42c8-9c03-dbafa4123031"
	const group = "7a0a4321-cb72-42c8-9c03-dbafa4123032"
	const legacy = "7a0a4321-cb72-42c8-9c03-dbafa4123033"
	const legacyRow = "7a0a4321-cb72-42c8-9c03-dbafa4123034"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM principal_roles WHERE principal_id=$1 AND role_id=$2`, lifecycleReaderID, lifecycleRole)
	defer func() {
		exec(`UPDATE catalog_record_routes SET require_registered_teams=false WHERE table_id=$1`, lifecycleTableID)
		exec(`DELETE FROM record_data.runtime_lifecycle_rows WHERE id IN ($1,$2)`, lifecycleRowID, legacyRow)
		exec(`DELETE FROM group_roles WHERE group_id IN ($1,$2)`, group, legacy)
		exec(`INSERT INTO principal_roles VALUES($1,$2)`, lifecycleReaderID, lifecycleRole)
		// Explicit disposable fixture teardown under migration authority.
		tx, err := operator.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `DELETE FROM group_teams WHERE id IN ($1,$2)`, team, legacy); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `ALTER TABLE group_teams ENABLE ALWAYS TRIGGER ldv_group_team_identity`); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name) VALUES($1,$2,$3,'Runtime mapped')`, team, group, bu)
	exec(`INSERT INTO group_roles VALUES($1,$2,$3,false),($4,$2,$3,false)`, group, lifecycleRole, bu, legacy)
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_team,_ldv_business_unit)
		VALUES($1,'mapped',$2,$3),($4,'legacy',$5,$3)`, lifecycleRowID, team, bu, legacyRow, legacy)
	p, err := runtime.Principal(ctx, lifecycleReaderID, []string{group, group})
	if err != nil || p.Admin || len(p.Teams) != 1 || p.Teams[0] != team || len(p.Grants) != 1 || p.Grants[0].Team != team || p.Grants[0].DirectBasic {
		t.Fatalf("runtime team resolution %+v %v", p, err)
	}
	if _, err = runtime.CustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil); err != nil {
		t.Fatal(err)
	}
	// A reserved local ID is not a signed group membership.
	collision, err := runtime.Principal(ctx, lifecycleReaderID, []string{team})
	if err != nil || len(collision.Teams) != 0 || security.HasPrivilege(collision, lifecycleSet, "read") {
		t.Fatalf("local-ID claim inherited membership %+v %v", collision, err)
	}
	legacyPrincipal, err := runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil || len(legacyPrincipal.Teams) != 1 || legacyPrincipal.Teams[0] != legacy {
		t.Fatalf("legacy group %+v %v", legacyPrincipal, err)
	}
	if _, err = runtime.CustomRecord(ctx, legacyPrincipal, lifecycleSet, legacyRow, nil); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE catalog_record_routes SET require_registered_teams=true WHERE table_id=$1`, lifecycleTableID)
	if _, err = runtime.CustomRecord(ctx, legacyPrincipal, lifecycleSet, legacyRow, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("unregistered strict owner %v", err)
	}
	// Same-ID conversion preserves the existing legitimate owner and
	// assigned group role, unlike a distinct-ID collision.
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name) VALUES($1,$1,$2,'Legacy conversion')`, legacy, bu)
	legacyPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil || !security.HasPrivilege(legacyPrincipal, lifecycleSet, "read") {
		t.Fatalf("same-ID conversion %+v %v", legacyPrincipal, err)
	}
	if _, err = runtime.CustomRecord(ctx, legacyPrincipal, lifecycleSet, legacyRow, nil); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, team)
	p, err = runtime.Principal(ctx, lifecycleReaderID, []string{group})
	if err != nil || len(p.Teams) != 0 || len(p.Grants) != 0 || p.Admin {
		t.Fatalf("inactive mapped team fell back %+v %v", p, err)
	}
	if _, err = runtime.CustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("inactive team runtime read %v", err)
	}
	// The real runtime role reads the registry but cannot change it or
	// disable the identity guard, even before the trigger could fire.
	for _, q := range []string{`UPDATE group_teams SET active=true`, `ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`} {
		_, err = runtime.pool.Exec(ctx, q)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("registry ACL %s %v", q, err)
		}
	}
	if _, err = runtime.Principal(ctx, lifecycleReaderID, []string{"not-a-guid"}); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("invalid group input %v", err)
	}
}
