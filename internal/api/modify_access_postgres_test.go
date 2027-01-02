package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Reuse the strict tracked owned route and individually proven roles;
// this test begins with no facts on the target.
func testModifyAccessHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture, id string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const logical = "owned_read_row"
	path := base + f.childSet + "(" + id + ")"
	user := grantBody(logical, "id", id, readerID)
	team := grantTeamBody(logical, "id", id, mappedFixtureTeamID)
	mask := func(body, rights string) string { return strings.Replace(body, "ReadAccess", rights, 1) }
	action := func(name, who, body, rights string, status int) {
		t.Helper()
		h, raw := request("POST", base+name, who, mask(body, rights), status, nil)
		if status == 204 && (raw != "" || h.Get("OData-EntityId") != "" || h.Get("OData-Version") != "4.0") {
			t.Fatalf("incorrect action response %s %v", raw, h)
		}
	}
	facts := func(userRead, userWrite, teamRead, teamWrite bool) {
		t.Helper()
		var ur, uw, tr, tw, n int
		if err := db.QueryRow(ctx, `SELECT count(*) FILTER(WHERE grantee_id=$3 AND NOT grantee_is_team AND operation='read'),
   count(*) FILTER(WHERE grantee_id=$3 AND NOT grantee_is_team AND operation='write'),
   count(*) FILTER(WHERE grantee_id=$4 AND grantee_is_team AND operation='read'),
   count(*) FILTER(WHERE grantee_id=$4 AND grantee_is_team AND operation='write'),count(*)
   FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id, readerID, mappedFixtureTeamID).Scan(&ur, &uw, &tr, &tw, &n); err != nil || (ur == 1) != userRead || (uw == 1) != userWrite || (tr == 1) != teamRead || (tw == 1) != teamWrite || n != ur+uw+tr+tw {
			t.Fatalf("wrong exact share facts %d %d %d %d %d: %v", ur, uw, tr, tw, n, err)
		}
	}
	get := func(who string, status int) { t.Helper(); request("GET", path, who, "", status, nil) }
	patch := func(who string, status int) {
		t.Helper()
		request("PATCH", path, who, `{"rank_code":20}`, status, http.Header{"If-Match": {"*"}})
	}
	action(grantAccessAction, "admin", user, "ReadAccess, WriteAccess", 204)
	action(modifyAccessAction, "admin", user, "ReadAccess", 404) // independent flag
	facts(true, true, false, false)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_owned_modify_share=true WHERE table_id=$1`, f.parentTable); err == nil {
		t.Fatal("modify without tracked revocation enabled")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_modify_share=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_modify_share=false WHERE table_id=$1`, f.childTable)
	action(modifyAccessAction, "admin", team, "ReadAccess", 404) // existing exact fact required
	facts(true, true, false, false)
	action(grantAccessAction, "admin", team, "ReadAccess, WriteAccess", 204)
	facts(true, true, true, true)
	// Replace, not union. Team rights remain independent.
	before, _ := request("GET", path, "admin", "", 200, nil)
	action(modifyAccessAction, "admin", user, "ReadAccess", 204)
	after, _ := request("GET", path, "admin", "", 200, nil)
	if before.Get("ETag") == "" || before.Get("ETag") != after.Get("ETag") {
		t.Fatal("ModifyAccess changed record ETag")
	}
	facts(true, false, true, true)
	get("reader-no-groups", 200)
	patch("reader-no-groups", 404)
	patch("reader", 204)
	// Missing Write recipient role or disabled requested right must preserve
	// the old Read share, including when switching to a disjoint mask.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	action(modifyAccessAction, "admin", user, "WriteAccess", 403)
	facts(true, false, true, true)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.directRole, f.childSet)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_write=false WHERE table_id=$1`, f.childTable)
	action(modifyAccessAction, "admin", user, "WriteAccess", 404)
	facts(true, false, true, true)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_write=true WHERE table_id=$1`, f.childTable)
	// No re-delegation via shared rights.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	action(modifyAccessAction, "reader", user, "WriteAccess", 404)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	exec(`UPDATE principals SET active=false WHERE id=$1`, readerID)
	action(modifyAccessAction, "admin", user, "WriteAccess", 403)
	exec(`UPDATE principals SET active=true WHERE id=$1`, readerID)
	facts(true, false, true, true)
	action(modifyAccessAction, "admin", user, "None", 400)
	action(modifyAccessAction, "admin", user, "AppendAccess", 404)
	request("POST", base+modifyAccessAction, "admin", user, 501, http.Header{"If-Match": {"*"}})
	request("POST", base+modifyAccessAction+"?$select=id", "admin", user, 400, nil)
	// A successful prune followed by another failed member must leave the
	// original Read fact in place, and must not manufacture Write.
	writeOnly := mask(user, "WriteAccess")
	missing := strings.Replace(writeOnly, id, f.id(99), 1)
	media, wire := changesetBody(t, changePost(base+modifyAccessAction, writeOnly), changePost(base+modifyAccessAction, missing))
	h, raw := request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("modify rollback %+v", results)
	}
	facts(true, false, true, true)
	media, wire = mixedBatchBody(t, mixedTestGroup{operations: []string{changePost(base+modifyAccessAction, writeOnly)}})
	_, raw = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	if !strings.Contains(raw, "204 No Content") {
		t.Fatalf("independent modify %s", raw)
	}
	facts(false, true, true, true)
	get("reader-no-groups", 404)
	patch("reader-no-groups", 204)
	// Replace team rights in same transaction as revoking direct rights.
	media, wire = changesetBody(t, changePost(base+modifyAccessAction, team), changePost(base+revokeAccessAction, revokeBody(logical, "id", id, readerID, "systemuser", "systemuserid")))
	h, raw = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 2 || results[0].status != 204 || results[1].status != 204 {
		t.Fatalf("modify/revoke commit %+v", results)
	}
	facts(false, false, true, false)
	get("reader", 200)
	get("reader-team-id-only", 404)
	patch("reader", 404)
	action(modifyAccessAction, "admin", team, "WriteAccess, ReadAccess", 204)
	action(modifyAccessAction, "admin", team, "ReadAccess, WriteAccess", 204)
	facts(false, false, true, true)
	patch("reader", 204)
	request("POST", base+revokeAccessAction, "admin", revokeBody(logical, "id", id, mappedFixtureTeamID, "team", "teamid"), 204, nil)
	facts(false, false, false, false)
	testDirectionalShareIssuanceHTTP(t, ctx, db, request, base, f, id)
}
