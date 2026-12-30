package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const mappedFixtureTeamID = "e43521e0-8fc8-4d0d-8a74-d5afe998fae0"

// Exercise distinct group and team identities through the ordinary HTTP
// authentication/role/read/write path, not merely policy unit tests.
func testRegisteredGroupTeams(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := base + f.childSet
	key := func(n int) string { return path + "(" + f.id(n) + ")" }
	get := func(address, who string, code int) string {
		t.Helper()
		_, raw := request("GET", address, who, "", code, nil)
		return raw
	}
	count := func(who string, want string) {
		t.Helper()
		if raw := get(path+"/$count", who, 200); raw != want {
			t.Fatalf("team scoped count %s want %s", raw, want)
		}
	}
	patch := func(n int, who string, code int) {
		t.Helper()
		request("PATCH", key(n), who, `{"rank_code":9}`, code, http.Header{"If-Match": {"*"}})
	}
	get(key(5), "reader", 200) // historical same-ID signed group
	// Fresh distinct IDs are mandatory: a mapping must not acquire
	// existing legacy owners even if that group has no local role.
	for _, tc := range []struct {
		q       string
		args    []any
		message string
	}{
		{`INSERT INTO group_teams(id,entra_group_id,business_unit,name)
		  SELECT $1,gen_random_uuid(),business_unit,'collision' FROM principals WHERE id=$2`, []any{testGroup, readerID}, "legacy group identity"},
		{`INSERT INTO group_teams(id,entra_group_id,business_unit,name)
		  SELECT _ldv_owner_team,gen_random_uuid(),_ldv_business_unit,'owner collision' FROM record_data.owned_read_rows WHERE id=$1`, []any{f.id(6)}, "legacy group owner"},
	} {
		_, err := db.Exec(ctx, tc.q, tc.args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, tc.message) {
			t.Fatalf("legacy identity rescope guard: %v", err)
		}
	}
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name) SELECT $1,$2,business_unit,'Mapped team' FROM principals WHERE id=$3`, mappedFixtureTeamID, testGroup, readerID)
	defer func() {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.directRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.groupRole, f.childSet)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
		exec(`DELETE FROM group_roles WHERE group_id=$1`, mappedFixtureTeamID)
		exec(`DELETE FROM group_roles WHERE group_id=$1 AND role_id='systemadministrator'`, testGroup)
		exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
		exec(`UPDATE catalog_record_routes SET require_registered_teams=false,allow_owned_update=false WHERE table_id=$1`, f.childTable)
		exec(`UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM record_data.owned_read_rows WHERE id IN ($1,$2,$3)`, f.id(91), f.id(92), f.id(93))
		// Disposable test-only cleanup, with the operator's migration
		// privileges; application/runtime callers cannot remove a team.
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, q := range []string{`ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`,
			`DELETE FROM group_teams WHERE id='` + mappedFixtureTeamID + `'`,
			`ALTER TABLE group_teams ENABLE ALWAYS TRIGGER ldv_group_team_identity`} {
			if _, err = tx.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	// The mapping is a durable identity, not a mutable group alias.
	for _, q := range []string{
		`UPDATE group_teams SET id=gen_random_uuid() WHERE id='` + mappedFixtureTeamID + `'`,
		`UPDATE group_teams SET entra_group_id=gen_random_uuid() WHERE id='` + mappedFixtureTeamID + `'`,
		`DELETE FROM group_teams WHERE id='` + mappedFixtureTeamID + `'`,
		`TRUNCATE group_teams`,
	} {
		if _, err := db.Exec(ctx, q); err == nil {
			t.Fatalf("team identity mutation accepted %s", q)
		}
	}
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET require_registered_teams=true WHERE table_id=$1`, f.parentTable); err == nil {
		t.Fatal("strict team route without lifecycle")
	}
	exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit)
		SELECT $1,'mapped-team','private mapped',NULL,$2,_ldv_business_unit FROM record_data.owned_read_rows WHERE id=$3`, f.id(91), mappedFixtureTeamID, f.id(5))
	for n, title := range map[int]string{92: "mapped-share", 93: "raw-group-share"} {
		exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit)
			SELECT $1,$2,'private share',_ldv_owner_id,NULL,_ldv_business_unit FROM record_data.owned_read_rows WHERE id=$3`, f.id(n), title, f.id(4))
	}
	// A signed group UUID matching a registered team ID is not proof of
	// membership. Even a legacy local admin role at that colliding ID
	// must not bypass the reserved registered identity.
	exec(`INSERT INTO group_roles(group_id,role_id,business_unit) SELECT $1,'systemadministrator',business_unit FROM principals WHERE id=$2`, mappedFixtureTeamID, readerID)
	get(key(91), "reader", 200)
	get(key(91), "reader-team-id-only", 403)
	get(key(5), "reader", 404)
	get(key(5), "admin", 200)
	exec(`UPDATE catalog_record_routes SET require_registered_teams=true,allow_owned_update=true WHERE table_id=$1`, f.childTable)
	get(key(5), "admin", 404) // unregistered team-owned record is invalid on strict routes
	get(key(6), "admin", 404)
	get(key(91), "reader", 200)
	count("reader", "2")
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.groupRole, f.childSet)
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='rank_code'`, f.childTable)
	patch(91, "reader", 204)
	patch(91, "reader-team-id-only", 403)
	// Only the local assignment to the ACTUAL signed group can grant
	// systemadministrator. Its mapping's inactive state removes it.
	get(key(4), "reader", 404)
	exec(`INSERT INTO group_roles(group_id,role_id,business_unit) SELECT $1,'systemadministrator',business_unit FROM principals WHERE id=$2`, testGroup, readerID)
	get(key(4), "reader", 200)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	get(key(4), "reader", 403)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	get(key(4), "reader", 200)
	exec(`DELETE FROM group_roles WHERE group_id=$1 AND role_id='systemadministrator'`, testGroup)
	get(key(4), "reader", 404)
	// Field access and group-only Basic inheritance remain independent.
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','read')`, f.groupRole, f.childSet)
	if raw := get(key(91)+"?$select=title,private_note", "reader", 200); !strings.Contains(raw, "private mapped") {
		t.Fatalf("mapped field grant missing %s", raw)
	}
	exec(`UPDATE group_roles SET direct_basic=false WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	get(key(1), "reader", 404)
	get(key(91), "reader", 200)
	count("reader", "1")
	for n, grantee := range map[int]string{92: mappedFixtureTeamID, 93: testGroup} {
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation)
			SELECT table_id,record_id,$3,true,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(n), grantee)
	}
	get(key(92), "reader", 404) // team-only Basic Read cannot use shares
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.directRole, f.childSet)
	get(key(92), "reader", 200)
	get(key(93), "reader", 404)
	get(key(91), "reader-team-id-only", 404)
	get(key(92), "reader-team-id-only", 404)
	count("reader", "3")
	// Group write scope cannot be supplied by a read share.
	patch(92, "reader", 404)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	get(key(91), "reader", 404)
	get(key(92), "reader", 404)
	get(key(1), "reader", 200)
	patch(91, "reader", 403)
	if raw := get(key(1)+"?$select=title,private_note", "reader", 200); strings.Contains(raw, "private_note") {
		t.Fatalf("inactive team field grant survived %s", raw)
	}
	get(key(91), "admin", 200) // deactivation does not discard record identity
	get(key(91), "reader-team-id-only", 404)
	count("reader", "1")
	exec(`UPDATE group_teams SET active=true,name='Renamed mapped team' WHERE id=$1`, mappedFixtureTeamID)
	get(key(91), "reader", 200)
	get(path+"(title='mapped-share')", "reader", 200)
	var page struct {
		Value []struct {
			Title string `json:"title"`
		} `json:"value"`
	}
	if err := json.Unmarshal([]byte(get(path+"?$select=title&$top=10", "reader", 200)), &page); err != nil || len(page.Value) != 3 {
		t.Fatalf("mapped team page %+v %v", page, err)
	}
	count("reader", "3")
	testOwnershipProperties(t, ctx, db, request, base, f)
}
