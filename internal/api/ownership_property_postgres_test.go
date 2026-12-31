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

// Runs on the strict tracked team fixture. Identity catalog targets are
// deliberately metadata-only: a source GUID must not grant directory Read.
func testOwnershipProperties(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const userTable = "9abaec35-e64a-45e4-847b-3e342cbfb101"
	const teamTable = "9abaec35-e64a-45e4-847b-3e342cbfb102"
	const buTable = "9abaec35-e64a-45e4-847b-3e342cbfb103"
	path := base + f.childSet
	key := func(n int) string { return path + "(" + f.id(n) + ")" }
	decode := func(raw string) map[string]any {
		t.Helper()
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	get := func(address, who string, status int, preferences ...string) string {
		t.Helper()
		_, raw := request("GET", address, who, "", status, nil, preferences...)
		return raw
	}
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name) VALUES
		($1,'systemuser','SystemUser','systemusers','systemuserid','fullname','OrganizationOwned','systemusers'),
		($2,'team','Team','teams','teamid','name','OrganizationOwned','teams'),
		($3,'businessunit','BusinessUnit','businessunits','businessunitid','name','OrganizationOwned','businessunits')`, userTable, teamTable, buTable)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid'`, f.groupRole, f.childSet)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('ownerid','owninguser','owningteam','owningbusinessunit')`, f.childTable)
		exec(`DELETE FROM catalog_tables WHERE id IN ($1,$2,$3)`, userTable, teamTable, buTable)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured) VALUES
		(gen_random_uuid(),$1,'ownerid','OwnerId','Owner',true),
		(gen_random_uuid(),$1,'owninguser','OwningUser','Lookup',false),
		(gen_random_uuid(),$1,'owningteam','OwningTeam','Lookup',false),
		(gen_random_uuid(),$1,'owningbusinessunit','OwningBusinessUnit','Lookup',false)`, f.childTable)
	exec(`INSERT INTO catalog_lookup_targets(attribute_id,attribute_type,target_table_id)
		SELECT id,attribute_type,$2::uuid FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('ownerid','owninguser')
		UNION ALL SELECT id,attribute_type,$3::uuid FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('ownerid','owningteam')
		UNION ALL SELECT id,attribute_type,$4::uuid FROM catalog_attributes WHERE table_id=$1 AND logical_name='owningbusinessunit'`, f.childTable, userTable, teamTable, buTable)
	meta := base + "EntityDefinitions(LogicalName='owned_read_row')/Attributes(LogicalName='ownerid')/" + lookupAttributeCast + "?$select=LogicalName,AttributeType,Targets"
	m := decode(get(meta, "reader", 200))
	targets, ok := m["Targets"].([]any)
	if m["LogicalName"] != "ownerid" || m["AttributeType"] != "Owner" || !ok || len(targets) != 2 || targets[0] != "systemuser" || targets[1] != "team" {
		t.Fatalf("owner metadata %+v", m)
	}
	selection := "?$select=title,_ownerid_value,_owninguser_value,_owningteam_value,_owningbusinessunit_value"
	get(key(1)+selection, "admin", 400)
	capability := func(want bool) {
		t.Helper()
		raw := get(base+"$metadata", "admin", 200)
		for _, name := range []string{"_ownerid_value", "_owninguser_value", "_owningteam_value", "_owningbusinessunit_value"} {
			if strings.Contains(raw, `Property Name="`+name+`" Type="Edm.Guid"`) != want {
				t.Fatalf("CSDL owner property %s advertised=%v want=%v", name, !want, want)
			}
		}
		if strings.Contains(raw, `NavigationProperty Name="ownerid"`) || strings.Contains(raw, `_ldv_owner_id`) {
			t.Fatal("invented navigation or private owner column advertised")
		}
	}
	capability(false)
	exec(`UPDATE catalog_attributes SET allow_ownership_property_read=true WHERE table_id=$1 AND logical_name IN ('ownerid','owninguser','owningteam','owningbusinessunit')`, f.childTable)
	if _, err := db.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable); err == nil {
		t.Fatal("ownership property writable")
	}
	capability(true)
	// Verify the actual CSDL type declaration's read-only permission
	// rather than merely finding a property of the correct name.
	var csdl struct {
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(get(base+"$metadata", "admin", 200)), &csdl); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, typ := range csdl.Types {
		if typ.Name != "owned_read_row" {
			continue
		}
		for _, prop := range typ.Properties {
			if prop.Name != "_ownerid_value" && prop.Name != "_owninguser_value" && prop.Name != "_owningteam_value" && prop.Name != "_owningbusinessunit_value" {
				continue
			}
			if prop.Type != "Edm.Guid" || len(prop.Annotations) != 1 || prop.Annotations[0].EnumMember != "Org.OData.Core.V1.Permission/Read" {
				t.Fatalf("invalid owner CSDL %+v", prop)
			}
			found++
		}
	}
	if found != 4 {
		t.Fatalf("expected four read-only ownership properties, got %d", found)
	}
	pref := `odata.include-annotations="*"`
	row := decode(get(key(1)+selection, "reader", 200, pref))
	if _, visible := row["_ownerid_value"]; visible || row["_ownerid_value@"+lookupLogicalNameTerm] != nil {
		t.Fatalf("secured owner property disclosed %+v", row)
	}
	get(key(1)+"/_ownerid_value/$value", "reader", 404)
	filter := func(expr, who string, want int) string {
		return get(path+"/$count?$filter="+url.QueryEscape(expr), who, want)
	}
	filter("_ownerid_value eq "+readerID, "reader", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','read')`, f.groupRole, f.childSet)
	var userBU, teamBU string
	if err := db.QueryRow(ctx, `SELECT (SELECT _ldv_business_unit::text FROM record_data.owned_read_rows WHERE id=$1),
		(SELECT _ldv_business_unit::text FROM record_data.owned_read_rows WHERE id=$2)`, f.id(1), f.id(91)).Scan(&userBU, &teamBU); err != nil {
		t.Fatal(err)
	}
	check := func(n int, owner, user, team, bu any, typ string) {
		t.Helper()
		row := decode(get(key(n)+selection, "reader", 200, pref))
		for name, want := range map[string]any{"_ownerid_value": owner, "_owninguser_value": user, "_owningteam_value": team, "_owningbusinessunit_value": bu} {
			got, visible := row[name]
			if !visible || got != want {
				t.Fatalf("wrong ownership property %s: %+v", name, row)
			}
			if want == nil && row[name+"@"+lookupLogicalNameTerm] != nil {
				t.Fatalf("null lookup annotation %+v", row)
			}
			if row[name+"@"+associatedNavigationTerm] != nil || row[name+"@"+formattedTerm] != nil {
				t.Fatalf("invented target navigation/name %+v", row)
			}
		}
		if row["_ownerid_value@"+lookupLogicalNameTerm] != typ || row["_owningbusinessunit_value@"+lookupLogicalNameTerm] != "businessunit" {
			t.Fatalf("polymorphic identity %+v", row)
		}
	}
	check(1, readerID, readerID, nil, userBU, "systemuser")
	check(91, mappedFixtureTeamID, nil, mappedFixtureTeamID, teamBU, "team")
	// Distinct-ID registry ownership must expose the local team, not
	// the raw Entra group, and the row BU rather than its owner's BU.
	if raw := get(key(91)+"/_ownerid_value/$value", "reader", 200); raw != mappedFixtureTeamID {
		t.Fatal("wrong owner raw", raw)
	}
	get(key(91)+"/_owninguser_value", "reader", 204)
	get(key(1)+"/_owningteam_value/$value", "reader", 204)
	row = decode(get(path+"(title='mapped-team')/_owningteam_value", "reader", 200))
	if row["value"] != mappedFixtureTeamID {
		t.Fatalf("alternate JSON property %+v", row)
	}
	get(key(93)+selection, "reader", 404, pref)
	if raw := filter("_ownerid_value eq "+mappedFixtureTeamID, "reader", 200); raw != "1" {
		t.Fatal("team count", raw)
	}
	if raw := filter("_ownerid_value eq "+testGroup, "reader", 200); raw != "0" {
		t.Fatal("raw claim counted as team", raw)
	}
	if raw := filter("_owningteam_value eq null", "reader", 200); raw != "2" {
		t.Fatal("null team count", raw)
	}
	if raw := filter("_ownerid_value eq "+adminID, "reader", 200); raw != "1" {
		t.Fatal("mapped shared owner count", raw)
	}
	filter("_ownerid_value eq '"+mappedFixtureTeamID+"'", "reader", 400)
	get(path+"?$orderby=_ownerid_value", "reader", 400)
	get(path+"(_ownerid_value="+mappedFixtureTeamID+")", "reader", 400)
	// The batch router applies the same source grants and annotation
	// preferences; a denied row never produces an owner identity.
	media, body := batchBody(t, batchGET(key(91)+"/_ownerid_value/$value"), batchGET(key(1)+"/_ownerid_value/$value"), batchGET(key(93)+"/_ownerid_value/$value"))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 3 || results[0].status != 200 || results[0].body != mappedFixtureTeamID || results[1].status != 200 || results[1].body != readerID || results[2].status != 404 {
		t.Fatalf("ownership batch %+v", results)
	}
	// Scoped pages must not keep a hidden anchor after access changes.
	query := path + "?$select=title,_ownerid_value&$filter=" + url.QueryEscape("_ownerid_value ne null")
	first := decode(get(query, "reader", 200, "odata.maxpagesize=1"))
	next, ok := first["@odata.nextLink"].(string)
	if !ok || next == "" {
		t.Fatalf("missing owner-filter continuation %+v", first)
	}
	get(next, "reader", 200)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid'`, f.groupRole, f.childSet)
	get(next, "reader", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'ownerid','read')`, f.groupRole, f.childSet)
	// Attribute targets are discoverable but no directory endpoints or
	// unrelated grants are introduced by reading the source owner.
	get(base+"teams("+mappedFixtureTeamID+")", "reader", 404)
	testTeamDirectory(t, ctx, db, request, base, teamTable, f.groupRole)
	testUserDirectory(t, ctx, db, request, base, userTable, f.groupRole)
	testTeamOwnershipFormatted(t, ctx, db, request, base, teamTable, f)
	testUserOwnershipFormatted(t, ctx, db, request, base, userTable, teamTable, f)
	testBusinessUnitDirectory(t, ctx, db, request, base, buTable, userBU, f)
	testOwnershipNavigation(t, ctx, db, request, base, userTable, teamTable, buTable, userBU, f)
	get(key(91)+"/ownerid", "admin", 404)
	request("PATCH", key(91), "admin", `{"ownerid":"`+readerID+`"}`, 400, http.Header{"If-Match": {"*"}})
	request("PATCH", key(91), "admin", `{"ownerid@odata.bind":"/teams(`+mappedFixtureTeamID+`)"}`, 400, http.Header{"If-Match": {"*"}})
	request("PUT", key(91)+"/_ownerid_value", "admin", `{"value":"`+readerID+`"}`, 400, nil)
	// In real request flow, a denied source field must not be made
	// visible by an annotation preference or an unprojected filter.
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='ownerid'`, f.groupRole, f.childSet)
	row = decode(get(key(91)+selection, "reader", 200, pref))
	if row["_ownerid_value"] != nil || row["_ownerid_value@"+lookupLogicalNameTerm] != nil {
		t.Fatalf("revoked owner field %+v", row)
	}
	filter("_ownerid_value eq "+mappedFixtureTeamID, "reader", 403)
	// Conditional reads with ownership lookups keep the conservative
	// lookup projection rule even when a versioned route is opted in.
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_version`)
	exec(`UPDATE catalog_record_routes SET allow_owned_version=true WHERE table_id=$1`, f.childTable)
	h, _ := request("GET", key(91)+"?$select=title", "admin", "", 200, nil)
	version := h.Get("ETag")
	if version == "" {
		t.Fatal("missing ownership route ETag")
	}
	request("GET", key(91)+"?$select=title", "admin", "", 304, http.Header{"If-None-Match": {version}})
	request("GET", key(91)+"?$select=_ownerid_value", "admin", "", 200, http.Header{"If-None-Match": {version}})
	exec(`UPDATE catalog_record_routes SET allow_owned_version=false WHERE table_id=$1`, f.childTable)
	exec(`DROP TRIGGER ldv_version ON record_data.owned_read_rows`)
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN _ldv_version`)
	// A colliding ordinary navigation name must not take over ownerid.
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='ownerid',allow_record_navigation=true,allow_owned_forward_read=true WHERE id=$1`, f.relationship)
	get(key(1)+"/ownerid", "admin", 404)
	capability(true)
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='parent',allow_owned_forward_read=false WHERE id=$1`, f.relationship)
	// A physical data column cannot masquerade as the authoritative owner.
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN ownerid uuid`)
	get(key(91)+selection, "admin", 500)
	if raw := get(base+"$metadata", "admin", 200); strings.Contains(raw, `Property Name="_ownerid_value"`) {
		t.Fatal("colliding physical owner advertised")
	}
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN ownerid`)
	// Malformed targets and non-strict routes must not reinterpret an
	// arbitrary physical UUID as authoritative owner data.
	exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=(SELECT id FROM catalog_attributes WHERE table_id=$1 AND logical_name='ownerid') AND target_table_id=$2`, f.childTable, teamTable)
	get(key(91)+selection, "admin", 500)
	exec(`INSERT INTO catalog_lookup_targets(attribute_id,attribute_type,target_table_id)
		SELECT id,attribute_type,$2::uuid FROM catalog_attributes WHERE table_id=$1 AND logical_name='ownerid'`, f.childTable, teamTable)
	exec(`UPDATE catalog_record_routes SET require_registered_teams=false WHERE table_id=$1`, f.childTable)
	get(key(91)+selection, "admin", 500)
	exec(`UPDATE catalog_record_routes SET require_registered_teams=true WHERE table_id=$1`, f.childTable)
	capability(true)
	checkRaw := get(key(91)+"/_ownerid_value/$value", "admin", 200)
	if checkRaw != mappedFixtureTeamID {
		t.Fatal("repaired owner mapping", checkRaw)
	}
}
