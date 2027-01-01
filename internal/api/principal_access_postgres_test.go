package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testPrincipalAccessHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture, id string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	get := func(who, user, target string, status int, want string) {
		t.Helper()
		_, raw := request("GET", base+principalInspectionAddress(user, f.childSet, target), who, "", status, http.Header{"If-None-Match": {"null"}})
		if status == 200 {
			var out map[string]string
			if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out) != 2 || out["@odata.context"] != "$metadata#"+crmTypeNamespace+"RetrievePrincipalAccessResponse" || out["AccessRights"] != want {
				t.Fatalf("rights %s want %s: %s %v", who, want, raw, err)
			}
		}
	}
	all := "ReadAccess, WriteAccess, DeleteAccess, ShareAccess"
	withAssign := all + ", AssignAccess"
	get("admin", adminID, id, 404, "")
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_owned_inspect_principal=true WHERE table_id=$1`, f.parentTable); err == nil {
		t.Fatal("untracked principal inspection opt-in accepted")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_inspect_principal=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_inspect_principal=false WHERE table_id=$1`, f.childTable)
	get("admin", adminID, id, 200, withAssign)
	get("admin", readerID, id, 403, "")
	get("reader", adminID, id, 403, "")
	get("reader", readerID, id, 404, "")
	get("reader", readerID, f.id(99), 404, "")
	get("reader-no-groups", readerID, id, 403, "") // separate System User Read gate
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','read','global')`, f.directRole)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers' AND operation='read'`, f.directRole)
	own := f.id(96)
	get("reader-no-groups", readerID, own, 200, withAssign)
	// Assignment requires ordinary scoped Write, Assign, owner field access
	// and at least one enabled directory with independent Read+AppendTo.
	ownPath := base + f.childSet + "(" + own + ")"
	bindSelf := `{"ownerid@odata.bind":"` + f.origin + base + "systemusers(" + readerID + ")\"}"
	patchOwn := func(status int) {
		t.Helper()
		request("PATCH", ownPath, "reader-no-groups", bindSelf, status, http.Header{"If-Match": {"*"}})
	}
	patchOwn(204)
	for _, op := range []string{"read", "write"} {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid' AND operation=$3`, f.directRole, f.childSet, op)
		get("reader-no-groups", readerID, own, 200, all)
		patchOwn(403)
		exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid',$3)`, f.directRole, f.childSet, op)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='assign'`, f.directRole, f.childSet)
	get("reader-no-groups", readerID, own, 200, all)
	patchOwn(403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'assign','global')`, f.directRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers' AND operation='appendto'`, f.directRole)
	get("reader-no-groups", readerID, own, 200, all)
	patchOwn(403)
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_user=false,allow_owned_assign_team=true WHERE table_id=$1`, f.childTable)
	get("reader-no-groups", readerID, own, 200, all)
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global'),($1,'teams','appendto','global')`, f.directRole)
	get("reader-no-groups", readerID, own, 200, withAssign)
	// With both routes enabled the forbidden user AppendTo gate must not
	// suppress independently eligible team assignment.
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_user=true WHERE table_id=$1`, f.childTable)
	get("reader-no-groups", readerID, own, 200, withAssign)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams' AND operation IN ('read','appendto')`, f.directRole)
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_user=true,allow_owned_assign_team=false WHERE table_id=$1`, f.childTable)
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','appendto','global')`, f.directRole)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	get("reader-no-groups", readerID, own, 200, all)
	patchOwn(400)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	get("reader-no-groups", readerID, own, 200, withAssign)
	// Real mapped team rights must not transfer to unclaimed/local-ID-only users.
	user := grantBody("owned_read_row", "id", id, readerID)
	team := grantTeamBody("owned_read_row", "id", id, mappedFixtureTeamID)
	grant := func(body, mask string) {
		t.Helper()
		request("POST", base+grantAccessAction, "admin", strings.Replace(body, "ReadAccess", mask, 1), 204, nil)
	}
	grant(user, "ReadAccess")
	grant(team, "WriteAccess, DeleteAccess")
	get("reader", readerID, id, 200, "ReadAccess, WriteAccess, DeleteAccess")
	request("PATCH", base+f.childSet+"("+id+")", "reader", bindSelf, 404, http.Header{"If-Match": {"*"}})
	// Ordinary global Write is sufficient, independently of the share.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	get("reader", readerID, id, 200, "ReadAccess, WriteAccess, DeleteAccess, AssignAccess")
	// Independent Basic Assign does not cover an administrator-owned row
	// even with a Read share and global Write. No operation shares supply it.
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='assign'`, f.directRole, f.childSet)
	get("reader", readerID, id, 200, "ReadAccess, WriteAccess, DeleteAccess")
	request("PATCH", base+f.childSet+"("+id+")", "reader", bindSelf, 404, http.Header{"If-Match": {"*"}})
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='assign'`, f.directRole, f.childSet)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	get("reader-no-groups", readerID, id, 200, "ReadAccess")
	get("reader-team-id-only", readerID, id, 200, "ReadAccess")
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	get("reader", readerID, id, 200, "ReadAccess")
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	// A share cannot substitute underlying operation privileges.
	for _, op := range []string{"write", "delete"} {
		exec(`DELETE FROM role_grants WHERE role_id IN ($1,$2) AND entity=$3 AND operation=$4`, f.directRole, f.groupRole, f.childSet, op)
		want := "ReadAccess, DeleteAccess"
		if op == "delete" {
			want = "ReadAccess, WriteAccess"
		}
		get("reader", readerID, id, 200, want)
		exec(`INSERT INTO role_grants VALUES($1,$3,$4,'basic'),($2,$3,$4,'basic')`, f.directRole, f.groupRole, f.childSet, op)
	}
	// Shared Write cannot become Share or field privileges; the source
	// row-level mask does not promise a particular field can be changed.
	request("PATCH", base+f.childSet+"("+id+")", "reader", `{"rank_code":23}`, 204, http.Header{"If-Match": {"*"}})
	request("PATCH", base+f.childSet+"("+id+")", "reader", `{"private_note":"unauthorized"}`, 403, http.Header{"If-Match": {"*"}})
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	get("reader", readerID, id, 200, all)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	// GET accepts the documented singleton single-quoted alias; no write
	// or version changes are performed when reading permissions.
	record := base + f.childSet + "(" + id + ")"
	before, _ := request("GET", record, "admin", "", 200, nil)
	single := base + "systemusers(" + readerID + ")/" + principalAccessQualified + "(Target=@target)?@target=" + url.QueryEscape("{'@odata.id':'"+f.childSet+"("+id+")'}")
	request("GET", single, "reader", "", 200, nil)
	after, _ := request("GET", record, "admin", "", 200, nil)
	if before.Get("ETag") == "" || before.Get("ETag") != after.Get("ETag") {
		t.Fatal("inspection changed ETag")
	}
	media, body := batchBody(t, batchGET(base+principalInspectionAddress(readerID, f.childSet, id)), batchGET(base+principalInspectionAddress(adminID, f.childSet, id)))
	h, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	parts := readBatchResults(t, 200, h, strings.NewReader(raw))
	if len(parts) != 2 || parts[0].status != 200 || parts[1].status != 403 || !strings.Contains(parts[0].body, "ReadAccess, WriteAccess, DeleteAccess") {
		t.Fatalf("principal access batch %+v", parts)
	}
	request("GET", base+principalInspectionAddress(readerID, f.childSet, id), "reader", "", 501, http.Header{"If-Match": {"*"}})
	// Revocation affects next read; no inaccessible target is disclosed.
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, mappedFixtureTeamID, "team", "teamid"), 204, nil)
	get("reader", readerID, id, 200, "ReadAccess")
	// Independently exercise direct-user shares, not only team ownership.
	grant(user, "WriteAccess, DeleteAccess")
	get("reader-no-groups", readerID, id, 200, "ReadAccess, WriteAccess, DeleteAccess")
	exec(`DELETE FROM role_grants WHERE role_id IN ($1,$2) AND entity=$3 AND operation='read'`, f.directRole, f.groupRole, f.childSet)
	get("reader", readerID, id, 403, "")
	exec(`INSERT INTO role_grants VALUES($1,$3,'read','basic'),($2,$3,'read','basic')`, f.directRole, f.groupRole, f.childSet)
	get("reader-no-groups", readerID, id, 200, "ReadAccess, WriteAccess, DeleteAccess")
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, readerID, "systemuser", "systemuserid"), 204, nil)
	get("reader", readerID, id, 404, "")
	// Route availability is independent of the caller's underlying role.
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_delete=false,allow_owned_delete_shares=false,allow_owned_delete=false WHERE table_id=$1`, f.childTable)
	get("admin", adminID, id, 200, "ReadAccess, WriteAccess, ShareAccess, AssignAccess")
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_delete=true,allow_owned_delete_shares=true,allow_owned_delete=true WHERE table_id=$1`, f.childTable)
	// Inspection itself does not depend on enabling sharing or mutations.
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=false,allow_owned_grant_team_read=false,
		allow_owned_grant_write=false,allow_owned_write_shares=false,allow_owned_grant_delete=false,
		allow_owned_delete_shares=false,allow_owned_modify_share=false,allow_owned_revoke_read=false,
		allow_owned_assign_user=false,allow_owned_assign_team=false,allow_owned_update=false,allow_owned_delete=false WHERE table_id=$1`, f.childTable)
	get("admin", adminID, id, 200, "ReadAccess")
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=true,allow_owned_grant_team_read=true,
		allow_owned_grant_write=true,allow_owned_write_shares=true,allow_owned_grant_delete=true,
		allow_owned_delete_shares=true,allow_owned_modify_share=true,allow_owned_revoke_read=true,
		allow_owned_assign_user=true,allow_owned_update=true,allow_owned_delete=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=false,allow_user_directory_read=false WHERE entity_set_name='systemusers'`)
	get("admin", adminID, id, 404, "")
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true,allow_user_directory_read=true WHERE entity_set_name='systemusers'`)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='id'`, f.childTable)
	get("admin", adminID, id, 404, "")
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='id'`, f.childTable)
	// Native write/delete guards are reused, not replaced with mere role checks.
	exec(`CREATE TABLE record_data.inspection_cascade_child(id uuid PRIMARY KEY,parent_id uuid REFERENCES record_data.owned_read_rows(id) ON DELETE CASCADE)`)
	get("admin", adminID, id, 500, "")
	exec(`DROP TABLE record_data.inspection_cascade_child`)
	get("admin", adminID, id, 200, withAssign)
	exec(`CREATE TABLE record_data.inspection_owner_alias(id uuid PRIMARY KEY)`)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT inspection_owner_alias_fk FOREIGN KEY(_ldv_owner_id) REFERENCES record_data.inspection_owner_alias(id) NOT VALID`)
	get("admin", adminID, id, 500, "")
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT inspection_owner_alias_fk`)
	exec(`DROP TABLE record_data.inspection_owner_alias`)
	get("admin", adminID, id, 200, withAssign)
}
