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

// Invoked with strict tracked owner records and independently authorized
// fixed directories. Nothing in the request selects the owner kind.
func testPolymorphicOwnerNavigation(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, userTable, teamTable string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path, who string, status int, prefs ...string) string {
		t.Helper()
		_, raw := request("GET", path, who, "", status, nil, prefs...)
		return raw
	}
	decode := func(raw string) map[string]any {
		t.Helper()
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	path := base + f.childSet
	userSource := path + "(" + f.id(1) + ")"
	teamSource := path + "(" + f.id(91) + ")"
	const assoc = `odata.include-annotations="Microsoft.Dynamics.CRM.associatednavigationproperty"`
	const types = `odata.include-annotations="Microsoft.Dynamics.CRM.lookuplogicalname"`
	const wire = "_ownerid_value"
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE id IN ($1,$2)`, userTable, teamTable)
	defer exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE id IN ($1,$2)`, userTable, teamTable)
	get(userSource+"/ownerid", "reader", 404)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	defer exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable)
	checkModel := func(want bool) {
		t.Helper()
		model := get(base+"$metadata", "reader", 200)
		var edm struct {
			Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
		}
		if err := xml.Unmarshal([]byte(model), &edm); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, typ := range edm.Types {
			if typ.Name != "owned_read_row" {
				continue
			}
			for _, nav := range typ.Navigation {
				if nav.Name != "ownerid" {
					continue
				}
				count++
				if nav.Type != crmTypeNamespace+"principal" || nav.Constraint == nil || nav.Constraint.Property != wire || nav.Constraint.ReferencedProperty != "ownerid" {
					t.Fatalf("owner CSDL %+v", nav)
				}
			}
		}
		if (want && count != 1) || (!want && count != 0) || strings.Contains(model, `NavigationPropertyBinding Path="ownerid"`) {
			t.Fatalf("owner mapping count=%d want=%t", count, want)
		}
	}
	checkModel(true)
	expectedType := func(raw, id, kind, field, label string) {
		t.Helper()
		row := decode(raw)
		if row["ownerid"] != id || row["@odata.type"] != "#"+crmTypeNamespace+kind || row[field] != label {
			t.Fatalf("owner target %+v, expected %s %s %s", row, id, kind, label)
		}
	}
	expectedType(get(userSource+"/ownerid", "reader", 200), readerID, "systemuser", "fullname", "Navigation user")
	expectedType(get(teamSource+"/ownerid", "reader", 200), mappedFixtureTeamID, "team", "name", "Renamed mapped team")
	expectedType(get(path+"(title='mapped-team')/ownerid", "reader", 200), mappedFixtureTeamID, "team", "name", "Renamed mapped team")
	row := decode(get(userSource+"?$select=title&$expand=ownerid($select=ownerid)", "reader", 200))
	actual := row["ownerid"].(map[string]any)
	if actual["ownerid"] != readerID || actual["@odata.type"] != "#"+crmTypeNamespace+"systemuser" || actual["fullname"] != nil {
		t.Fatalf("owner expansion %+v", row)
	}
	row = decode(get(teamSource+"?$expand=ownerid", "reader", 200))
	if actual = row["ownerid"].(map[string]any); actual["ownerid"] != mappedFixtureTeamID || actual["@odata.type"] != "#"+crmTypeNamespace+"team" {
		t.Fatalf("team expansion %+v", row)
	}
	get(userSource+"/ownerid?$select=active", "reader", 400)
	get(userSource+"/ownerid?$top=1", "reader", 400)
	get(userSource+"/ownerid/$count", "reader", 400)
	get(path+"("+f.id(93)+")/ownerid", "reader", 404)
	row = decode(get(teamSource+"?$select="+wire, "reader", 200, assoc))
	if row[wire] != mappedFixtureTeamID || row[wire+"@"+associatedNavigationTerm] != "ownerid" || row[wire+"@"+lookupLogicalNameTerm] != nil || row[wire+"@"+formattedTerm] != nil {
		t.Fatalf("association-only %+v", row)
	}
	row = decode(get(userSource+"?$select="+wire, "reader", 200, types))
	if row[wire+"@"+lookupLogicalNameTerm] != "systemuser" || row[wire+"@"+associatedNavigationTerm] != nil {
		t.Fatalf("logical-only %+v", row)
	}
	row = decode(get(teamSource+"?$select="+wire, "reader", 200, `odata.include-annotations="*"`))
	if row[wire+"@"+associatedNavigationTerm] != "ownerid" || row[wire+"@"+lookupLogicalNameTerm] != "team" || row[wire+"@"+formattedTerm] != "Renamed mapped team" {
		t.Fatalf("combined owner annotations %+v", row)
	}
	// Owninguser is a distinct secured property, not a prerequisite
	// for following an authorized ownerid.
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='owninguser'`, f.childTable)
	get(userSource+"/owninguser", "reader", 403)
	expectedType(get(userSource+"/ownerid", "reader", 200), readerID, "systemuser", "fullname", "Navigation user")
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='owninguser'`, f.childTable)
	// Actual user and team may have the same UUID. Do not fall back
	// from a denied team to an independently readable user.
	exec(`INSERT INTO principals(id,business_unit,directory_fullname) SELECT $1,business_unit,'Wrong kind' FROM principals WHERE id=$2`, mappedFixtureTeamID, readerID)
	defer exec(`DELETE FROM principals WHERE id=$1`, mappedFixtureTeamID)
	// The source discriminator, not the GUID or a cached target type,
	// determines resolution when the same UUID changes owner kind.
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1,_ldv_owner_team=NULL WHERE id=$2`, mappedFixtureTeamID, f.id(91))
	expectedType(get(teamSource+"/ownerid", "admin", 200), mappedFixtureTeamID, "systemuser", "fullname", "Wrong kind")
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=NULL,_ldv_owner_team=$1 WHERE id=$2`, mappedFixtureTeamID, f.id(91))
	expectedType(get(teamSource+"/ownerid", "reader", 200), mappedFixtureTeamID, "team", "name", "Renamed mapped team")

	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams'`, f.groupRole)
	get(teamSource+"/ownerid", "reader", 403)
	get(teamSource+"?$expand=ownerid", "reader", 403)
	expectedType(get(userSource+"/ownerid", "reader", 200), readerID, "systemuser", "fullname", "Navigation user")
	row = decode(get(teamSource+"?$select="+wire, "reader", 200, assoc))
	if row[wire+"@"+associatedNavigationTerm] != "ownerid" {
		t.Fatal("schema identity became target permission")
	}
	media, body := batchBody(t, batchGET(userSource+"/ownerid"), batchGET(teamSource+"/ownerid"))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 2 || results[0].status != 200 || results[1].status != 403 {
		t.Fatalf("owner batch %+v", results)
	}
	expectedType(results[0].body, readerID, "systemuser", "fullname", "Navigation user")
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global')`, f.groupRole)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='teams' AND field='name'`, f.groupRole)
	row = decode(get(teamSource+"/ownerid", "reader", 200))
	if row["ownerid"] != mappedFixtureTeamID || row["@odata.type"] != "#"+crmTypeNamespace+"team" {
		t.Fatalf("target identity %+v", row)
	}
	if _, ok := row["name"]; ok {
		t.Fatalf("secured target name %+v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'teams','name','read')`, f.groupRole)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid'`, f.groupRole, f.childSet)
	get(userSource+"/ownerid", "reader", 403)
	get(teamSource+"?$expand=ownerid", "reader", 403)
	row = decode(get(teamSource+"?$select="+wire, "reader", 200, assoc))
	if _, ok := row[wire]; ok || row[wire+"@"+associatedNavigationTerm] != nil {
		t.Fatalf("secured source leaked %+v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','read')`, f.groupRole, f.childSet)
	// All owner assignments and references remain separate, unsupported
	// operations, even for administrators or atomic changesets.
	ref := f.origin + base + "systemusers(" + readerID + ")"
	request("PATCH", teamSource, "admin", `{"ownerid@odata.bind":"`+ref+`"}`, 400, http.Header{"If-Match": {"*"}})
	request("PUT", teamSource+"/ownerid/$ref", "admin", `{"@odata.id":"`+ref+`"}`, 400, nil)
	request("DELETE", teamSource+"/ownerid/$ref", "admin", "", 400, nil)
	media, body = changesetBody(t, "PUT "+teamSource+"/ownerid/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n"+`{"@odata.id":"`+ref+`"}`)
	bh, raw = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, changes := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(changes) != 1 || changes[0].status != 400 {
		t.Fatalf("owner changeset %+v", changes)
	}
	expectedType(get(teamSource+"/ownerid", "admin", 200), mappedFixtureTeamID, "team", "name", "Renamed mapped team")
	// Both valid derived types are required at the schema gate.
	// A colliding ordinary navigation cannot take over the owner name.
	var nav string
	var forward, owned bool
	if err := db.QueryRow(ctx, `SELECT referencing_navigation,allow_record_navigation,allow_owned_forward_read FROM catalog_one_to_many_relationships WHERE id=$1`, f.relationship).Scan(&nav, &forward, &owned); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='ownerid',allow_record_navigation=true,allow_owned_forward_read=true WHERE id=$1`, f.relationship)
	defer exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation=$2,allow_record_navigation=$3,allow_owned_forward_read=$4 WHERE id=$1`, f.relationship, nav, forward, owned)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE id=$1`, teamTable)
	checkModel(false)
	get(userSource+"/ownerid", "admin", 404)
	get(teamSource+"?$expand=ownerid", "admin", 404)
	row = decode(get(teamSource+"?$select="+wire, "reader", 200, assoc))
	if row[wire] != mappedFixtureTeamID || row[wire+"@"+associatedNavigationTerm] != nil {
		t.Fatalf("disabled owner nav %+v", row)
	}
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE id=$1`, teamTable)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES(gen_random_uuid(),$1,'active','Active','Boolean')`, teamTable)
	get(userSource+"/ownerid", "admin", 404)
	checkModel(false)
	exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='active'`, teamTable)
	checkModel(true)
	expectedType(get(teamSource+"/ownerid", "reader", 200), mappedFixtureTeamID, "team", "name", "Renamed mapped team")
}
