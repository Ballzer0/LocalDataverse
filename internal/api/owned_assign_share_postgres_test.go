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

// The surrounding tracked fixture has both identity directories, ownerid
// mapping, ordinary scalar updates, role field grants and revocation.
func testTrackedAssignSharesHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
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
			t.Fatal("invalid assign-share fact/config accepted")
		}
	}
	id := f.id(97)
	path := base + f.childSet + "(" + id + ")"
	exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_business_unit)
		SELECT $1,'http-assign-share','protected',$2,business_unit FROM principals WHERE id=$3`, id, adminID, readerID)
	defer exec(`DELETE FROM record_data.owned_read_rows WHERE id=$1`, id)
	const insert = `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,$4,$5,true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`
	seed := func(recipient string, team bool, op string) {
		t.Helper()
		exec(insert, f.childTable, id, recipient, team, op)
	}
	reject(insert, f.childTable, id, readerID, false, "assign")
	reject(`UPDATE catalog_record_routes SET allow_owned_assign_shares=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_shares=true,allow_owned_inspect_shares=true,allow_owned_inspect_principal=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id)
		exec(`UPDATE catalog_record_routes SET allow_owned_assign_shares=false,allow_owned_inspect_shares=false,allow_owned_inspect_principal=false WHERE table_id=$1`, f.childTable)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
		exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='assign'`, f.directRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers' AND operation='read'`, f.directRole)
	}()
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='assign'`, f.directRole, f.childSet)
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','read','global')`, f.directRole)
	reject(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'assign')`, f.childTable, id, readerID)
	seed(readerID, false, "assign")
	reject(`UPDATE catalog_record_routes SET allow_owned_assign_shares=false WHERE table_id=$1`, f.childTable)
	reject(`UPDATE catalog_record_routes SET allow_owned_assign_user=false,allow_owned_assign_team=false WHERE table_id=$1`, f.childTable)
	reject(`UPDATE catalog_record_routes SET allow_owned_revoke_read=false WHERE table_id=$1`, f.childTable)
	patch := func(who, address string, status int) {
		t.Helper()
		request("PATCH", address, who, `{"ownerid@odata.bind":"`+f.origin+base+"systemusers("+readerID+")\"}", status, http.Header{"If-Match": {"*"}})
	}
	getMask := func(who string, status int, want string) {
		t.Helper()
		_, raw := request("GET", base+principalInspectionAddress(readerID, f.childSet, id), who, "", status, nil)
		if status == 200 {
			var result map[string]string
			if err := json.Unmarshal([]byte(raw), &result); err != nil || result["AccessRights"] != want {
				t.Fatalf("effective share mask got %s want %s (%v)", raw, want, err)
			}
		}
	}
	inspect := func(want string) {
		t.Helper()
		_, raw := request("GET", base+inspectionAddress(f.childSet, id), "admin", "", 200, nil)
		if !strings.Contains(raw, `"AccessMask":"`+want+`"`) {
			t.Fatalf("explicit mask missing %q in %s", want, raw)
		}
	}
	inspect("AssignAccess")
	// HTTP issuance deliberately remains disabled, even when consumption
	// is enabled and a fact exists; typed action masks remain closed.
	for _, action := range []string{grantAccessAction, modifyAccessAction} {
		request("POST", base+action, "admin", strings.Replace(grantBody("owned_read_row", "id", id, readerID), "ReadAccess", "AssignAccess", 1), 400, nil)
	}
	getMask("reader-no-groups", 404, "")
	patch("reader-no-groups", path, 404)
	// Isolate the independent source Read condition from the Write gate.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patch("reader-no-groups", path, 404)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	seed(readerID, false, "read")
	seed(readerID, false, "write")
	getMask("reader-no-groups", 200, "ReadAccess, WriteAccess")
	inspect("ReadAccess, WriteAccess, AssignAccess")
	patch("reader-no-groups", path, 404) // scalar Write share never authorizes assignment
	request("DELETE", path, "reader-no-groups", "", 404, nil)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	getMask("reader-no-groups", 200, "ReadAccess, WriteAccess, AssignAccess")
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid' AND operation='write'`, f.directRole, f.childSet)
	getMask("reader-no-groups", 200, "ReadAccess, WriteAccess")
	patch("reader-no-groups", path, 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','write')`, f.directRole, f.childSet)
	request("POST", base+grantAccessAction, "reader-no-groups", grantBody("owned_read_row", "id", id, readerID), 404, nil)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='assign'`, f.directRole, f.childSet)
	getMask("reader-no-groups", 200, "ReadAccess, WriteAccess")
	patch("reader-no-groups", path, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'assign','basic')`, f.directRole, f.childSet)
	// Revocation removes all rights of only that typed recipient. A
	// separate direct Read and mapped team Assign tests claim isolation.
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, readerID, "systemuser", "systemuserid"), 204, nil)
	getMask("reader-no-groups", 404, "")
	seed(readerID, false, "read")
	seed(mappedFixtureTeamID, true, "assign")
	getMask("reader", 200, "ReadAccess, WriteAccess, AssignAccess")
	getMask("reader-no-groups", 200, "ReadAccess, WriteAccess")
	getMask("reader-team-id-only", 200, "ReadAccess, WriteAccess")
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	getMask("reader", 200, "ReadAccess, WriteAccess")
	inspect("AssignAccess") // dormant explicit grant remains revocable
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	// No assignment by an alternate key, even when the source is readable.
	patch("reader", base+f.childSet+"(title='http-assign-share')", 400)
	modify := grantTeamBody("owned_read_row", "id", id, mappedFixtureTeamID)
	media, body := changesetBody(t, changePost(base+modifyAccessAction, modify), changePost(base+modifyAccessAction, strings.Replace(modify, id, f.id(99), 1)))
	h, raw := request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("Assign replacement rollback %+v", results)
	}
	getMask("reader", 200, "ReadAccess, WriteAccess, AssignAccess")
	request("POST", base+modifyAccessAction, "admin", modify, 204, nil)
	getMask("reader", 200, "ReadAccess, WriteAccess")
	seed(mappedFixtureTeamID, true, "assign")
	// Successful scoped change to a real same-BU recipient preserves the
	// primary identity, generation and all explicit facts.
	var before, after, owner string
	if err := db.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	patch("reader", path, 204)
	if err := db.QueryRow(ctx, `SELECT i.generation_id::text,r._ldv_owner_id::text FROM ldv_internal.custom_record_identities i JOIN record_data.owned_read_rows r ON r.id=i.record_id WHERE i.table_id=$1 AND i.record_id=$2`, f.childTable, id).Scan(&after, &owner); err != nil || before != after || owner != readerID {
		t.Fatalf("assigned identity %s %s %v", after, owner, err)
	}
	inspect("ReadAccess, AssignAccess")
	request("DELETE", path, "admin", "", 204, nil)
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("Assign facts survived delete %d %v", count, err)
	}
}
