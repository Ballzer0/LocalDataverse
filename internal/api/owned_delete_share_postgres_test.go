package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Reuse the strict, versioned, registered-team route. Verify both
// migration-seeded facts and independently enabled HTTP issuance.
func testTrackedDeleteSharesHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool,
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
			t.Fatalf("invalid Delete fact/configuration accepted")
		}
	}
	path := base + f.childSet + "(" + id + ")"
	alt := base + f.childSet + "(title='http-grant-share')"
	const insert = `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation)
 SELECT table_id,record_id,$3,$4,$5,true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`
	share := func(recipient string, team bool, op string) {
		t.Helper()
		exec(insert, f.childTable, id, recipient, team, op)
	}
	counts := func(shares, identities int) {
		t.Helper()
		var a, b int
		if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2),(SELECT count(*) FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2)`, f.childTable, id).Scan(&a, &b); err != nil || a != shares || b != identities {
			t.Fatalf("delete facts %d %d want %d %d %v", a, b, shares, identities, err)
		}
	}
	del := func(who, address string, status int) { t.Helper(); request("DELETE", address, who, "", status, nil) }
	get := func(who string, status int) http.Header {
		t.Helper()
		h, _ := request("GET", path, who, "", status, nil)
		return h
	}
	patch := func(who string, status int) {
		t.Helper()
		request("PATCH", path, who, `{"rank_code":21}`, status, http.Header{"If-Match": {"*"}})
	}
	reject(insert, f.childTable, id, readerID, false, "delete")
	reject(`UPDATE catalog_record_routes SET allow_owned_delete_shares=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_delete_shares=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_delete=false,allow_owned_delete_shares=false,allow_owned_modify_share=false WHERE table_id=$1`, f.childTable)
	}()
	reject(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'delete')`, f.childTable, id, readerID)
	share(readerID, false, "delete")
	reject(`UPDATE catalog_record_routes SET allow_owned_delete_shares=false WHERE table_id=$1`, f.childTable)
	reject(`UPDATE catalog_record_routes SET allow_owned_delete=false WHERE table_id=$1`, f.childTable)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.directRole, f.childSet)
	del("reader-no-groups", path, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, f.directRole, f.childSet)
	get("reader-no-groups", 404)
	patch("reader-no-groups", 404)
	del("reader-no-groups", alt, 404)
	counts(1, 1)
	// Delete share cannot bypass native side-effect guards or version checks.
	exec(`CREATE TABLE record_data.share_delete_child(id uuid PRIMARY KEY,parent_id uuid REFERENCES record_data.owned_read_rows(id) ON DELETE CASCADE)`)
	exec(`INSERT INTO record_data.share_delete_child VALUES($1,$1)`, id)
	del("reader-no-groups", path, 500)
	get("admin", 200)
	exec(`DROP TABLE record_data.share_delete_child`)
	before := get("admin", 200).Get("ETag")
	if before == "" {
		t.Fatal("missing version")
	}
	patch("admin", 204)
	request("DELETE", path, "reader-no-groups", "", 412, http.Header{"If-Match": {before}})
	counts(1, 1)
	// An authorized alternate address needs a completely independent Read.
	share(readerID, false, "read")
	get("reader-no-groups", 200)
	media, wire := changesetBody(t, changeDelete(alt), changeDelete(base+f.childSet+"("+f.id(99)+")"))
	h, raw := request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("shared Delete rollback %+v", results)
	}
	counts(2, 1)
	get("admin", 200)
	var old string
	if err := db.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, id).Scan(&old); err != nil {
		t.Fatal(err)
	}
	v := get("reader-no-groups", 200).Get("ETag")
	request("DELETE", alt, "reader-no-groups", "", 204, http.Header{"If-Match": {v}})
	counts(0, 0)
	get("admin", 404)
	recreate := func() {
		exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_business_unit) SELECT $1,'http-grant-share','grant private',$2::uuid,business_unit FROM principals WHERE id=$2`, id, adminID)
	}
	recreate()
	reject(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'delete',true,$4)`, f.childTable, id, readerID, old)
	del("reader-no-groups", path, 404)
	// Other rights do not supply Delete, and ModifyAccess prunes omitted
	// migration-managed Delete rights. Revoke removes all exact rights.
	share(readerID, false, "delete")
	exec(`UPDATE catalog_record_routes SET allow_owned_modify_share=true WHERE table_id=$1`, f.childTable)
	request("POST", base+modifyAccessAction, "admin", grantBody("owned_read_row", "id", id, readerID), 204, nil)
	counts(1, 1)
	get("reader-no-groups", 200)
	del("reader-no-groups", path, 404)
	share(readerID, false, "write")
	del("reader-no-groups", path, 404)
	share(mappedFixtureTeamID, true, "delete")
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.directRole, f.childSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, f.groupRole, f.childSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.groupRole, f.childSet)
	exec(`UPDATE group_roles SET direct_basic=false WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	defer exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	del("reader", path, 404)
	exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, f.directRole, f.childSet)
	del("reader-team-id-only", path, 404)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	del("reader", path, 404)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, mappedFixtureTeamID, "team", "teamid"), 204, nil)
	counts(2, 1)
	del("reader", path, 404)
	share(mappedFixtureTeamID, true, "delete")
	del("reader", path, 204)
	counts(0, 0)
	recreate()
	del("reader", path, 404)
	// Separate issuance from consumption, including combined masks.
	user := grantBody("owned_read_row", "id", id, readerID)
	team := grantTeamBody("owned_read_row", "id", id, mappedFixtureTeamID)
	mask := func(body, rights string) string { return strings.Replace(body, "ReadAccess", rights, 1) }
	action := func(name, who, body, rights string, status int) {
		t.Helper()
		request("POST", base+name, who, mask(body, rights), status, nil)
	}
	action(grantAccessAction, "admin", user, "DeleteAccess", 404)
	reject(`UPDATE catalog_record_routes SET allow_owned_grant_delete=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_delete=true WHERE table_id=$1`, f.childTable)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.directRole, f.childSet)
	action(grantAccessAction, "admin", user, "ReadAccess, DeleteAccess", 403)
	counts(0, 1)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, f.directRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.directRole, f.childSet)
	action(grantAccessAction, "admin", user, "DeleteAccess", 403)
	counts(0, 1)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.directRole, f.childSet)
	action(grantAccessAction, "admin", user, "DeleteAccess", 204)
	action(grantAccessAction, "admin", user, "DeleteAccess", 204)
	counts(1, 1)
	get("reader-no-groups", 404)
	patch("reader-no-groups", 404)
	action(grantAccessAction, "admin", user, "ReadAccess", 204)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	action(grantAccessAction, "reader-no-groups", team, "DeleteAccess", 404)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	counts(2, 1)
	before = get("admin", 200).Get("ETag")
	action(modifyAccessAction, "admin", user, "DeleteAccess", 204)
	counts(1, 1)
	get("reader-no-groups", 404)
	if get("admin", 200).Get("ETag") != before {
		t.Fatal("share changed ETag")
	}
	combined := mask(user, "WriteAccess, DeleteAccess, ReadAccess")
	media, wire = changesetBody(t, changePost(base+modifyAccessAction, combined), changePost(base+modifyAccessAction, strings.Replace(combined, id, f.id(99), 1)))
	h, raw = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("Delete mask rollback %+v", results)
	}
	counts(1, 1)
	get("reader-no-groups", 404)
	action(modifyAccessAction, "admin", user, "WriteAccess, DeleteAccess, ReadAccess", 204)
	counts(3, 1)
	get("reader-no-groups", 200)
	patch("reader-no-groups", 204)
	action(modifyAccessAction, "admin", user, "ReadAccess, WriteAccess", 204)
	counts(2, 1)
	del("reader-no-groups", path, 404)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.groupRole, f.childSet)
	action(grantAccessAction, "admin", team, "DeleteAccess", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, f.groupRole, f.childSet)
	media, wire = mixedBatchBody(t, mixedTestGroup{operations: []string{changePost(base+grantAccessAction, mask(team, "DeleteAccess"))}})
	_, raw = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	if !strings.Contains(raw, "204 No Content") {
		t.Fatalf("independent Delete grant %s", raw)
	}
	counts(3, 1)
	del("reader-team-id-only", path, 404)
	del("reader", path, 204)
	counts(0, 0)
	recreate()
	del("reader", path, 404)
	testSharedPrincipalsHTTP(t, ctx, db, request, base, f, id)
	testPrincipalAccessHTTP(t, ctx, db, request, base, f, id)
	testTrackedAssignSharesHTTP(t, ctx, db, request, base, f)
	testOwnedManyToManyWrites(t, ctx, db, request, base, f)
	testMixedOwnedManyToManyWrites(t, ctx, db, request, base, f)
	testOwnedLookupWrites(t, ctx, db, request, base, f)
	testOwnedUpdateMultipleHTTP(t, ctx, db, request, base, f)
}
