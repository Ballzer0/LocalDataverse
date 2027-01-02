package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testDirectionalShareIssuanceHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool,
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
			t.Fatal("invalid directional issuance configuration accepted")
		}
	}
	user := grantBody("owned_read_row", "id", id, readerID)
	team := grantTeamBody("owned_read_row", "id", id, mappedFixtureTeamID)
	mask := func(body, rights string) string { return strings.Replace(body, "ReadAccess", rights, 1) }
	action := func(name, who, body, rights string, status int) {
		t.Helper()
		h, raw := request("POST", base+name, who, mask(body, rights), status, nil)
		if status == 204 && (raw != "" || h.Get("OData-EntityId") != "" || h.Get("OData-Version") != "4.0") {
			t.Fatalf("directional action response %s %v", raw, h)
		}
	}
	facts := func(direct, group string) {
		t.Helper()
		var a, b string
		var n int
		err := db.QueryRow(ctx, `SELECT COALESCE(string_agg(operation,',' ORDER BY operation) FILTER(WHERE grantee_id=$3 AND NOT grantee_is_team),''),
        COALESCE(string_agg(operation,',' ORDER BY operation) FILTER(WHERE grantee_id=$4 AND grantee_is_team),''),
        count(*) FILTER(WHERE NOT lifecycle OR NOT ((grantee_id=$3 AND NOT grantee_is_team) OR (grantee_id=$4 AND grantee_is_team)))
        FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id, readerID, mappedFixtureTeamID).Scan(&a, &b, &n)
		if err != nil || a != direct || b != group || n != 0 {
			t.Fatalf("directional facts %q %q %d want %q %q: %v", a, b, n, direct, group, err)
		}
	}
	reject(`UPDATE catalog_record_routes SET allow_owned_grant_append=true WHERE table_id=$1`, f.childTable)
	reject(`UPDATE catalog_record_routes SET allow_owned_grant_appendto=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_append_shares=true,allow_owned_appendto_shares=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_append=false,allow_owned_grant_appendto=false,allow_owned_append_shares=false,allow_owned_appendto_shares=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM role_grants WHERE role_id IN ($1,$2) AND entity=$3 AND operation IN ('append','appendto')`, f.directRole, f.groupRole, f.childSet)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation IN ('share','write')`, f.directRole, f.childSet)
	}()
	action(grantAccessAction, "admin", user, "AppendAccess", 404)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_append=true WHERE table_id=$1`, f.childTable)
	action(grantAccessAction, "admin", user, "AppendAccess,AppendToAccess", 404)
	action(grantAccessAction, "admin", user, "AppendAccess", 403)
	facts("", "")
	exec(`INSERT INTO role_grants VALUES($1,$3,'append','basic'),($1,$3,'appendto','basic'),($2,$3,'append','basic'),($2,$3,'appendto','basic')`, f.directRole, f.groupRole, f.childSet)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_appendto=true WHERE table_id=$1`, f.childTable)
	action(modifyAccessAction, "admin", user, "AppendToAccess", 404)
	path := base + f.childSet + "(" + id + ")"
	before, _ := request("GET", path, "admin", "", 200, nil)
	action(grantAccessAction, "admin", user, "AppendAccess", 204)
	facts("append", "")
	request("GET", path, "reader-no-groups", "", 404, nil) // direction never gives Read
	action(grantAccessAction, "admin", user, "ReadAccess,WriteAccess,AppendToAccess", 204)
	facts("append,appendto,read,write", "")
	// Underlying opposite privilege, Write and Read each remain mandatory.
	for _, op := range []string{"appendto", "write", "read"} {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation=$3`, f.directRole, f.childSet, op)
		action(modifyAccessAction, "admin", user, "AppendToAccess", 403)
		facts("append,appendto,read,write", "")
		exec(`INSERT INTO role_grants VALUES($1,$2,$3,'basic')`, f.directRole, f.childSet, op)
	}
	action(grantAccessAction, "admin", team, "AppendToAccess,AppendAccess", 204)
	facts("append,appendto,read,write", "append,appendto")
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	action(grantAccessAction, "reader-no-groups", team, "AppendAccess", 404) // shared Write isn't ordinary Write
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	// Team directory may be inaccessible to this requester; test direct user to isolate scope.
	action(grantAccessAction, "reader-no-groups", user, "AppendAccess", 404) // shared Append cannot delegate
	action(grantAccessAction, "reader-no-groups", user, "AppendToAccess", 404)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation IN ('share','write')`, f.directRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='append'`, f.groupRole, f.childSet)
	action(modifyAccessAction, "admin", team, "AppendAccess", 403)
	facts("append,appendto,read,write", "append,appendto")
	exec(`INSERT INTO role_grants VALUES($1,$2,'append','basic')`, f.groupRole, f.childSet)
	// Omitted rights are removed only if every member commits.
	replacement := mask(user, "AppendToAccess")
	bad := strings.Replace(replacement, id, f.id(99), 1)
	media, wire := changesetBody(t, changePost(base+modifyAccessAction, replacement), changePost(base+modifyAccessAction, bad))
	h, raw := request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("directional rollback %+v", results)
	}
	facts("append,appendto,read,write", "append,appendto")
	media, wire = mixedBatchBody(t, mixedTestGroup{operations: []string{changePost(base+modifyAccessAction, replacement)}})
	_, raw = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	if !strings.Contains(raw, "204 No Content") {
		t.Fatalf("directional batch %s", raw)
	}
	facts("appendto", "append,appendto")
	action(modifyAccessAction, "admin", team, "AppendAccess", 204)
	facts("appendto", "append")
	after, _ := request("GET", path, "admin", "", 200, nil)
	if before.Get("ETag") == "" || before.Get("ETag") != after.Get("ETag") {
		t.Fatal("directional sharing changed ETag")
	}
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, readerID, "systemuser", "systemuserid"), 204, nil)
	facts("", "append")
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, mappedFixtureTeamID, "team", "teamid"), 204, nil)
	facts("", "")
}
