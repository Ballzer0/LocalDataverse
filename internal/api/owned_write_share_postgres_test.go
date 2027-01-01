package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The strict tracked route, typed directories and Basic roles are provided
// by the surrounding sharing fixture. Seed only through the migration owner.
func testScalarWriteSharesHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture, id string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err == nil {
			t.Fatalf("invalid Write share configuration accepted")
		}
	}
	path := base + f.childSet + "(" + id + ")"
	alt := base + f.childSet + "(title='http-grant-share')"
	star := http.Header{"If-Match": {"*"}}
	patch := func(address, who, body string, status int) {
		t.Helper()
		request("PATCH", address, who, body, status, star)
	}
	get := func(who string, status int) { t.Helper(); request("GET", path, who, "", status, nil) }
	rank := func(want int) {
		t.Helper()
		var actual int
		if err := db.QueryRow(ctx, `SELECT rank_code FROM record_data.owned_read_rows WHERE id=$1`, id).Scan(&actual); err != nil || actual != want {
			t.Fatalf("rank %d want %d %v", actual, want, err)
		}
	}
	const insert = `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,$4,$5,true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`
	share := func(grantee string, team bool, op string) {
		t.Helper()
		exec(insert, f.childTable, id, grantee, team, op)
	}
	reject(insert, f.childTable, id, readerID, false, "write") // flag default false
	reject(`UPDATE catalog_record_routes SET allow_owned_write_shares=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_write_shares=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_write=false,allow_owned_write_shares=false,allow_owned_assign_user=false,allow_owned_delete=false WHERE table_id=$1`, f.childTable)
		exec(`UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1 AND logical_name='private_note'`, f.childTable)
		exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid'`, f.directRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND ((entity=$2 AND operation IN ('write','assign','delete')) OR (entity='systemusers' AND operation='appendto'))`, f.directRole, f.childSet)
	}()
	reject(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'write')`, f.childTable, id, readerID)
	reject(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'write',true,$3)`, f.childTable, id, readerID)
	reject(insert, f.childTable, id, readerID, false, "delete")
	share(readerID, false, "write")
	reject(`UPDATE catalog_record_routes SET allow_owned_write_shares=false WHERE table_id=$1`, f.childTable)
	reject(`UPDATE catalog_record_routes SET allow_owned_revoke_read=false WHERE table_id=$1`, f.childTable)
	get("reader-no-groups", 404)
	patch(path, "reader-no-groups", `{"rank_code":11}`, 403) // underlying Write required
	rank(7)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.directRole, f.childSet)
	patch(path, "reader-no-groups", `{"rank_code":11}`, 204)
	rank(11)
	get("reader-no-groups", 404)                            // Write cannot supply Read
	patch(alt, "reader-no-groups", `{"rank_code":12}`, 404) // alternate needs Read
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='private_note'`, f.childTable)
	patch(path, "reader-no-groups", `{"rank_code":12,"private_note":"denied"}`, 403)
	rank(11)
	share(readerID, false, "read")
	patch(alt, "reader-no-groups", `{"rank_code":12}`, 204)
	rank(12)
	// A concrete ETag still applies only after the scoped Write gate.
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_version`)
	exec(`UPDATE catalog_record_routes SET allow_owned_version=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_owned_version=false WHERE table_id=$1`, f.childTable)
		exec(`DROP TRIGGER ldv_version ON record_data.owned_read_rows`)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN _ldv_version`)
	}()
	hv, _ := request("GET", path, "reader-no-groups", "", 200, nil)
	v := hv.Get("ETag")
	if v == "" {
		t.Fatal("missing shared record ETag")
	}
	request("PATCH", path, "reader-no-groups", `{"rank_code":12}`, 204, http.Header{"If-Match": {v}})
	request("PATCH", path, "reader-no-groups", `{"rank_code":99}`, 412, http.Header{"If-Match": {v}})
	rank(12)
	// The existing-row upsert branch consumes the same share only
	// after independent creation permission, route and field checks.
	exec(`UPDATE catalog_record_routes SET allow_owned_create=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='rank_code'`, f.childTable)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_owned_create=false WHERE table_id=$1`, f.childTable)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1 AND logical_name='rank_code'`, f.childTable)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, f.directRole, f.childSet)
	}()
	request("PATCH", path, "reader-no-groups", `{"rank_code":99}`, 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','basic')`, f.directRole, f.childSet)
	request("PATCH", path, "reader-no-groups", `{"rank_code":12}`, 204, nil)
	rank(12)
	// Assignment and Delete must not consume a scalar Write share.
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_user=true,allow_owned_delete=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	exec(`INSERT INTO role_grants VALUES($1,$2,'assign','global'),($1,$2,'delete','basic'),($1,'systemusers','appendto','global')`, f.directRole, f.childSet)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','read'),($1,$2,'ownerid','write')`, f.directRole, f.childSet)
	patch(path, "reader", `{"ownerid@odata.bind":"`+f.origin+base+"systemusers("+readerID+")\"}", 404)
	request("DELETE", path, "reader-no-groups", "", 404, nil)
	// Remove the direct Write fact while retaining Read.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='write'`, f.childTable, id, readerID)
	patch(path, "reader-no-groups", `{"rank_code":13}`, 404)
	request("PATCH", path, "reader-no-groups", `{"rank_code":99}`, 404, nil) // upsert cannot overwrite denied existing row
	get("reader-no-groups", 200)
	// Team shares require actual active mapped membership and underlying
	// DirectBasic or direct Write; team-only Basic is intentionally not enough.
	share(mappedFixtureTeamID, true, "write")
	share(mappedFixtureTeamID, true, "read")
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patch(path, "reader", `{"rank_code":13}`, 404)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.directRole, f.childSet)
	patch(path, "reader-no-groups", `{"rank_code":13}`, 404)
	patch(path, "reader-team-id-only", `{"rank_code":13}`, 404)
	patch(path, "reader", `{"rank_code":13}`, 204)
	rank(13)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	patch(path, "reader", `{"rank_code":14}`, 404)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	// Failed later operation rolls back an authorized scalar update.
	first := "PATCH " + path + " HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n" + `{"rank_code":14}`
	bad := "PATCH " + base + f.childSet + "(" + f.id(99) + ") HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n" + `{"rank_code":15}`
	media, wire := changesetBody(t, first, bad)
	h, raw := request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("write share rollback %+v", results)
	}
	rank(13)
	media, wire = changesetBody(t, first)
	h, raw = request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 1 || results[0].status != 204 {
		t.Fatalf("write share changeset %+v", results)
	}
	rank(14)
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, mappedFixtureTeamID, "team", "teamid"), 204, nil)
	patch(path, "reader", `{"rank_code":15}`, 404)
	get("reader-no-groups", 200) // unrelated direct Read survives revoke
	var shares int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND grantee_is_team`, f.childTable, id, mappedFixtureTeamID).Scan(&shares); err != nil || shares != 0 {
		t.Fatalf("team shares survived %d %v", shares, err)
	}
	rank(14)
	// A newly created incarnation cannot inherit a delayed Write fact.
	share(readerID, false, "write")
	var generation string
	if err := db.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, id).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	exec(`DELETE FROM record_data.owned_read_rows WHERE id=$1`, id)
	exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_business_unit) SELECT $1,'http-grant-share','grant private',$2::uuid,business_unit FROM principals WHERE id=$2`, id, adminID)
	reject(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'write',true,$4)`, f.childTable, id, readerID, generation)
	patch(path, "reader-no-groups", `{"rank_code":99}`, 404)
	rank(7)
	// Route issuance is separate from consumption. Write-only grants must
	// not manufacture Read, and combined rights require both flags/privileges.
	grant := func(who, body, mask string, status int) {
		t.Helper()
		request("POST", base+grantAccessAction, who, strings.Replace(body, "ReadAccess", mask, 1), status, nil)
	}
	userBody := grantBody("owned_read_row", "id", id, readerID)
	teamBody := grantTeamBody("owned_read_row", "id", id, mappedFixtureTeamID)
	count := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id).Scan(&n); err != nil || n != want {
			t.Fatalf("share facts %d want %d: %v", n, want, err)
		}
	}
	grant("admin", userBody, "WriteAccess", 404)
	reject(`UPDATE catalog_record_routes SET allow_owned_grant_write=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_write=true WHERE table_id=$1`, f.childTable)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	grant("admin", userBody, "ReadAccess, WriteAccess", 403)
	count(0)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.groupRole, f.childSet)
	grant("reader", grantBody("owned_read_row", "id", f.id(96), adminID), "WriteAccess", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.groupRole, f.childSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.directRole, f.childSet)
	grant("admin", userBody, "WriteAccess", 204)
	grant("admin", userBody, "WriteAccess", 204)
	count(1)
	get("reader-no-groups", 404)
	patch(path, "reader-no-groups", `{"rank_code":18}`, 204)
	rank(18)
	grant("admin", userBody, "WriteAccess, ReadAccess", 204)
	count(2)
	get("reader-no-groups", 200)
	// Shared Read and Write plus global Share still do not permit delegation.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	grant("reader", userBody, "WriteAccess", 404)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, readerID, "systemuser", "systemuserid"), 204, nil)
	count(0)
	// A disabled read-grant kind does not block Write-only, but must
	// reject combined requests before issuing either right.
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=false WHERE table_id=$1`, f.childTable)
	grant("admin", userBody, "ReadAccess, WriteAccess", 404)
	count(0)
	// Underlying recipient Read is needed even for Write-only.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.directRole, f.childSet)
	grant("admin", userBody, "WriteAccess", 403)
	count(0)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.directRole, f.childSet)
	// Independent batch operation with ONLY the Write issuance flag.
	media, wire = mixedBatchBody(t, mixedTestGroup{operations: []string{changePost(base+grantAccessAction, strings.Replace(userBody, "ReadAccess", "WriteAccess", 1))}})
	_, raw = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	if !strings.Contains(raw, "204 No Content") {
		t.Fatalf("independent Write grant %s", raw)
	}
	count(1)
	get("reader-no-groups", 404)
	patch(path, "reader-no-groups", `{"rank_code":18}`, 204)
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, readerID, "systemuser", "systemuserid"), 204, nil)
	count(0)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_team_read=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_grant_team_read=false WHERE table_id=$1`, f.childTable)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.groupRole, f.childSet)
	grant("admin", teamBody, "ReadAccess, WriteAccess", 403)
	count(0)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.groupRole, f.childSet)
	// Restore the surrounding assignment fixture's existing group Write.
	combined := strings.Replace(teamBody, "ReadAccess", "ReadAccess, WriteAccess", 1)
	badGrant := strings.Replace(combined, id, f.id(99), 1)
	media, wire = changesetBody(t, changePost(base+grantAccessAction, combined), changePost(base+grantAccessAction, badGrant))
	h, raw = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("combined grant rollback %+v", results)
	}
	count(0)
	media, wire = changesetBody(t, changePost(base+grantAccessAction, combined))
	h, raw = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 1 || results[0].status != 204 {
		t.Fatalf("combined grant commit %+v", results)
	}
	count(2)
	patch(path, "reader", `{"rank_code":19}`, 204)
	patch(path, "reader-team-id-only", `{"rank_code":99}`, 404)
	rank(19)
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, mappedFixtureTeamID, "team", "teamid"), 204, nil)
	count(0)
	patch(path, "reader", `{"rank_code":99}`, 404)
	testModifyAccessHTTP(t, ctx, db, request, base, f, id)
	testTrackedDeleteSharesHTTP(t, ctx, db, request, base, f, id)
}
