package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testGrantAccessHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	id, owned := f.id(95), f.id(96)
	const logical = "owned_read_row"
	path := base + grantAccessAction
	rowPath := func(id string) string { return base + f.childSet + "(" + id + ")" }
	exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_business_unit)
		SELECT $1::uuid,'http-grant-share','grant private',$2::uuid,business_unit FROM principals WHERE id=$2
		UNION ALL SELECT $3::uuid,'http-grant-owned','owned private',$4::uuid,business_unit FROM principals WHERE id=$4`, id, adminID, owned, readerID)
	defer func() {
		exec(`UPDATE catalog_tables SET entity_set_name=$2 WHERE id=$1`, f.childTable, f.childSet)
		exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='id'`, f.childTable)
		exec(`DELETE FROM record_data.owned_read_rows WHERE id IN ($1,$2)`, id, owned)
		exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE entity_set_name='systemusers'`)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	}()
	grant := func(who, body string, status int) {
		t.Helper()
		h, raw := request("POST", path, who, body, status, http.Header{"If-None-Match": {"null"}})
		if status == 204 && (raw != "" || h.Get("OData-EntityId") != "" || h.Get("OData-Version") != "4.0") {
			t.Fatalf("invalid GrantAccess response %s %v", raw, h)
		}
	}
	body := grantBody(logical, "id", id, readerID)
	grant("admin", body, 404) // independent opt-in
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=true WHERE table_id=$1`, f.childTable)
	grant("admin", grantBody(f.childSet, "id", id, readerID), 404) // set is not logical name
	grant("admin", grantBody(logical, "title", id, readerID), 404) // not catalog primary
	exec(`UPDATE catalog_tables SET entity_set_name='Invalid Set' WHERE id=$1`, f.childTable)
	grant("admin", body, 404)
	exec(`UPDATE catalog_tables SET entity_set_name=$2 WHERE id=$1`, f.childTable, f.childSet)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='id'`, f.childTable)
	grant("admin", body, 404)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='id'`, f.childTable)
	grant("admin", strings.Replace(body, "ReadAccess", "WriteAccess", 1), 404)
	aliasBody := strings.Replace(body, "systemuserid", "ownerid", 1)
	grant("admin", aliasBody, 404)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE entity_set_name='systemusers'`)
	grant("reader", body, 403) // no Share
	exec(`INSERT INTO role_grants VALUES($1,$2,'share','basic')`, f.directRole, f.childSet)
	grant("reader", body, 404) // source outside scope
	request("GET", rowPath(id), "reader-no-groups", "", 404, nil)
	request("POST", path, "admin", body, 501, http.Header{"If-Match": {"*"}})
	request("POST", path+"?$select=id", "admin", body, 400, nil)
	// An independently scoped non-admin may grant to an eligible user.
	grant("reader", grantBody(logical, "id", owned, adminID), 204)
	// A valid grant followed by an unresolvable target must leave nothing.
	batch := func(who string, success bool, expected int, ops ...string) {
		t.Helper()
		media, wire := changesetBody(t, ops...)
		h, raw := request("POST", base+"$batch", who, wire, 200, http.Header{"Content-Type": {media}})
		ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
		if ok != success || (!success && (len(results) != 1 || results[0].status != expected || results[0].id != "2")) {
			t.Fatalf("GrantAccess changeset %+v", results)
		}
		if success {
			if len(results) != len(ops) {
				t.Fatalf("results %+v", results)
			}
			for _, r := range results {
				if r.status != 204 || r.body != "" || r.header.Get("OData-EntityId") != "" {
					t.Fatalf("grant result %+v", r)
				}
			}
		}
	}
	first := changePost(path, body)
	second := changePost(path, grantBody(logical, "id", f.id(99), readerID))
	batch("admin", false, 404, first, second)
	request("GET", rowPath(id), "reader-no-groups", "", 404, nil)
	// Preflight is checked against the still-unshared row, not a
	// previously idempotent grant.
	media, wire := changesetBody(t, first, changePost(path, strings.Replace(body, "ReadAccess", "AppendAccess", 1)))
	request("POST", base+"$batch", "admin", wire, 400, http.Header{"Content-Type": {media}})
	request("GET", rowPath(id), "reader-no-groups", "", 404, nil)
	batch("admin", true, 204, changePost(path, aliasBody), first)
	grant("admin", body, 204) // same exact share idempotent
	_, raw := request("GET", rowPath(id), "reader-no-groups", "", 200, nil)
	if !strings.Contains(raw, "http-grant-share") || strings.Contains(raw, "grant private") {
		t.Fatalf("incorrect shared projection %s", raw)
	}
	grant("reader", body, 404) // Read share + Basic.Share still cannot re-share
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='read' AND NOT grantee_is_team AND lifecycle`, f.childTable, id, readerID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("wrong share count %d %v", count, err)
	}
	// Remove the fixture's share, proving the independent multipart
	// action actually changes visibility rather than replaying a no-op.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3`, f.childTable, id, readerID)
	request("GET", rowPath(id), "reader-no-groups", "", 404, nil)
	// Independent multipart operation uses the identical typed executor.
	media, wire = mixedBatchBody(t, mixedTestGroup{operations: []string{first}})
	h, response := request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	if !strings.Contains(response, "204 No Content") || strings.Contains(response, "OData-EntityId") || h.Get("Content-Type") == "" {
		t.Fatalf("invalid independent action response %s", response)
	}
	request("GET", rowPath(id), "reader-no-groups", "", 200, nil)
	// Exercise the other recipient kind on the same source, after
	// removing the direct-user grant so visibility cannot be a false positive.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id)
	teamBody := grantTeamBody(logical, "id", id, mappedFixtureTeamID)
	teamAlias := strings.Replace(teamBody, "teamid", "ownerid", 1)
	grant("admin", teamBody, 404) // user flag cannot enable team grants
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=false,allow_owned_grant_team_read=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_grant_team_read=false WHERE table_id=$1`, f.childTable)
	grant("admin", body, 404) // and vice versa
	// The reader owns this separate source and has Share, but still
	// needs independent directory Read to grant to the team.
	ownedTeamBody := grantTeamBody(logical, "id", owned, mappedFixtureTeamID)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams' AND operation='read'`, f.groupRole)
	grant("reader", ownedTeamBody, 403)
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global')`, f.groupRole)
	grant("reader", ownedTeamBody, 204) // same source and target with directory access restored
	grant("admin", teamAlias, 404)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE entity_set_name='teams'`)
	defer exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE entity_set_name='teams'`)
	grant("admin", grantTeamBody(logical, "id", id, testGroup), 403) // not the local mapped ID
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	grant("admin", teamBody, 403)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	// The colliding local-ID role is administrator in this fixture; it
	// must not be consulted when checking the actual mapped Entra group.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
	grant("admin", teamBody, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.groupRole, f.childSet)
	request("GET", rowPath(id), "reader", "", 404, nil)
	batch("admin", false, 404, changePost(path, teamBody), changePost(path, grantTeamBody(logical, "id", f.id(99), mappedFixtureTeamID)))
	request("GET", rowPath(id), "reader", "", 404, nil)
	batch("admin", true, 204, changePost(path, teamAlias), changePost(path, teamBody))
	grant("admin", teamBody, 204)
	if err := db.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='read' AND grantee_is_team AND lifecycle`, f.childTable, id, mappedFixtureTeamID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("wrong team share count %d %v", count, err)
	}
	request("GET", rowPath(id), "reader", "", 200, nil)
	request("GET", rowPath(id), "reader-no-groups", "", 404, nil)
	request("GET", rowPath(id), "reader-team-id-only", "", 404, nil)
	grant("reader", teamBody, 404) // shared source alone cannot re-share
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.directRole, f.childSet)
	request("GET", rowPath(id), "reader", "", 404, nil) // team-only Basic cannot use a share
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.directRole, f.childSet)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	request("GET", rowPath(id), "reader", "", 404, nil)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	request("GET", rowPath(id), "reader", "", 200, nil)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, id)
	request("GET", rowPath(id), "reader", "", 404, nil)
	media, wire = mixedBatchBody(t, mixedTestGroup{operations: []string{changePost(path, teamBody)}})
	_, response = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	if !strings.Contains(response, "204 No Content") {
		t.Fatalf("invalid independent team action response %s", response)
	}
	request("GET", rowPath(id), "reader", "", 200, nil)
	// Revocation is a separate opt-in and can remove existing shares
	// without enabling grants. Neither user nor team grants imply revoke.
	revokePath := base + revokeAccessAction
	revoke := func(who, payload string, status int) {
		t.Helper()
		h, raw := request("POST", revokePath, who, payload, status, http.Header{"If-None-Match": {"null"}})
		if status == 204 && (raw != "" || h.Get("OData-EntityId") != "" || h.Get("OData-Version") != "4.0") {
			t.Fatalf("invalid RevokeAccess response %s %v", raw, h)
		}
	}
	userRev := revokeBody(logical, "id", id, readerID, "systemuser", "systemuserid")
	teamRev := revokeBody(logical, "id", id, mappedFixtureTeamID, "team", "ownerid")
	revoke("admin", teamRev, 404)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=true WHERE table_id=$1`, f.childTable)
	grant("admin", body, 204)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=false,allow_owned_grant_team_read=false,allow_owned_revoke_read=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_revoke_read=false WHERE table_id=$1`, f.childTable)
	revoke("reader", teamRev, 404) // share does not supply source Share scope
	request("GET", rowPath(id), "reader-no-groups", "", 200, nil)
	request("POST", revokePath, "admin", teamBody, 400, nil)
	request("POST", revokePath, "admin", teamRev, 501, http.Header{"If-Match": {"*"}})
	request("POST", revokePath+"?$select=id", "admin", teamRev, 400, nil)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='share'`, f.directRole, f.childSet)
	revoke("reader", revokeBody(logical, "id", owned, mappedFixtureTeamID, "team", "teamid"), 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'share','basic')`, f.directRole, f.childSet)
	// A denied directory gate on an otherwise authorized source.
	ownedRev := revokeBody(logical, "id", owned, mappedFixtureTeamID, "team", "teamid")
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams' AND operation='read'`, f.groupRole)
	revoke("reader", ownedRev, 403)
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global')`, f.groupRole)
	// First revoke succeeds only if the later operation also commits.
	batch("admin", false, 404, changePost(revokePath, userRev), changePost(revokePath, revokeBody(logical, "id", f.id(99), readerID, "systemuser", "systemuserid")))
	request("GET", rowPath(id), "reader-no-groups", "", 200, nil)
	// Revoke a dormant user share without re-enabling its read privilege.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.directRole, f.childSet)
	exec(`UPDATE principals SET active=false WHERE id=$1`, readerID)
	revoke("admin", userRev, 204)
	revoke("admin", userRev, 204) // idempotent
	exec(`UPDATE principals SET active=true WHERE id=$1`, readerID)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.directRole, f.childSet)
	request("GET", rowPath(id), "reader-no-groups", "", 404, nil)
	request("GET", rowPath(id), "reader", "", 200, nil) // team share survives
	// A raw group ID is not remapped to the local team share.
	revoke("admin", revokeBody(logical, "id", id, testGroup, "team", "teamid"), 204)
	request("GET", rowPath(id), "reader", "", 200, nil)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	media, wire = mixedBatchBody(t, mixedTestGroup{operations: []string{changePost(revokePath, teamRev)}})
	_, response = request("POST", base+"$batch", "admin", wire, 200, http.Header{"Content-Type": {media}})
	if !strings.Contains(response, "204 No Content") {
		t.Fatalf("independent revoke response %s", response)
	}
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, mappedFixtureTeamID)
	request("GET", rowPath(id), "reader", "", 404, nil)
	revoke("admin", teamRev, 204)
	// Other record share and ownership remain unchanged.
	if err := db.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND grantee_is_team`, f.childTable, owned, mappedFixtureTeamID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unrelated share %d %v", count, err)
	}
	batch("reader", true, 204, changePost(revokePath, ownedRev))
	request("GET", rowPath(owned), "reader", "", 200, nil)
	// Both operations share one executor and snapshot; the later
	// operation must see the earlier mutation within the same group.
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=true WHERE table_id=$1`, f.childTable)
	batch("admin", true, 204, changePost(path, body), changePost(revokePath, userRev))
	request("GET", rowPath(id), "reader-no-groups", "", 404, nil)
	batch("admin", true, 204, changePost(revokePath, userRev), changePost(path, body))
	request("GET", rowPath(id), "reader-no-groups", "", 200, nil)
	revoke("admin", userRev, 204)
	request("GET", rowPath(id), "reader-no-groups", "", 404, nil)
	testScalarWriteSharesHTTP(t, ctx, db, request, base, f, id)
	// A schema collision must be rejected by the migration-managed catalog.
	if _, err := db.Exec(ctx, `UPDATE catalog_tables SET logical_name='crmbaseentity' WHERE id=$1`, f.childTable); err == nil {
		t.Fatal("reserved entity type accepted")
	}
}
