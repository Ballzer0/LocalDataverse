package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testUserOwnershipFormatted(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, userTable, teamTable string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	decode := func(raw string) map[string]any {
		t.Helper()
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	get := func(path, who string, status int, prefs ...string) map[string]any {
		t.Helper()
		_, raw := request("GET", path, who, "", status, nil, prefs...)
		return decode(raw)
	}
	check := func(row map[string]any, field string, want any) {
		t.Helper()
		got, exists := row[field+"@"+formattedTerm]
		if got != want || exists != (want != nil) {
			t.Fatalf("formatted %s %+v, want %v", field, row, want)
		}
	}
	const formatted = `odata.include-annotations="OData.Community.Display.V1.FormattedValue"`
	const identity = `odata.include-annotations="Microsoft.Dynamics.CRM.lookuplogicalname"`
	const owner = "_ownerid_value"
	const user = "_owninguser_value"
	const team = "_owningteam_value"
	const userName = "Fixture user"
	const teamName = "Renamed mapped team"
	path := base + f.childSet
	key := func(n int) string { return path + "(" + f.id(n) + ")" }
	selection := "?$select=title," + owner + "," + user + "," + team
	check(get(key(1)+selection, "admin", 200, formatted), owner, nil)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
      (gen_random_uuid(),$1,'systemuserid','SystemUserId','Uniqueidentifier',true,false),
      (gen_random_uuid(),$1,'fullname','FullName','String',false,true),
      (gen_random_uuid(),$2,'teamid','TeamId','Uniqueidentifier',true,false),
      (gen_random_uuid(),$2,'name','Name','String',false,true)`, userTable, teamTable)
	exec(`UPDATE catalog_tables SET allow_user_directory_read=true WHERE id=$1`, userTable)
	exec(`UPDATE catalog_tables SET allow_team_directory_read=true WHERE id=$1`, teamTable)
	exec(`UPDATE principals SET directory_fullname=$2 WHERE id=$1`, readerID, userName)
	// Opposite directory records share IDs, so resolving merely by GUID
	// (or falling back when the correct target is denied) would fail.
	exec(`INSERT INTO principals(id,business_unit,directory_fullname)
        SELECT $1,business_unit,'wrong user label' FROM principals WHERE id=$2`, mappedFixtureTeamID, readerID)
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name)
        SELECT id,gen_random_uuid(),business_unit,'wrong team label' FROM principals WHERE id=$1`, readerID)
	defer func() {
		exec(`UPDATE principals SET directory_fullname=NULL WHERE id IN ($1,$2)`, readerID, adminID)
		exec(`DELETE FROM principals WHERE id=$1`, mappedFixtureTeamID)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity IN ('teams','systemusers')`, f.groupRole)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity IN ('teams','systemusers')`, f.groupRole)
		exec(`UPDATE catalog_tables SET allow_user_directory_read=false WHERE id=$1`, userTable)
		exec(`UPDATE catalog_tables SET allow_team_directory_read=false WHERE id=$1`, teamTable)
		exec(`DELETE FROM catalog_attributes WHERE table_id IN ($1,$2)`, userTable, teamTable)
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, q := range []string{`ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`,
			`DELETE FROM group_teams WHERE id='` + readerID + `'`, `ALTER TABLE group_teams ENABLE ALWAYS TRIGGER ldv_group_team_identity`} {
			if _, err = tx.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	row := get(key(1)+selection, "reader", 200, formatted)
	if row[owner] != readerID || row[user] != readerID || row[team] != nil {
		t.Fatalf("user source %+v", row)
	}
	check(row, owner, nil)
	check(row, user, nil)
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','read','global')`, f.groupRole)
	row = get(key(1)+selection, "reader", 200, formatted)
	check(row, owner, nil)
	check(row, user, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'systemusers','fullname','read')`, f.groupRole)
	row = get(key(1)+selection, "reader", 200, formatted)
	check(row, owner, userName)
	check(row, user, userName)
	check(row, team, nil)
	if row[owner+"@"+lookupLogicalNameTerm] != nil || row[owner+"@"+associatedNavigationTerm] != nil {
		t.Fatalf("unrequested identity %+v", row)
	}
	// Same UUID in user directory cannot supply team-owner display.
	row = get(key(91)+selection, "reader", 200, formatted)
	check(row, owner, nil)
	check(row, team, nil)
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global')`, f.groupRole)
	exec(`INSERT INTO role_field_grants VALUES($1,'teams','name','read')`, f.groupRole)
	row = get(key(91)+selection, "reader", 200, formatted)
	check(row, owner, teamName)
	check(row, team, teamName)
	check(row, user, nil)
	// Remove the user's name grant, not Team Read: no fallback.
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='systemusers'`, f.groupRole)
	row = get(key(1)+selection, "reader", 200, formatted)
	check(row, owner, nil)
	check(row, user, nil)
	row = get(key(91)+selection, "reader", 200, formatted)
	check(row, owner, teamName)
	exec(`INSERT INTO role_field_grants VALUES($1,'systemusers','fullname','read')`, f.groupRole)
	checkMixedRow := func(row map[string]any) string {
		t.Helper()
		id := row[owner].(string)
		switch id {
		case readerID:
			check(row, owner, userName)
			check(row, user, userName)
			check(row, team, nil)
		case mappedFixtureTeamID:
			check(row, owner, teamName)
			check(row, team, teamName)
			check(row, user, nil)
		case adminID:
			check(row, owner, nil)
			check(row, user, nil)
		default:
			t.Fatalf("unexpected owner %+v", row)
		}
		return id
	}
	mixed := get(path+selection+"&$top=10", "reader", 200, formatted)["value"].([]any)
	if len(mixed) != 3 {
		t.Fatalf("mixed directory page %+v", mixed)
	}
	mixedIDs := map[string]bool{}
	for _, r := range mixed {
		mixedIDs[checkMixedRow(r.(map[string]any))] = true
	}
	if len(mixedIDs) != 3 {
		t.Fatalf("mixed owner set %+v", mixedIDs)
	}
	// The same page includes named user/team rows and a visible
	// shared admin-owned row whose user directory name is NULL.
	next := path + selection + "&$filter=" + url.QueryEscape(owner+" ne null")
	seen := map[string]int{}
	for i := 0; next != "" && i < 4; i++ {
		page := get(next, "reader", 200, formatted, "odata.maxpagesize=1")
		rows := page["value"].([]any)
		if len(rows) != 1 {
			t.Fatalf("invalid page %+v", page)
		}
		row = rows[0].(map[string]any)
		seen[checkMixedRow(row)]++
		next, _ = page["@odata.nextLink"].(string)
	}
	if next != "" || len(seen) != 3 || seen[readerID] != 1 || seen[mappedFixtureTeamID] != 1 || seen[adminID] != 1 {
		t.Fatalf("incorrect grouped page %+v", seen)
	}
	row = get(path+"(title='mapped-share')"+selection, "reader", 200, formatted)
	check(row, owner, nil)
	check(row, user, nil)
	exec(`UPDATE principals SET directory_fullname='Shared owner' WHERE id=$1`, adminID)
	row = get(path+"(title='mapped-share')"+selection, "reader", 200, formatted)
	check(row, owner, "Shared owner")
	check(row, user, "Shared owner")
	get(key(93)+selection, "reader", 404, formatted)
	row = get(key(1)+"?$select="+user, "reader", 200, formatted)
	check(row, user, userName)
	check(row, owner, nil)
	if _, ok := row[owner]; ok {
		t.Fatal("unselected ownership property included")
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid'`, f.groupRole, f.childSet)
	row = get(key(1)+selection, "reader", 200, formatted)
	if _, ok := row[owner]; ok {
		t.Fatal("secured owner disclosed")
	}
	check(row, owner, nil)
	check(row, user, userName)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','read')`, f.groupRole, f.childSet)
	row = get(key(1)+selection, "reader", 200, identity)
	check(row, owner, nil)
	check(row, user, nil)
	if row[owner+"@"+lookupLogicalNameTerm] != "systemuser" {
		t.Fatalf("identity-only %+v", row)
	}
	media, body := batchBody(t, "GET "+key(1)+selection+" HTTP/1.1\r\nPrefer: "+formatted+"\r\n\r\n", batchGET(key(1)+selection))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 2 || results[0].status != 200 || results[1].status != 200 {
		t.Fatalf("batch %+v", results)
	}
	check(decode(results[0].body), owner, userName)
	check(decode(results[1].body), owner, nil)
	// Source version cannot validate a mutable name or revoked grant.
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_version`)
	exec(`UPDATE catalog_record_routes SET allow_owned_version=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_owned_version=false WHERE table_id=$1`, f.childTable)
		exec(`DROP TRIGGER ldv_version ON record_data.owned_read_rows`)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN _ldv_version`)
	}()
	h, raw := request("GET", key(1)+selection, "reader", "", 200, nil, formatted)
	version := h.Get("ETag")
	if version == "" {
		t.Fatal("missing ETag")
	}
	check(decode(raw), owner, userName)
	exec(`UPDATE principals SET directory_fullname='Renamed user' WHERE id=$1`, readerID)
	h, raw = request("GET", key(1)+selection, "reader", "", 200, http.Header{"If-None-Match": {version}}, formatted)
	if h.Get("ETag") != version {
		t.Fatal("directory rename changed record version")
	}
	check(decode(raw), owner, "Renamed user")
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers'`, f.groupRole)
	_, raw = request("GET", key(1)+selection, "reader", "", 200, http.Header{"If-None-Match": {version}}, formatted)
	check(decode(raw), owner, nil)
	// Retained disabled identity does not restore login or remove
	// source ownership metadata from independently authorized reads.
	exec(`UPDATE principals SET active=false WHERE id=$1`, readerID)
	defer exec(`UPDATE principals SET active=true WHERE id=$1`, readerID)
	get(key(1)+selection, "reader", 403, formatted)
	check(get(key(1)+selection, "admin", 200, formatted), owner, "Renamed user")
	// Invalid opted-in user metadata fails closed on formatted user
	// lookups, but must not affect team-only or identity-only reads.
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES(gen_random_uuid(),$1,'active','Active','Boolean')`, userTable)
	get(key(1)+selection, "admin", 500, formatted)
	check(get(key(91)+selection, "admin", 200, formatted), owner, teamName)
	row = get(key(1)+selection, "admin", 200, identity)
	check(row, owner, nil)
	check(row, user, nil)
	if row[owner+"@"+lookupLogicalNameTerm] != "systemuser" {
		t.Fatalf("identity-only result %+v", row)
	}
}
