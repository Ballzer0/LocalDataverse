package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testSharedPrincipalsHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture, id string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := base + inspectionAddress(f.childSet, id)
	get := func(who string, status int) string {
		t.Helper()
		_, raw := request("GET", path, who, "", status, http.Header{"If-None-Match": {"null"}})
		return raw
	}
	type access struct {
		Mask      string            `json:"AccessMask"`
		Principal map[string]string `json:"Principal"`
	}
	check := func(raw string, want map[string]string) {
		t.Helper()
		var response struct {
			Context string   `json:"@odata.context"`
			Entries []access `json:"PrincipalAccesses"`
		}
		if err := json.Unmarshal([]byte(raw), &response); err != nil || response.Context != "$metadata#"+crmTypeNamespace+"RetrieveSharedPrincipalsAndAccessResponse" || response.Entries == nil || len(response.Entries) != len(want) {
			t.Fatalf("inspection response %s %v", raw, err)
		}
		seen := map[string]bool{}
		for _, a := range response.Entries {
			typ := strings.TrimPrefix(a.Principal["@odata.type"], "#"+crmTypeNamespace)
			key := a.Principal["ownerid"]
			if typ != "systemuser" && typ != "team" || len(a.Principal) != 2 || key == "" {
				t.Fatalf("principal %v", a)
			}
			k := typ + ":" + key
			if seen[k] || want[k] != a.Mask {
				t.Fatalf("unexpected mask/recipient %+v", a)
			}
			seen[k] = true
		}
	}
	get("admin", 404)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_owned_inspect_shares=true WHERE table_id=$1`, f.parentTable); err == nil {
		t.Fatal("inspection allowed on untracked parent")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_inspect_shares=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_inspect_shares=false WHERE table_id=$1`, f.childTable)
	check(get("admin", 200), map[string]string{})
	request("GET", base+inspectionAddress(f.childSet, f.id(99)), "admin", "", 404, nil)
	request("GET", base+inspectionAddress(f.childSet, id)+"&$select=id", "admin", "", 400, nil)
	request("POST", path, "admin", "", 405, nil)
	request("GET", path, "admin", "", 501, http.Header{"If-Match": {"*"}})
	user := grantBody("owned_read_row", "id", id, readerID)
	team := grantTeamBody("owned_read_row", "id", id, mappedFixtureTeamID)
	grant := func(body, mask string) {
		t.Helper()
		request("POST", base+grantAccessAction, "admin", strings.Replace(body, "ReadAccess", mask, 1), 204, nil)
	}
	grant(user, "WriteAccess, ReadAccess, DeleteAccess")
	grant(team, "DeleteAccess")
	want := map[string]string{"systemuser:" + readerID: "ReadAccess, WriteAccess, DeleteAccess", "team:" + mappedFixtureTeamID: "DeleteAccess"}
	check(get("admin", 200), want)
	// Directory key aliases are a migration choice; the response uses
	// the exact advertised identity even without an inherited key.
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE entity_set_name='teams'`)
	plain := get("admin", 200)
	if !strings.Contains(plain, `"teamid":"`+mappedFixtureTeamID+`"`) || strings.Contains(plain, `"ownerid":"`+mappedFixtureTeamID+`"`) {
		t.Fatalf("plain directory key %s", plain)
	}
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE entity_set_name='teams'`)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=false,allow_team_directory_read=false WHERE entity_set_name='teams'`)
	get("admin", 404)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true,allow_team_directory_read=true WHERE entity_set_name='teams'`)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='id'`, f.childTable)
	get("admin", 404)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='id'`, f.childTable)
	// The doc's single-quoted alias and independent batch produce the same envelope.
	single := base + sharedPrincipalsFunction + "(Target=@target)?@target=" + url.QueryEscape("{'@odata.id':'"+f.childSet+"("+id+")'}")
	_, raw := request("GET", single, "admin", "", 200, nil)
	check(raw, want)
	media, body := batchBody(t, batchGET(path), batchGET(base+inspectionAddress(f.childSet, f.id(99))))
	h, raw := request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	parts := readBatchResults(t, 200, h, strings.NewReader(raw))
	if len(parts) != 2 || parts[0].status != 200 || parts[1].status != 404 {
		t.Fatalf("inspection batch %+v", parts)
	}
	check(parts[0].body, want)
	// Read share alone cannot authorize disclosure. Restore Share after
	// proving denial even for an independently readable row.
	get("reader", 404)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	get("reader", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'share','global')`, f.directRole, f.childSet)
	check(get("reader", 200), want)
	get("reader-no-groups", 403)
	for _, set := range []string{"systemusers", "teams"} {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, set)
		get("reader", 403)
		exec(`INSERT INTO role_grants VALUES($1,$2,'read','global')`, f.groupRole, set)
	}
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	// Known dormant facts can be revoked; raw group IDs and removed
	// identities must never be disclosed as actual local principals.
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	check(get("admin", 200), want)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	exec(`INSERT INTO principals(id,business_unit) SELECT $1,business_unit FROM principals WHERE id=$2`, mappedFixtureTeamID, readerID)
	defer exec(`DELETE FROM principals WHERE id=$1`, mappedFixtureTeamID)
	const seed = `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation)
	SELECT table_id,record_id,$3,$4,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`
	exec(seed, f.childTable, id, mappedFixtureTeamID, false)
	exec(seed, f.childTable, id, testGroup, true)
	want["systemuser:"+mappedFixtureTeamID] = "ReadAccess"
	check(get("admin", 200), want)
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", id, mappedFixtureTeamID, "team", "teamid"), 204, nil)
	delete(want, "team:"+mappedFixtureTeamID)
	check(get("admin", 200), want)
	// Revocation removes the chosen kind only. A failed later action
	// cannot expose an uncommitted replacement via the function.
	media, body = changesetBody(t, changePost(base+modifyAccessAction, strings.Replace(user, "ReadAccess", "DeleteAccess", 1)), changePost(base+modifyAccessAction, strings.Replace(user, id, f.id(99), 1)))
	h, raw = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("inspection mutation rollback %+v", results)
	}
	check(get("admin", 200), want)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id)
	check(get("admin", 200), map[string]string{})
	// Response size is bounded without silently truncating the grants.
	exec(`WITH users AS (
	 INSERT INTO principals(id,business_unit) SELECT gen_random_uuid(),p.business_unit FROM principals p CROSS JOIN generate_series(1,$4::int) WHERE p.id=$3 RETURNING id
	) INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
	 SELECT ri.table_id,ri.record_id,u.id,'read',true,ri.generation_id FROM users u CROSS JOIN ldv_internal.custom_record_identities ri WHERE ri.table_id=$1 AND ri.record_id=$2`, f.childTable, id, readerID, records.MaxSharedPrincipals+1)
	get("admin", 413)
	exec(`WITH removed AS (DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=(SELECT grantee_id FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 ORDER BY grantee_id LIMIT 1) RETURNING grantee_id)
	 DELETE FROM principals WHERE id IN (SELECT grantee_id FROM removed)`, f.childTable, id)
	var atLimit struct {
		Entries []access `json:"PrincipalAccesses"`
	}
	raw = get("admin", 200)
	if err := json.Unmarshal([]byte(raw), &atLimit); err != nil || len(atLimit.Entries) != records.MaxSharedPrincipals {
		t.Fatalf("exact list bound %d %v", len(atLimit.Entries), err)
	}
	exec(`WITH removed AS (DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 RETURNING grantee_id)
	 DELETE FROM principals WHERE id IN (SELECT grantee_id FROM removed)`, f.childTable, id)
	check(get("admin", 200), map[string]string{})
}
