package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Both typed directories and their independent read/name grants are
// already in place; this tests the separate wire-key opt-in.
func testInheritedPrincipalKey(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, userTable, teamTable, buTable string, f ownedReverseFixture) {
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
	user := base + "systemusers(" + readerID + ")"
	team := base + "teams(" + mappedFixtureTeamID + ")"
	get(user+"?$select=ownerid", "reader", 400)
	get(team+"/ownerid", "reader", 404)
	if _, err := db.Exec(ctx, `UPDATE catalog_tables SET allow_principal_directory_key=true WHERE id=$1`, buTable); err == nil {
		t.Fatal("BU inherited principal key")
	}
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE id=$1`, userTable)
	defer exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE id IN ($1,$2)`, userTable, teamTable)
	if row := decode(get(user+"?$select=fullname", "reader", 200)); row["ownerid"] != readerID || row["fullname"] != "Navigation user" {
		t.Fatalf("inherited key %+v", row)
	}
	get(team+"?$select=ownerid", "reader", 400)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE id=$1`, teamTable)
	model := get(base+"$metadata", "reader", 200)
	var edm struct {
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(model), &edm); err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	derivedConstraints := 0
	for _, typ := range edm.Types {
		switch typ.Name {
		case "principal":
			found[typ.Name]++
			if typ.Key == nil || typ.Key.PropertyRef.Name != "ownerid" || len(typ.Properties) != 1 || typ.Properties[0].Name != "ownerid" || typ.Properties[0].Type != "Edm.Guid" || typ.Properties[0].Nullable != "false" {
				t.Fatalf("principal CSDL %+v", typ)
			}
		case "systemuser", "team":
			found[typ.Name]++
			if typ.BaseType != crmTypeNamespace+"principal" || typ.Key != nil || len(typ.Properties) != 2 {
				t.Fatalf("derived CSDL %+v", typ)
			}
			for _, prop := range typ.Properties {
				if prop.Name == "ownerid" {
					t.Fatal("inherited property redeclared")
				}
			}
		case "owned_read_row":
			for _, nav := range typ.Navigation {
				if nav.Name == "owninguser" || nav.Name == "owningteam" {
					derivedConstraints++
					if nav.Constraint == nil || nav.Constraint.ReferencedProperty != "ownerid" {
						t.Fatalf("derived target constraint %+v", nav)
					}
				}
			}
		}
	}
	if derivedConstraints != 2 {
		t.Fatalf("missing derived navigation constraints: %d", derivedConstraints)
	}
	for _, name := range []string{"principal", "systemuser", "team"} {
		if found[name] != 1 {
			t.Fatalf("type count %+v", found)
		}
	}
	if strings.Contains(model, `EntitySet Name="principals"`) || strings.Contains(get(base, "reader", 200), `"name":"principals"`) {
		t.Fatal("inherited type became policy directory")
	}
	for _, tc := range []struct{ path, id, alias string }{{user, readerID, "systemuserid"}, {team, mappedFixtureTeamID, "teamid"}} {
		row := decode(get(tc.path, "reader", 200))
		if row["ownerid"] != tc.id || row[tc.alias] != tc.id {
			t.Fatalf("identity alias %+v", row)
		}
		if decode(get(tc.path+"?$select="+tc.alias, "reader", 200))["ownerid"] != tc.id {
			t.Fatal("key omitted from projection")
		}
		if get(tc.path+"/ownerid/$value", "reader", 200) != tc.id || decode(get(tc.path+"/ownerid", "reader", 200))["value"] != tc.id {
			t.Fatal("scalar key alias")
		}
		request("PATCH", tc.path, "admin", `{"ownerid":"`+adminID+`"}`, 404, http.Header{"If-Match": {"*"}})
		request("PUT", tc.path+"/ownerid", "admin", `{"value":"`+adminID+`"}`, 404, nil)
	}
	if get(base+"systemusers/$count?$filter="+url.QueryEscape("ownerid eq "+readerID), "reader", 200) != "1" {
		t.Fatal("inherited filter")
	}
	page := decode(get(base+"systemusers?$select=ownerid&$orderby=ownerid", "reader", 200, "odata.maxpagesize=1"))
	next, ok := page["@odata.nextLink"].(string)
	if !ok || next == "" {
		t.Fatalf("missing inherited cursor %+v", page)
	}
	get(next, "reader", 200, "odata.maxpagesize=1")
	// Typed source navigation now returns the inherited target key,
	// including when only the name is selected; null projection is valid.
	source := base + f.childSet + "(" + f.id(1) + ")"
	row := decode(get(source+"/owninguser?$select=fullname", "reader", 200))
	if row["ownerid"] != readerID || row["fullname"] != "Navigation user" {
		t.Fatalf("inherited nav %+v", row)
	}
	get(source+"/owningteam?$select=ownerid", "reader", 204)
	row = decode(get(source+"?$expand=owninguser($select=ownerid)", "reader", 200))
	if row["owninguser"].(map[string]any)["ownerid"] != readerID {
		t.Fatalf("inherited expansion %+v", row)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='systemusers' AND field='fullname'`, f.groupRole)
	if row = decode(get(user, "reader", 200)); row["ownerid"] != readerID || row["fullname"] != nil {
		t.Fatalf("name exposed %+v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'systemusers','fullname','read')`, f.groupRole)
	// A GUID may exist in both independently stored local identity
	// classes. The wire alias must not unify the rows or their grants.
	exec(`INSERT INTO principals(id,business_unit,directory_fullname)
        SELECT $1,business_unit,'Different user identity' FROM principals WHERE id=$2`, mappedFixtureTeamID, readerID)
	defer exec(`DELETE FROM principals WHERE id=$1`, mappedFixtureTeamID)
	sameIDUser := base + "systemusers(" + mappedFixtureTeamID + ")"
	if row = decode(get(sameIDUser, "reader", 200)); row["ownerid"] != mappedFixtureTeamID || row["fullname"] != "Different user identity" {
		t.Fatalf("same GUID user %+v", row)
	}
	if row = decode(get(team, "reader", 200)); row["ownerid"] != mappedFixtureTeamID || row["name"] != "Renamed mapped team" {
		t.Fatalf("same GUID team %+v", row)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers'`, f.groupRole)
	get(user+"/ownerid", "reader", 403)
	get(sameIDUser, "reader", 403)
	get(team, "reader", 200)
	get(next, "reader", 403)
	media, body := batchBody(t, batchGET(team+"/ownerid/$value"), batchGET(user+"/ownerid/$value"))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 2 || results[0].status != 200 || results[0].body != mappedFixtureTeamID || results[1].status != 403 {
		t.Fatalf("inherited batch %+v", results)
	}
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','read','global')`, f.groupRole)
	// An existing distinct real custom type cannot be silently shadowed.
	const collision = "d00a53d5-c1bf-434a-8b27-a8d14d31e63a"
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name) VALUES($1,'principal','Principal','testprincipals','id','title','OrganizationOwned','testprincipals')`, collision)
	defer exec(`DELETE FROM catalog_tables WHERE id=$1`, collision)
	exec(`CREATE TABLE record_data.principal_collision(id uuid PRIMARY KEY,title text)`)
	defer exec(`DROP TABLE record_data.principal_collision`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id) VALUES(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true)`, collision)
	defer exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, collision)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name) VALUES($1,'principal_collision')`, collision)
	defer exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, collision)
	get(user, "admin", 500)
	get(team, "admin", 500)
	if model = get(base+"$metadata", "reader", 200); strings.Contains(model, `BaseType="Microsoft.Dynamics.CRM.principal"`) {
		t.Fatal("conflicting principal inheritance advertised")
	}
}
