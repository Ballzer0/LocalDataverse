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

func testOwnedUserAssignment(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, userTable, teamTable string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path, who string, status int) (http.Header, string) {
		t.Helper()
		return request("GET", path, who, "", status, nil)
	}
	const recipient = "4eb2dc2e-5661-4a9a-b0b9-0e2f23d38f01"
	const otherBU = "4eb2dc2e-5661-4a9a-b0b9-0e2f23d38f02"
	id := f.id(94)
	path := base + f.childSet + "(" + id + ")"
	ref := func(set, id string) string { return f.origin + base + set + "(" + id + ")" }
	bind := func(set, id string) string { return `{"ownerid@odata.bind":"` + ref(set, id) + `"}` }
	patch := func(who, body string, status int, condition string) {
		t.Helper()
		h := http.Header{}
		if condition != "" {
			h.Set("If-Match", condition)
		}
		request("PATCH", path, who, body, status, h)
	}
	exec(`INSERT INTO principals(id,business_unit,directory_fullname) SELECT $1,business_unit,'Assignee' FROM principals WHERE id=$2`, recipient, readerID)
	exec(`INSERT INTO principals(id,business_unit,directory_fullname) SELECT $1,_ldv_business_unit,'Outside assignee' FROM record_data.owned_read_rows WHERE id=$2`, otherBU, f.id(4))
	exec(`INSERT INTO principal_roles VALUES($1,$3),($2,$3)`, recipient, otherBU, f.directRole)
	defer func() {
		exec(`DELETE FROM principal_roles WHERE principal_id IN ($1,$2)`, recipient, otherBU)
		exec(`DELETE FROM principals WHERE id IN ($1,$2)`, recipient, otherBU)
	}()
	exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_team,_ldv_business_unit)
        SELECT $1,'assign-fixture','unchanged private',$2,business_unit FROM principals WHERE id=$3`, id, mappedFixtureTeamID, readerID)
	defer exec(`DELETE FROM record_data.owned_read_rows WHERE id=$1`, id)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE id IN ($1,$2)`, userTable, teamTable)
	defer exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE id IN ($1,$2)`, userTable, teamTable)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	defer exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	patch("admin", bind("systemusers", recipient), 400, "*")
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_user=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_assign_user=false WHERE table_id=$1`, f.childTable)
	var originalBU, generation string
	if err := db.QueryRow(ctx, `SELECT r._ldv_business_unit::text,i.generation_id::text FROM record_data.owned_read_rows r JOIN ldv_internal.custom_record_identities i ON i.record_id=r.id AND i.table_id=$1 WHERE r.id=$2`, f.childTable, id).Scan(&originalBU, &generation); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,false,'read',true,$4)`, f.childTable, id, adminID, generation)
	assertOwner := func(wantUser, wantTeam string) {
		t.Helper()
		var user, team, bu, gen, title, note string
		if err := db.QueryRow(ctx, `SELECT COALESCE(r._ldv_owner_id::text,''),COALESCE(r._ldv_owner_team::text,''),r._ldv_business_unit::text,i.generation_id::text,r.title,r.private_note FROM record_data.owned_read_rows r JOIN ldv_internal.custom_record_identities i ON i.record_id=r.id AND i.table_id=$1 WHERE r.id=$2`, f.childTable, id).Scan(&user, &team, &bu, &gen, &title, &note); err != nil {
			t.Fatal(err)
		}
		if user != wantUser || team != wantTeam || bu != originalBU || gen != generation || title != "assign-fixture" || note != "unchanged private" {
			t.Fatalf("unexpected assigned row %s %s %s %s %s %s", user, team, bu, gen, title, note)
		}
		var shares, unchanged int
		if err := db.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE grantee_id=$3 AND NOT grantee_is_team AND operation='read' AND lifecycle_generation=$4 AND lifecycle) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id, adminID, generation).Scan(&shares, &unchanged); err != nil || shares != 1 || unchanged != 1 {
			t.Fatalf("assignment changed shares %d %d %v", shares, unchanged, err)
		}
	}
	patch("reader", bind("systemusers", recipient), 403, "*") // no assign
	exec(`INSERT INTO role_grants VALUES($1,$2,'assign','basic')`, f.groupRole, f.childSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='assign'`, f.groupRole, f.childSet)
	patch("reader", bind("systemusers", recipient), 403, "*") // no owner field write
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','write')`, f.groupRole, f.childSet)
	defer exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid' AND operation='write'`, f.groupRole, f.childSet)
	patch("reader", bind("systemusers", recipient), 403, "*") // no target appendto
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','appendto','global')`, f.groupRole)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers' AND operation='appendto'`, f.groupRole)
	// Independent source field Read, source Write, source Read and target
	// Read cannot be borrowed from any other source or operation grant.
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid' AND operation='read'`, f.groupRole, f.childSet)
	patch("reader", bind("systemusers", recipient), 403, "*")
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','read')`, f.groupRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.groupRole, f.childSet)
	patch("reader", bind("systemusers", recipient), 403, "*")
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.groupRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers' AND operation='read'`, f.groupRole)
	patch("reader", bind("systemusers", recipient), 403, "*")
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','read','global')`, f.groupRole)
	exec(`DELETE FROM role_grants WHERE role_id IN ($1,$2) AND entity=$3 AND operation='read'`, f.groupRole, f.directRole, f.childSet)
	patch("reader", bind("systemusers", recipient), 403, "*")
	exec(`INSERT INTO role_grants VALUES($1,$3,'read','basic'),($2,$3,'read','basic')`, f.groupRole, f.directRole, f.childSet)
	// A source Read share and scoped Write alone cannot authorize Assign.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.groupRole, f.childSet)
	request("PATCH", base+f.childSet+"("+f.id(92)+")", "reader", bind("systemusers", recipient), 404, http.Header{"If-Match": {"*"}})
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.groupRole, f.childSet)
	request("PATCH", base+f.childSet+"("+f.id(93)+")", "reader", bind("systemusers", "4eb2dc2e-5661-4a9a-b0b9-0e2f23d38f99"), 404, http.Header{"If-Match": {"*"}})
	patch("admin", bind("systemusers", otherBU), 403, "*")
	exec(`UPDATE principals SET active=false WHERE id=$1`, recipient)
	patch("admin", bind("systemusers", recipient), 403, "*")
	exec(`UPDATE principals SET active=true WHERE id=$1`, recipient)
	exec(`DELETE FROM principal_roles WHERE principal_id=$1`, recipient)
	patch("admin", bind("systemusers", recipient), 403, "*")
	exec(`INSERT INTO principal_roles VALUES($1,$2)`, recipient, f.directRole)
	patch("admin", bind("teams", mappedFixtureTeamID), 400, "*")
	patch("admin", `{"ownerid@odata.bind":null}`, 400, "*")
	patch("admin", strings.TrimSuffix(bind("systemusers", recipient), "}")+`,"rank_code":8}`, 400, "*")
	patch("admin", `{"_ldv_owner_id":"`+recipient+`"}`, 400, "*")
	request("PATCH", base+f.childSet+"(title='assign-fixture')", "admin", bind("systemusers", recipient), 400, http.Header{"If-Match": {"*"}})
	// No upsert, create, scalar property or $ref bypass.
	patch("admin", bind("systemusers", recipient), 404, "")
	request("PUT", path+"/ownerid/$ref", "admin", `{"@odata.id":"`+ref("systemusers", recipient)+`"}`, 400, nil)
	refMedia, refBody := changesetBody(t, "PUT "+path+"/ownerid/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n"+`{"@odata.id":"`+ref("systemusers", recipient)+`"}`)
	refH, refRaw := request("POST", base+"$batch", "admin", refBody, 200, http.Header{"Content-Type": {refMedia}})
	refOK, refResults := readChangesetResults(t, &http.Response{StatusCode: 200, Header: refH, Body: io.NopCloser(strings.NewReader(refRaw))})
	if refOK || len(refResults) != 1 || refResults[0].status != 400 {
		t.Fatalf("reference assignment bypass %+v", refResults)
	}

	assertOwner("", mappedFixtureTeamID)
	// A migration-defined arbitrary FK on a private owner column must
	// not become a route into unrelated data, even for administrators.
	exec(`CREATE TABLE record_data.assignment_shadow(id uuid PRIMARY KEY)`)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT assignment_shadow_fk FOREIGN KEY(_ldv_owner_id) REFERENCES record_data.assignment_shadow(id) NOT VALID`)
	patch("admin", bind("systemusers", recipient), 500, "*")
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT assignment_shadow_fk`)
	exec(`DROP TABLE record_data.assignment_shadow`)
	assertOwner("", mappedFixtureTeamID)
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
	// Re-evaluate scope after an assignment in an atomic changeset.
	// The former team owner cannot use its old Write scope on the next
	// operation; the entire change including the ETag must roll back.
	media, body := changesetBody(t, "PATCH "+path+" HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: "+version+"\r\n\r\n"+bind("systemusers", recipient), "PATCH "+path+" HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n"+`{"rank_code":9}`)
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("assignment rollback %+v", results)
	}
	assertOwner("", mappedFixtureTeamID)
	h, _ = get(path, "reader", 200)
	if h.Get("ETag") != version {
		t.Fatal("rolled back assignment advanced version")
	}
	patch("reader", bind("systemusers", recipient), 204, version)
	assertOwner(recipient, "")
	get(path, "reader", 404)
	h, raw = get(path+"/ownerid", "admin", 200)
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil || row["ownerid"] != recipient || row["fullname"] != "Assignee" {
		t.Fatalf("new owner %+v %v", row, err)
	}
	patch("admin", bind("systemusers", recipient), 412, version)
	patch("reader", bind("systemusers", recipient), 404, version)
	assertOwner(recipient, "")
}
