package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnershipNavigation(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, userTable, teamTable, buTable, rowBU string, f ownedReverseFixture) {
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
	get := func(path, who string, status int, prefs ...string) string {
		t.Helper()
		_, raw := request("GET", path, who, "", status, nil, prefs...)
		return raw
	}
	path := base + f.childSet
	key := func(n int) string { return path + "(" + f.id(n) + ")" }
	const assoc = `odata.include-annotations="Microsoft.Dynamics.CRM.associatednavigationproperty"`
	const all = `odata.include-annotations="*"`
	const userName = "Navigation user"
	const buName = "Navigation BU"
	const teamName = "Renamed mapped team"
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
      (gen_random_uuid(),$1,'systemuserid','SystemUserId','Uniqueidentifier',true,false),
      (gen_random_uuid(),$1,'fullname','FullName','String',false,true),
      (gen_random_uuid(),$2,'teamid','TeamId','Uniqueidentifier',true,false),
      (gen_random_uuid(),$2,'name','Name','String',false,true),
      (gen_random_uuid(),$3,'businessunitid','BusinessUnitId','Uniqueidentifier',true,false),
      (gen_random_uuid(),$3,'name','Name','String',false,true)`, userTable, teamTable, buTable)
	exec(`UPDATE catalog_tables SET allow_user_directory_read=true WHERE id=$1`, userTable)
	exec(`UPDATE catalog_tables SET allow_team_directory_read=true WHERE id=$1`, teamTable)
	exec(`UPDATE catalog_tables SET ownership='BusinessOwned',allow_bu_directory_read=true WHERE id=$1`, buTable)
	exec(`UPDATE principals SET directory_fullname=$2 WHERE id=$1`, readerID, userName)
	exec(`UPDATE business_units SET directory_name=$2 WHERE id=$1`, rowBU, buName)
	defer func() {
		exec(`UPDATE principals SET directory_fullname=NULL WHERE id=$1`, readerID)
		exec(`UPDATE business_units SET directory_name=NULL WHERE id=$1`, rowBU)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity IN ('teams','systemusers','businessunits')`, f.groupRole)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity IN ('teams','systemusers','businessunits')`, f.groupRole)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field IN ('owninguser','owningteam','owningbusinessunit')`, f.groupRole, f.childSet)
		exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false,is_secured=false WHERE table_id=$1 AND logical_name IN ('owninguser','owningteam','owningbusinessunit')`, f.childTable)
		exec(`UPDATE catalog_tables SET allow_user_directory_read=false WHERE id=$1`, userTable)
		exec(`UPDATE catalog_tables SET allow_team_directory_read=false WHERE id=$1`, teamTable)
		exec(`UPDATE catalog_tables SET allow_bu_directory_read=false,ownership='OrganizationOwned' WHERE id=$1`, buTable)
		exec(`DELETE FROM catalog_attributes WHERE table_id IN ($1,$2,$3)`, userTable, teamTable, buTable)
	}()
	// Directory/lookup reads alone never enable a navigation.
	get(key(1)+"/owninguser", "admin", 404)
	get(key(1)+"?$expand=owninguser", "admin", 404)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	// The owner route requires both inherited directory keys.
	get(key(1)+"/ownerid", "admin", 404)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name IN ('owninguser','owningteam','owningbusinessunit')`, f.childTable)
	model := get(base+"$metadata", "admin", 200)
	var edm struct {
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(model), &edm); err != nil {
		t.Fatal(err)
	}
	wanted := map[string]string{"owninguser": "systemuserid", "owningteam": "teamid", "owningbusinessunit": "businessunitid"}
	found := 0
	for _, typ := range edm.Types {
		if typ.Name != "owned_read_row" {
			continue
		}
		for _, nav := range typ.Navigation {
			primary, ok := wanted[nav.Name]
			if !ok {
				continue
			}
			if nav.Constraint == nil || nav.Constraint.Property != "_"+nav.Name+"_value" || nav.Constraint.ReferencedProperty != primary {
				t.Fatalf("ownership CSDL %+v", nav)
			}
			found++
		}
	}
	if found != 3 || !strings.Contains(model, `NavigationPropertyBinding Path="owninguser" Target="systemusers"`) || !strings.Contains(model, `NavigationPropertyBinding Path="owningteam" Target="teams"`) || !strings.Contains(model, `NavigationPropertyBinding Path="owningbusinessunit" Target="businessunits"`) {
		t.Fatal("missing ownership bindings")
	}
	get(key(1)+"/ownerid", "admin", 404)
	get(key(1)+"/owninguser", "reader", 403)
	get(key(1)+"/owningteam", "reader", 403) // even null needs target Read
	get(key(91)+"/owningteam", "reader", 403)
	get(key(1)+"/owningbusinessunit", "reader", 403)
	// Associated names are schema annotations, never target data.
	row := decode(get(key(1)+"?$select=_owninguser_value,_owningteam_value,_owningbusinessunit_value", "reader", 200, assoc))
	if row["_owninguser_value@"+associatedNavigationTerm] != "owninguser" || row["_owningbusinessunit_value@"+associatedNavigationTerm] != "owningbusinessunit" || row["_owningteam_value@"+associatedNavigationTerm] != nil || row["_owninguser_value@"+lookupLogicalNameTerm] != nil || row["_owninguser_value@"+formattedTerm] != nil {
		t.Fatalf("ownership annotation %+v", row)
	}
	for _, set := range []string{"systemusers", "teams", "businessunits"} {
		exec(`INSERT INTO role_grants VALUES($1,$2,'read','global')`, f.groupRole, set)
	}
	row = decode(get(key(1)+"/owninguser?$select=fullname", "reader", 200))
	if row["systemuserid"] != readerID || row["fullname"] != nil {
		t.Fatalf("target name leaked %+v", row)
	}
	for set, field := range map[string]string{"systemusers": "fullname", "teams": "name", "businessunits": "name"} {
		exec(`INSERT INTO role_field_grants VALUES($1,$2,$3,'read')`, f.groupRole, set, field)
	}
	assertTarget := func(raw, key, id, field, label string) {
		t.Helper()
		row := decode(raw)
		if row[key] != id || row[field] != label {
			t.Fatalf("related directory %+v", row)
		}
	}
	assertTarget(get(key(1)+"/owninguser?$select=fullname", "reader", 200), "systemuserid", readerID, "fullname", userName)
	assertTarget(get(key(91)+"/owningteam?$select=name", "reader", 200), "teamid", mappedFixtureTeamID, "name", teamName)
	assertTarget(get(key(91)+"/owningbusinessunit?$select=name", "reader", 200), "businessunitid", rowBU, "name", buName)
	assertTarget(get(path+"(title='mapped-team')/owningteam?$select=name", "reader", 200), "teamid", mappedFixtureTeamID, "name", teamName)
	get(key(1)+"/owningteam", "reader", 204)
	get(key(91)+"/owninguser", "reader", 204)
	get(key(1)+"/owningteam?$select=active", "reader", 400)
	get(key(93)+"/owninguser", "reader", 404)
	get(key(91)+"/owningteam/$count", "reader", 400)
	get(key(91)+"/owningteam?$top=1", "reader", 400)
	get(key(1)+"/owningbusinessunit?$select=parent_id", "reader", 400)
	expanded := "?$select=title&$expand=owninguser($select=fullname),owningteam($select=name),owningbusinessunit($select=name)"
	row = decode(get(key(1)+expanded, "reader", 200, all))
	user := row["owninguser"].(map[string]any)
	unit := row["owningbusinessunit"].(map[string]any)
	if user["fullname"] != userName || unit["name"] != buName || row["owningteam"] != nil {
		t.Fatalf("expanded user %+v", row)
	}
	row = decode(get(path+"(title='mapped-team')"+expanded, "reader", 200, all))
	if row["owninguser"] != nil || row["owningteam"].(map[string]any)["name"] != teamName || row["owningbusinessunit"].(map[string]any)["name"] != buName {
		t.Fatalf("expanded team %+v", row)
	}
	testInheritedPrincipalKey(t, ctx, db, request, base, userTable, teamTable, buTable, f)
	testPolymorphicOwnerNavigation(t, ctx, db, request, base, userTable, teamTable, f)
	testOwnedUserAssignment(t, ctx, db, request, base, userTable, teamTable, f)
	testOwnedTeamAssignment(t, ctx, db, request, base, userTable, teamTable, f)
	testGrantAccessHTTP(t, ctx, db, request, base, f)
	// A denied source field cannot be recovered via direct or
	// expanded navigation despite independent directory grants.
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='owninguser'`, f.childTable)
	get(key(1)+"/owninguser", "reader", 403)
	get(key(1)+expanded, "reader", 403)
	row = decode(get(key(1)+"?$select=_owninguser_value", "reader", 200, assoc))
	if _, ok := row["_owninguser_value"]; ok || row["_owninguser_value@"+associatedNavigationTerm] != nil {
		t.Fatalf("secured navigation identity %+v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'owninguser','read')`, f.groupRole, f.childSet)
	get(key(1)+expanded, "reader", 200)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers'`, f.groupRole)
	get(key(1)+"/owninguser", "reader", 403)
	get(key(1)+expanded, "reader", 403)
	// Other directory routes retain independent permissions.
	assertTarget(get(key(91)+"/owningteam", "reader", 200), "teamid", mappedFixtureTeamID, "name", teamName)
	media, body := batchBody(t, batchGET(key(91)+"/owningteam"), batchGET(key(1)+"/owninguser"))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 2 || results[0].status != 200 || results[1].status != 403 {
		t.Fatalf("navigation batch %+v", results)
	}
	// Ordinary bind and reference mutation gates must not inherit
	// this independent read opt-in, including for local admins.
	ref := f.origin + base + "teams(" + mappedFixtureTeamID + ")"
	request("PATCH", key(91), "admin", `{"owningteam@odata.bind":"`+ref+`"}`, 400, http.Header{"If-Match": {"*"}})
	request("PUT", key(91)+"/owningteam/$ref", "admin", `{"@odata.id":"`+ref+`"}`, 400, nil)
	request("DELETE", key(91)+"/owningteam/$ref", "admin", "", 400, nil)
	media, body = changesetBody(t, "PUT "+key(91)+"/owningteam/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n"+`{"@odata.id":"`+ref+`"}`)
	bh, raw = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, changes := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(changes) != 1 || changes[0].status != 400 {
		t.Fatalf("ownership mutation changeset %+v", changes)
	}
	var actualTeam string
	if err := db.QueryRow(ctx, `SELECT _ldv_owner_team::text FROM record_data.owned_read_rows WHERE id=$1`, f.id(91)).Scan(&actualTeam); err != nil || actualTeam != mappedFixtureTeamID {
		t.Fatalf("ownership mutation changed source %s %v", actualTeam, err)
	}

	// An unrelated ordinary relationship cannot claim the reserved
	// fixed ownership route, even after its directory is disabled.
	var oldNav string
	var oldForward, oldOwned bool
	if err := db.QueryRow(ctx, `SELECT referencing_navigation,allow_record_navigation,allow_owned_forward_read FROM catalog_one_to_many_relationships WHERE id=$1`, f.relationship).Scan(&oldNav, &oldForward, &oldOwned); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='owningteam',allow_record_navigation=true,allow_owned_forward_read=true WHERE id=$1`, f.relationship)
	defer exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation=$2,allow_record_navigation=$3,allow_owned_forward_read=$4 WHERE id=$1`, f.relationship, oldNav, oldForward, oldOwned)
	assertTarget(get(key(91)+"/owningteam", "admin", 200), "teamid", mappedFixtureTeamID, "name", teamName)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES(gen_random_uuid(),$1,'active','Active','Boolean')`, teamTable)
	get(key(91)+"/owningteam", "admin", 404)
	if strings.Contains(get(base+"$metadata", "admin", 200), `NavigationPropertyBinding Path="owningteam" Target="teams"`) {
		t.Fatal("malformed target binding advertised")
	}
	exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='active'`, teamTable)
	// Malformed directory or opt-in removal suppresses both
	// navigation model and associated annotation, without removing GUID.
	exec(`UPDATE catalog_tables SET allow_team_directory_read=false WHERE id=$1`, teamTable)
	get(key(91)+"/owningteam?$select=name", "admin", 404)
	get(key(91)+"?$expand=owningteam", "admin", 404)
	row = decode(get(key(91)+"?$select=_owningteam_value", "admin", 200, assoc))
	if row["_owningteam_value"] != mappedFixtureTeamID || row["_owningteam_value@"+associatedNavigationTerm] != nil {
		t.Fatalf("disabled directory nav %+v", row)
	}
	if strings.Contains(get(base+"$metadata", "admin", 200), `NavigationPropertyBinding Path="owningteam" Target="teams"`) {
		t.Fatal("disabled target binding advertised")
	}
	exec(`UPDATE catalog_tables SET allow_team_directory_read=true WHERE id=$1`, teamTable)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false WHERE table_id=$1 AND logical_name='owningteam'`, f.childTable)
	get(key(91)+"/owningteam", "admin", 404)
}
