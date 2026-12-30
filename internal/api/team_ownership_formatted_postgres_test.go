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

func testTeamOwnershipFormatted(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, table string, f ownedReverseFixture) {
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
	const preferFmt = `odata.include-annotations="OData.Community.Display.V1.FormattedValue"`
	const preferIdentity = `odata.include-annotations="Microsoft.Dynamics.CRM.lookuplogicalname"`
	const owner = "_ownerid_value"
	const owningTeam = "_owningteam_value"
	const label = "Renamed mapped team"
	path := base + f.childSet
	keyed := func(n int) string { return path + "(" + f.id(n) + ")" }
	get := func(path, who string, status int, prefs ...string) map[string]any {
		t.Helper()
		_, raw := request("GET", path, who, "", status, nil, prefs...)
		return decode(raw)
	}
	check := func(row map[string]any, field string, want any) {
		t.Helper()
		got, exists := row[field+"@"+formattedTerm]
		if got != want || exists != (want != nil) {
			t.Fatalf("unexpected formatted %s %+v", field, row)
		}
	}
	selected := keyed(91) + "?$select=" + owner + "," + owningTeam
	check(get(selected, "admin", 200, preferFmt), owner, nil) // metadata-only target
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
        (gen_random_uuid(),$1,'teamid','TeamId','Uniqueidentifier',true,false),
        (gen_random_uuid(),$1,'name','Name','String',false,true)`, table)
	exec(`UPDATE catalog_tables SET allow_team_directory_read=true WHERE id=$1`, table)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='teams'`, f.groupRole)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams'`, f.groupRole)
		exec(`UPDATE catalog_tables SET allow_team_directory_read=false WHERE id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
	}()
	row := get(selected, "reader", 200, preferFmt)
	check(row, owner, nil)
	check(row, owningTeam, nil)
	if row[owner] != mappedFixtureTeamID || row[owningTeam] != mappedFixtureTeamID {
		t.Fatalf("denied name changed GUID %+v", row)
	}
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global')`, f.groupRole)
	row = get(selected, "reader", 200, preferFmt)
	check(row, owner, nil)
	check(row, owningTeam, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'teams','name','read')`, f.groupRole)
	row = get(selected, "reader", 200, preferFmt)
	check(row, owner, label)
	check(row, owningTeam, label)
	if row[owner+"@"+lookupLogicalNameTerm] != nil || row[owner+"@"+associatedNavigationTerm] != nil {
		t.Fatalf("unrequested ownership identity %+v", row)
	}
	row = get(selected, "reader", 200, preferIdentity)
	check(row, owner, nil)
	check(row, owningTeam, nil)
	if row[owner+"@"+lookupLogicalNameTerm] != "team" {
		t.Fatalf("identity missing %+v", row)
	}
	row = get(keyed(91)+"?$select="+owningTeam, "reader", 200, preferFmt)
	check(row, owningTeam, label)
	check(row, owner, nil)
	if _, ok := row[owner]; ok {
		t.Fatal("unselected owner revealed")
	}
	row = get(keyed(91)+"?$select="+owner, "reader", 200, preferFmt)
	check(row, owner, label)
	check(row, owningTeam, nil)
	row = get(path+"(title='mapped-team')?$select="+owner, "reader", 200, preferFmt)
	check(row, owner, label)
	// A systemuser with an equal UUID cannot be resolved as a team.
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name) SELECT id,gen_random_uuid(),business_unit,'wrong identity' FROM principals WHERE id=$1`, readerID)
	defer func() {
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, q := range []string{`ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`,
			`DELETE FROM group_teams WHERE id='` + readerID + `'`,
			`ALTER TABLE group_teams ENABLE ALWAYS TRIGGER ldv_group_team_identity`} {
			if _, err = tx.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	row = get(keyed(1)+"?$select="+owner+","+owningTeam, "reader", 200, preferFmt)
	if row[owner] != readerID || row[owningTeam] != nil {
		t.Fatalf("user ownership %+v", row)
	}
	check(row, owner, nil)
	check(row, owningTeam, nil)
	get(keyed(93)+"?$select="+owner, "reader", 404, preferFmt)
	next := path + "?$select=title," + owner + "," + owningTeam + "&$filter=" + url.QueryEscape(owner+" ne null")
	seen := 0
	for i := 0; next != "" && i < 4; i++ {
		page := get(next, "reader", 200, preferFmt, "odata.maxpagesize=1")
		rows := page["value"].([]any)
		if len(rows) != 1 {
			t.Fatalf("unexpected page %+v", page)
		}
		row = rows[0].(map[string]any)
		if row[owner] == mappedFixtureTeamID {
			check(row, owner, label)
			check(row, owningTeam, label)
			seen++
		} else {
			check(row, owner, nil)
			check(row, owningTeam, nil)
		}
		next, _ = page["@odata.nextLink"].(string)
	}
	if next != "" || seen != 1 {
		t.Fatalf("team page count %d, next %s", seen, next)
	}
	// Inner Prefer only; the sibling GET must not acquire annotations.
	media, body := batchBody(t, "GET "+selected+" HTTP/1.1\r\nPrefer: "+preferFmt+"\r\n\r\n", batchGET(selected))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 2 || results[0].status != 200 || results[1].status != 200 {
		t.Fatalf("team label batch %+v", results)
	}
	check(decode(results[0].body), owner, label)
	check(decode(results[1].body), owner, nil)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid'`, f.groupRole, f.childSet)
	row = get(selected, "reader", 200, preferFmt)
	if _, ok := row[owner]; ok {
		t.Fatalf("denied source property %+v", row)
	}
	check(row, owner, nil)
	check(row, owningTeam, label)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','read')`, f.groupRole, f.childSet)
	// Name changes do not alter the source ETag; a conditional
	// lookup read must return current annotations rather than 304.
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_version`)
	exec(`UPDATE catalog_record_routes SET allow_owned_version=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_owned_version=false WHERE table_id=$1`, f.childTable)
		exec(`DROP TRIGGER ldv_version ON record_data.owned_read_rows`)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN _ldv_version`)
	}()
	h, raw := request("GET", selected, "reader", "", 200, nil, preferFmt)
	if h.Get("ETag") == "" {
		t.Fatal("missing source ETag")
	}
	check(decode(raw), owner, label)
	exec(`UPDATE group_teams SET name='New display name' WHERE id=$1`, mappedFixtureTeamID)
	defer exec(`UPDATE group_teams SET active=true,name=$2 WHERE id=$1`, mappedFixtureTeamID, label)
	after, raw := request("GET", selected, "reader", "", 200, http.Header{"If-None-Match": {h.Get("ETag")}}, preferFmt)
	if after.Get("ETag") != h.Get("ETag") {
		t.Fatal("owner name changed source version")
	}
	check(decode(raw), owner, "New display name")
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='teams'`, f.groupRole)
	_, raw = request("GET", selected, "reader", "", 200, http.Header{"If-None-Match": {h.Get("ETag")}}, preferFmt)
	check(decode(raw), owner, nil)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams'`, f.groupRole)
	check(get(selected, "reader", 200, preferFmt), owner, nil)
	// Inactive teams retain directory identity; source scope still applies.
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, mappedFixtureTeamID)
	get(selected, "reader", 404, preferFmt)
	check(get(selected, "admin", 200, preferFmt), owner, "New display name")
	// Malformed directory configuration cannot disclose a name, and
	// identity-only reads do not consult this unrelated directory.
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES(gen_random_uuid(),$1,'active','Active','Boolean')`, table)
	get(selected, "admin", 500, preferFmt)
	row = get(selected, "admin", 200, preferIdentity)
	check(row, owner, nil)
	check(row, owningTeam, nil)
	if row[owner+"@"+lookupLogicalNameTerm] != "team" || row[owner] != mappedFixtureTeamID {
		t.Fatalf("identity-only %+v", row)
	}
}
