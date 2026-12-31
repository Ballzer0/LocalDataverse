package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedTeamAssignment(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, userTable, teamTable string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const team = "6a6a49d3-a001-4df4-b7d6-2e2334a2deb1"
	const group = "6a6a49d3-a001-4df4-b7d6-2e2334a2deb2"
	const outsideTeam = "6a6a49d3-a001-4df4-b7d6-2e2334a2deb3"
	const outsideGroup = "6a6a49d3-a001-4df4-b7d6-2e2334a2deb4"
	const targetRole = "assign-team-fixture"
	id := f.id(94)
	path := base + f.childSet + "(" + id + ")"
	ref := func(set, id string) string { return f.origin + base + set + "(" + id + ")" }
	bind := func(set, id string) string { return `{"ownerid@odata.bind":"` + ref(set, id) + `"}` }
	patch := func(who, body, condition string, status int) {
		t.Helper()
		h := http.Header{}
		if condition != "" {
			h.Set("If-Match", condition)
		}
		request("PATCH", path, who, body, status, h)
	}
	get := func(path, who string, status int) (http.Header, string) {
		t.Helper()
		return request("GET", path, who, "", status, nil)
	}
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name) SELECT $1,$2,business_unit,'New owner team' FROM principals WHERE id=$3`, team, group, readerID)
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name) SELECT $1,$2,_ldv_business_unit,'Outside team' FROM record_data.owned_read_rows WHERE id=$3`, outsideTeam, outsideGroup, f.id(4))
	defer func() {
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, q := range []string{`ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`, `DELETE FROM group_teams WHERE id IN ('` + team + `','` + outsideTeam + `')`, `ALTER TABLE group_teams ENABLE ALWAYS TRIGGER ldv_group_team_identity`} {
			if _, err = tx.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	// Opposite user identity exists at exactly the same GUID. The
	// assignment must use the target set, not look up whichever exists.
	exec(`INSERT INTO principals(id,business_unit,directory_fullname) SELECT $1,business_unit,'Same GUID user' FROM principals WHERE id=$2`, team, readerID)
	exec(`INSERT INTO principal_roles VALUES($1,$2)`, team, f.directRole)
	defer func() {
		exec(`DELETE FROM principal_roles WHERE principal_id=$1`, team)
		exec(`DELETE FROM principals WHERE id=$1`, team)
	}()
	exec(`INSERT INTO roles(id) VALUES($1)`, targetRole)
	defer exec(`DELETE FROM roles WHERE id=$1`, targetRole)
	// A local-ID collision with an admin assignment must not supply
	// the actual mapped team's eligibility.
	exec(`INSERT INTO group_roles(group_id,role_id,business_unit,direct_basic) SELECT $1,'systemadministrator',business_unit,false FROM principals WHERE id=$2`, team, readerID)
	exec(`INSERT INTO group_roles(group_id,role_id,business_unit,direct_basic) SELECT entra_group_id,$1,business_unit,false FROM group_teams WHERE id IN ($2,$3)`, targetRole, team, outsideTeam)
	defer exec(`DELETE FROM group_roles WHERE group_id IN ($1,$2,$3)`, team, group, outsideGroup)
	exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_business_unit) SELECT $1,'team-assign-fixture','unchanged',$2,business_unit FROM principals WHERE id=$2`, id, readerID)
	defer exec(`DELETE FROM record_data.owned_read_rows WHERE id=$1`, id)
	var bu, generation string
	if err := db.QueryRow(ctx, `SELECT r._ldv_business_unit::text,i.generation_id::text FROM record_data.owned_read_rows r JOIN ldv_internal.custom_record_identities i ON i.record_id=r.id AND i.table_id=$1 WHERE r.id=$2`, f.childTable, id).Scan(&bu, &generation); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,false,'read',true,$4)`, f.childTable, id, adminID, generation)
	assertOwner := func(wantUser, wantTeam string) {
		t.Helper()
		var u, g, b, gen, note string
		if err := db.QueryRow(ctx, `SELECT COALESCE(r._ldv_owner_id::text,''),COALESCE(r._ldv_owner_team::text,''),r._ldv_business_unit::text,i.generation_id::text,r.private_note FROM record_data.owned_read_rows r JOIN ldv_internal.custom_record_identities i ON i.record_id=r.id AND i.table_id=$1 WHERE r.id=$2`, f.childTable, id).Scan(&u, &g, &b, &gen, &note); err != nil {
			t.Fatal(err)
		}
		if u != wantUser || g != wantTeam || b != bu || gen != generation || note != "unchanged" {
			t.Fatalf("assignment facts %s %s %s %s %s", u, g, b, gen, note)
		}
		var n, exact int
		if err := db.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE grantee_id=$3 AND NOT grantee_is_team AND operation='read' AND lifecycle AND lifecycle_generation=$4) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id, adminID, generation).Scan(&n, &exact); err != nil || n != 1 || exact != 1 {
			t.Fatalf("assignment shares %d %d %v", n, exact, err)
		}
	}
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE id IN ($1,$2)`, userTable, teamTable)
	defer exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE id IN ($1,$2)`, userTable, teamTable)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	defer exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	patch("admin", bind("teams", team), "*", 400)
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_team=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_assign_team=false,allow_owned_assign_user=false WHERE table_id=$1`, f.childTable)
	patch("admin", bind("teams", team), "*", 403) // role at local GUID is not actual mapped role
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, targetRole, f.childSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1`, targetRole)
	patch("admin", bind("teams", group), "*", 403) // raw group is not local identity
	patch("admin", bind("teams", outsideTeam), "*", 403)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, team)
	patch("admin", bind("teams", team), "*", 403) // same GUID active user must not substitute
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, team)
	patch("admin", bind("systemusers", team), "*", 400) // independent user opt-in
	// Source read and group grants cannot substitute for direct Write or
	// Assign scope of the current user-owned record.
	patch("reader", bind("teams", team), "*", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic'),($1,$2,'assign','basic')`, f.directRole, f.childSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation IN ('write','assign')`, f.directRole, f.childSet)
	patch("reader", bind("teams", team), "*", 403) // field write
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','write')`, f.groupRole, f.childSet)
	defer exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid' AND operation='write'`, f.groupRole, f.childSet)
	patch("reader", bind("teams", team), "*", 403) // target AppendTo
	exec(`INSERT INTO role_grants VALUES($1,'teams','appendto','global')`, f.groupRole)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams' AND operation='appendto'`, f.groupRole)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams' AND operation='read'`, f.groupRole)
	patch("reader", bind("teams", team), "*", 403)
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global')`, f.groupRole)
	request("PUT", path+"/ownerid/$ref", "admin", `{"@odata.id":"`+ref("teams", team)+`"}`, 400, nil)
	media, body := changesetBody(t, "PUT "+path+"/ownerid/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n"+`{"@odata.id":"`+ref("teams", team)+`"}`)
	bh, raw := request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 400 {
		t.Fatalf("owner ref changeset %+v", results)
	}
	assertOwner(readerID, "")
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_version`)
	exec(`UPDATE catalog_record_routes SET allow_owned_version=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_owned_version=false WHERE table_id=$1`, f.childTable)
		exec(`DROP TRIGGER ldv_version ON record_data.owned_read_rows`)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN _ldv_version`)
	}()
	h, _ := get(path, "reader", 200)
	version := h.Get("ETag")
	if version == "" {
		t.Fatal("missing source ETag")
	}
	first := "PATCH " + path + " HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: " + version + "\r\n\r\n" + bind("teams", team)
	// Successful team assignment plus a later unauthorized update must
	// roll back the whole transaction; the unchanged owner can retry.
	media, body = changesetBody(t, first, "PATCH "+path+" HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n"+`{"rank_code":9}`)
	bh, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("team rollback %+v", results)
	}
	assertOwner(readerID, "")
	h, _ = get(path, "reader", 200)
	if h.Get("ETag") != version {
		t.Fatal("rolled back team assignment advanced ETag")
	}
	media, body = changesetBody(t, first)
	bh, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 1 || results[0].status != 204 {
		t.Fatalf("team assignment commit %+v", results)
	}
	patch("admin", bind("teams", team), version, 412)
	assertOwner("", team)
	get(path, "reader", 404)
	_, raw = get(path+"/ownerid", "admin", 200)
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil || row["ownerid"] != team || row["@odata.type"] != "#"+crmTypeNamespace+"team" || row["name"] != "New owner team" {
		t.Fatalf("team owner %+v %v", row, err)
	}
	// Enable user assignment independently; the same GUID now refers
	// to a different actual owner kind.
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_user=true WHERE table_id=$1`, f.childTable)
	patch("admin", bind("systemusers", team), "*", 204)
	assertOwner(team, "")
	_, raw = get(path+"/ownerid", "admin", 200)
	if err := json.Unmarshal([]byte(raw), &row); err != nil || row["@odata.type"] != "#"+crmTypeNamespace+"systemuser" || row["fullname"] != "Same GUID user" {
		t.Fatalf("user owner %+v %v", row, err)
	}
}
