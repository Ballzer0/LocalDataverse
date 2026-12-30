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

func testBusinessUnitDirectory(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, table, rowBU string, f ownedReverseFixture) {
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
	const formatted = `odata.include-annotations="OData.Community.Display.V1.FormattedValue"`
	const identity = `odata.include-annotations="Microsoft.Dynamics.CRM.lookuplogicalname"`
	const bu = "_owningbusinessunit_value"
	const rowName = "Record unit"
	var homeBU string
	if err := db.QueryRow(ctx, `SELECT business_unit::text FROM principals WHERE id=$1`, readerID).Scan(&homeBU); err != nil {
		t.Fatal(err)
	}
	if rowBU == homeBU {
		t.Fatal("fixture must distinguish row and caller BU")
	}
	path := base + "businessunits"
	key := path + "(" + rowBU + ")"
	source := base + f.childSet + "(" + f.id(1) + ")?$select=" + bu
	checkLabel := func(raw string, want any) {
		t.Helper()
		row := decode(raw)
		label, exists := row[bu+"@"+formattedTerm]
		if row[bu] != rowBU || label != want || exists != (want != nil) {
			t.Fatalf("incorrect BU lookup %+v, want %v", row, want)
		}
	}
	get(key, "admin", 404)
	checkLabel(get(source, "admin", 200, formatted), nil)
	// Existing catalog-only target ID is preserved. BusinessOwned
	// describes the platform entity, not an arbitrary custom route.
	if _, err := db.Exec(ctx, `UPDATE catalog_tables SET allow_bu_directory_read=true WHERE id=$1`, table); err == nil {
		t.Fatal("wrong ownership opt-in accepted")
	}
	if _, err := db.Exec(ctx, `UPDATE catalog_tables SET ownership='BusinessOwned' WHERE id=$1`, f.childTable); err == nil {
		t.Fatal("custom BusinessOwned route accepted")
	}
	exec(`UPDATE catalog_tables SET ownership='BusinessOwned',allow_bu_directory_read=true WHERE id=$1`, table)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
      (gen_random_uuid(),$1,'businessunitid','BusinessUnitId','Uniqueidentifier',true,false),
      (gen_random_uuid(),$1,'name','Name','String',false,true)`, table)
	exec(`UPDATE business_units SET directory_name=$2 WHERE id=$1`, rowBU, rowName)
	defer func() {
		exec(`UPDATE business_units SET directory_name=NULL WHERE id IN ($1,$2)`, rowBU, homeBU)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='businessunits'`, f.groupRole)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='businessunits'`, f.groupRole)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='owningbusinessunit'`, f.groupRole, f.childSet)
		exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='owningbusinessunit'`, f.childTable)
		exec(`UPDATE catalog_tables SET allow_bu_directory_read=false,ownership='OrganizationOwned' WHERE id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
	}()
	meta := decode(get(base+"EntityDefinitions(LogicalName='businessunit')?$select=MetadataId,OwnershipType,PrimaryIdAttribute,PrimaryNameAttribute", "reader", 200))
	if meta["MetadataId"] != table || meta["OwnershipType"] != "BusinessOwned" || meta["PrimaryIdAttribute"] != "businessunitid" || meta["PrimaryNameAttribute"] != "name" {
		t.Fatalf("BU metadata %+v", meta)
	}
	model := get(base+"$metadata", "admin", 200)
	if !strings.Contains(model, `EntitySet Name="businessunits"`) || !strings.Contains(model, `<Member Name="BusinessOwned" Value="4"/>`) || !strings.Contains(get(base, "admin", 200), `"name":"businessunits"`) {
		t.Fatal("BU model incomplete")
	}
	get(key, "reader", 403)
	checkLabel(get(source, "reader", 200, formatted), nil)
	row := decode(get(key, "admin", 200))
	if row["businessunitid"] != rowBU || row["name"] != rowName {
		t.Fatalf("BU projection %+v", row)
	}
	for _, private := range []string{"parent_id", "_parentbusinessunitid_value", "directory_name", "principals", "roles"} {
		if _, ok := row[private]; ok {
			t.Fatalf("private BU field %s", private)
		}
		get(key+"?$select="+private, "admin", 400)
	}
	home := path + "(" + homeBU + ")"
	if row := decode(get(home, "admin", 200)); row["name"] != nil {
		t.Fatalf("unknown unit name %+v", row)
	}
	get(home+"/name/$value", "admin", 204)
	get(home+"/name", "admin", 204)
	exec(`UPDATE business_units SET directory_name='Caller unit' WHERE id=$1`, homeBU)
	exec(`INSERT INTO role_grants VALUES($1,'businessunits','read','local')`, f.groupRole)
	get(home, "reader", 403)
	checkLabel(get(source, "reader", 200, formatted), nil)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='businessunits'`, f.groupRole)
	row = decode(get(key, "reader", 200))
	if _, ok := row["name"]; ok || row["businessunitid"] != rowBU {
		t.Fatalf("secured name exposed %+v", row)
	}
	get(key+"/name/$value", "reader", 404)
	get(path+"/$count?$filter="+url.QueryEscape("name eq 'Record unit'"), "reader", 403)
	get(path+"?$orderby=name", "reader", 403)
	checkLabel(get(source, "reader", 200, formatted), nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'businessunits','name','read')`, f.groupRole)
	checkLabel(get(source, "reader", 200, formatted), rowName)
	row = decode(get(source, "reader", 200, identity))
	if row[bu+"@"+lookupLogicalNameTerm] != "businessunit" || row[bu+"@"+formattedTerm] != nil {
		t.Fatalf("identity preferences %+v", row)
	}
	if got := get(key+"/name/$value", "reader", 200); got != rowName {
		t.Fatal("raw name", got)
	}
	if got := decode(get(key+"/name", "reader", 200))["value"]; got != rowName {
		t.Fatal("JSON name", got)
	}
	if got := get(path+"/$count?$filter="+url.QueryEscape("name eq 'Record unit'"), "reader", 200); got != "1" {
		t.Fatal("filtered count", got)
	}
	first := decode(get(path+"?$select=name&$orderby=name", "reader", 200, "odata.maxpagesize=1"))
	next, ok := first["@odata.nextLink"].(string)
	if !ok || next == "" {
		t.Fatalf("missing BU continuation %+v", first)
	}
	get(next, "reader", 200, "odata.maxpagesize=1")
	// Multiple records can share the BU label, but only already
	// authorized projected fields and rows may receive it.
	sourceRows := decode(get(base+f.childSet+"?$select="+bu+"&$top=10", "reader", 200, formatted))["value"].([]any)
	if len(sourceRows) != 3 {
		t.Fatalf("source rows %+v", sourceRows)
	}
	for _, r := range sourceRows {
		row := r.(map[string]any)
		if row[bu] != rowBU || row[bu+"@"+formattedTerm] != rowName {
			t.Fatalf("page BU values %+v", row)
		}
	}
	checkLabel(get(base+f.childSet+"(title='mapped-team')?$select="+bu, "reader", 200, formatted), rowName)
	get(base+f.childSet+"("+f.id(93)+")?$select="+bu, "reader", 404, formatted)
	media, body := batchBody(t, "GET "+source+" HTTP/1.1\r\nPrefer: "+formatted+"\r\n\r\n", batchGET(source))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 2 || results[0].status != 200 || results[1].status != 200 {
		t.Fatalf("BU batch %+v", results)
	}
	checkLabel(results[0].body, rowName)
	checkLabel(results[1].body, nil)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='owningbusinessunit'`, f.childTable)
	row = decode(get(source, "reader", 200, formatted))
	if _, ok := row[bu]; ok || row[bu+"@"+formattedTerm] != nil {
		t.Fatalf("secured source BU disclosed %+v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'owningbusinessunit','read')`, f.groupRole, f.childSet)
	checkLabel(get(source, "reader", 200, formatted), rowName)
	// Rename label without changing source record version.
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_version`)
	exec(`UPDATE catalog_record_routes SET allow_owned_version=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_owned_version=false WHERE table_id=$1`, f.childTable)
		exec(`DROP TRIGGER ldv_version ON record_data.owned_read_rows`)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN _ldv_version`)
	}()
	h, raw := request("GET", source, "reader", "", 200, nil, formatted)
	version := h.Get("ETag")
	if version == "" {
		t.Fatal("missing BU source version")
	}
	checkLabel(raw, rowName)
	exec(`UPDATE business_units SET directory_name='Renamed unit' WHERE id=$1`, rowBU)
	h, raw = request("GET", source, "reader", "", 200, http.Header{"If-None-Match": {version}}, formatted)
	if h.Get("ETag") != version {
		t.Fatal("BU name altered source version")
	}
	checkLabel(raw, "Renamed unit")
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='businessunits'`, f.groupRole)
	get(next, "reader", 403)
	_, raw = request("GET", source, "reader", "", 200, http.Header{"If-None-Match": {version}}, formatted)
	checkLabel(raw, nil)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='businessunits'`, f.groupRole)
	get(key, "reader", 403)
	checkLabel(get(source, "reader", 200, formatted), nil)
	// No policy mutation even by local system administrator.
	request("PATCH", key, "admin", `{"name":"overwrite"}`, 404, http.Header{"If-Match": {"*"}})
	request("POST", path, "admin", `{"name":"fake"}`, 404, nil)
	request("DELETE", key, "admin", "", 404, nil)
	request("PUT", key+"/name", "admin", `{"value":"overwrite"}`, 404, nil)
	exec(`CREATE TABLE record_data.bu_directory_shadow(businessunitid uuid PRIMARY KEY,name text)`)
	defer exec(`DROP TABLE record_data.bu_directory_shadow`)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_create,allow_update,allow_delete) VALUES($1,'bu_directory_shadow',true,true,true)`, table)
	defer exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
	exec(`INSERT INTO record_data.bu_directory_shadow VALUES($1,'shadow')`, rowBU)
	get(key, "admin", 500)
	get(source, "admin", 500, formatted)
	if strings.Contains(get(base+"$metadata", "admin", 200), `EntitySet Name="businessunits"`) {
		t.Fatal("conflicting BU advertised")
	}
	media, body = changesetBody(t, changeDelete(key))
	bh, raw = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	success, changes := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if success || len(changes) != 1 || changes[0].status != 404 {
		t.Fatalf("BU shadow mutations %+v", changes)
	}
	var shadow string
	if err := db.QueryRow(ctx, `SELECT name FROM record_data.bu_directory_shadow WHERE businessunitid=$1`, rowBU).Scan(&shadow); err != nil || shadow != "shadow" {
		t.Fatalf("BU shadow changed %q %v", shadow, err)
	}
	exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
	if decode(get(key, "admin", 200))["name"] != "Renamed unit" {
		t.Fatal("BU directory changed")
	}
}
