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

// Native binary64 values use the same authorized read path as other scalars.
// Opted-in mutations share the same authorized transaction paths.
func testDoubleMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const second = "28596acc-1c8f-441f-b1e6-c902338889c1"
	const third = "28596acc-1c8f-441f-b1e6-c902338889c2"
	const fourth = "28596acc-1c8f-441f-b1e6-c902338889c3"
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN reading double precision, ADD COLUMN secret_reading double precision, ADD COLUMN wrong_reading real`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='secret_reading'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('read','create','write')`, role)
		exec(`UPDATE catalog_record_routes SET allow_create=false,allow_update=false WHERE table_id=$1`, tableID)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, tableID)
		exec(`DELETE FROM record_data.fixture_records WHERE id IN ($1,$2,$3) OR title LIKE 'Double mutation %'`, second, third, fourth)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('reading','secret_reading','wrong_reading')`, tableID)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN reading,DROP COLUMN secret_reading,DROP COLUMN wrong_reading`)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured,double_min_value,double_max_value,double_precision)
        VALUES(gen_random_uuid(),$1,'reading','Reading','Double',false,-100000000000,100000000000,5),
        (gen_random_uuid(),$1,'secret_reading','SecretReading','Double',true,NULL,NULL,NULL)`, tableID)
	attrs := base + "EntityDefinitions(" + tableID + ")/Attributes"
	typed := attrs + "(LogicalName='reading')/" + doubleAttributeCast
	_, raw := request("GET", typed+"?$select=MinValue,MaxValue,Precision", "reader", "", 200, nil)
	var bounds struct {
		MetadataId         string
		MinValue, MaxValue float64
		Precision          int
	}
	if err := json.Unmarshal([]byte(raw), &bounds); err != nil || bounds.MetadataId == "" || bounds.MinValue != -1e11 || bounds.MaxValue != 1e11 || bounds.Precision != 5 {
		t.Fatalf("Double facets: %s", raw)
	}
	request("GET", attrs+"("+bounds.MetadataId+")/"+doubleAttributeCast, "reader", "", 200, nil)
	request("GET", attrs+"("+bounds.MetadataId+")/"+decimalAttributeCast, "reader", "", 404, nil)
	request("GET", typed, "unknown", "", 403, nil)
	request("GET", typed, "", "", 401, nil)
	request("PATCH", typed, "admin", `{"Precision":2}`, 405, nil)
	_, raw = request("GET", attrs+"/"+doubleAttributeCast+"?$select=LogicalName,MinValue,MaxValue,Precision", "reader", "", 200, nil)
	var rows struct{ Value []map[string]any }
	if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows.Value) != 2 || rows.Value[1]["LogicalName"] != "secret_reading" || rows.Value[1]["MinValue"] != nil || rows.Value[1]["MaxValue"] != nil || rows.Value[1]["Precision"] != nil {
		t.Fatalf("Double collection: %s", raw)
	}
	_, raw = request("GET", typed+"?$select=MinValue,MaxValue,Precision", "reader", "", 200, http.Header{"Accept": []string{"application/json; IEEE754Compatible=true"}})
	if !strings.Contains(raw, `"MaxValue":100000000000`) {
		t.Fatalf("Double should remain numeric under IEEE negotiation: %s", raw)
	}
	first := collection + "(" + firstID + ")"
	request("GET", first, "reader", "", 403, nil)
	request("GET", collection+"/$count", "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','read','global')`, role)
	exec(`UPDATE record_data.fixture_records SET reading=0.125,secret_reading=123.456 WHERE id=$1`, firstID)
	exec(`INSERT INTO record_data.fixture_records(id,title,reading) VALUES($1,'Double fixture next',0.12500000000000003),($2,'Double fixture negative',-2.5),($3,'Double fixture null',NULL)`, second, third, fourth)
	_, raw = request("GET", first+"?$select=reading,secret_reading", "reader", "", 200, nil)
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil || row["reading"] != 0.125 {
		t.Fatalf("Double projection: %s", raw)
	}
	if _, ok := row["secret_reading"]; ok {
		t.Fatalf("secured Double leaked: %s", raw)
	}
	request("GET", first+"/secret_reading", "reader", "", 404, nil)
	request("GET", first+"/reading", "reader", "", 200, nil)
	_, raw = request("GET", first+"/reading/$value", "reader", "", 200, nil)
	if raw != "0.125" {
		t.Fatalf("raw Double: %q", raw)
	}
	for _, tc := range []struct{ filter, count string }{
		{"reading eq 1.25e-1", "1"}, {"reading eq 0.12500000000000003", "1"},
		{"reading gt 0.125", "1"}, {"reading ge 0.125", "2"}, {"reading lt 0", "1"},
		{"reading ne 0.125", "3"}, {"reading eq null", "1"}, {"not (reading gt 0)", "2"},
	} {
		_, raw = request("GET", collection+"/$count?$filter="+url.QueryEscape(tc.filter), "reader", "", 200, nil)
		if raw != tc.count {
			t.Fatalf("Double filter %s: %q", tc.filter, raw)
		}
	}
	for _, bad := range []string{"reading eq '0.125'", "reading eq true", "reading eq NaN", "reading eq INF", "reading eq 1e9999", "title eq 1e2"} {
		request("GET", collection+"/$count?$filter="+url.QueryEscape(bad), "reader", "", 400, nil)
	}
	request("GET", collection+"/$count?$filter="+url.QueryEscape("reading eq 0 or secret_reading gt 1"), "reader", "", 403, nil)
	request("GET", collection+"?$select=id&$orderby=secret_reading", "reader", "", 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','secret_reading','read')`, role)
	request("GET", first+"/secret_reading", "reader", "", 200, nil)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='secret_reading'`, role)
	request("GET", first+"/secret_reading", "reader", "", 404, nil)
	next := collection + "?$select=id&$orderby=reading&$count=true"
	for i, want := range []string{fourth, third, firstID, second} {
		_, raw = request("GET", next, "reader", "", 200, nil, "odata.maxpagesize=1")
		var page struct {
			Value []map[string]any
			Next  string `json:"@odata.nextLink"`
			Count int    `json:"@odata.count"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Value) != 1 || page.Value[0]["id"] != want || len(page.Value[0]) != 1 || page.Count != 4 || (page.Next == "") != (i == 3) {
			t.Fatalf("Double paging: %s", raw)
		}
		next = page.Next
	}
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	var doc struct {
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, typ := range doc.Types {
		if typ.Name == "testcatalogroute" {
			for _, p := range typ.Properties {
				if p.Name == "reading" {
					found = p.Type == "Edm.Double" && len(p.Annotations) == 1
				}
			}
		}
	}
	if !found {
		t.Fatal("read-only Double CSDL missing")
	}
	exec(`UPDATE catalog_record_routes SET allow_update=true WHERE table_id=$1`, tableID)
	request("PATCH", first, "admin", `{"reading":1.25}`, 400, http.Header{"If-Match": []string{"*"}})
	for _, sql := range []string{
		`UPDATE catalog_attributes SET double_precision=6 WHERE table_id=$1 AND logical_name='reading'`,
		`UPDATE catalog_attributes SET double_min_value=2,double_max_value=1 WHERE table_id=$1 AND logical_name='reading'`,
		`UPDATE catalog_attributes SET double_max_value='NaN' WHERE table_id=$1 AND logical_name='reading'`,
		`UPDATE catalog_attributes SET double_min_value='-Infinity' WHERE table_id=$1 AND logical_name='reading'`,
		`UPDATE catalog_attributes SET double_precision=1 WHERE table_id=$1 AND logical_name='title'`,
	} {
		if _, err := db.Exec(ctx, sql, tableID); err == nil {
			t.Fatalf("invalid Double configuration accepted: %s", sql)
		}
	}
	match := http.Header{"If-Match": []string{"*"}}
	create := http.Header{"If-None-Match": []string{"*"}}
	ieee := match.Clone()
	ieee.Set("Content-Type", "application/json; IEEE754Compatible=true")
	exec(`UPDATE catalog_record_routes SET allow_create=true WHERE table_id=$1`, tableID)
	exec(`UPDATE catalog_attributes SET allow_custom_update=true,double_min_value=-2.5,double_max_value=2.5,double_precision=3 WHERE table_id=$1 AND logical_name='reading'`, tableID)
	request("PATCH", first, "reader", `{"reading":1.25}`, 403, match)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','create','global'),($1,'fixture_records','write','global')`, role)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name='title'`, tableID)
	request("POST", collection, "reader", `{"title":"Double mutation blocked","reading":1.25}`, 400, nil)
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='secret_reading'`, tableID)
	request("PATCH", first, "reader", `{"reading":1.25,"secret_reading":1}`, 403, match)
	_, raw = request("GET", first+"/reading/$value", "reader", "", 200, nil)
	if raw != "0.125" {
		t.Fatalf("mixed denied write changed reading: %s", raw)
	}
	for _, bad := range []string{
		`{"reading":2.501}`, `{"reading":-2.501}`, `{"reading":0.0001}`, `{"reading":1.2301e-1}`,
		`{"reading":"1.25"}`, `{"reading":true}`, `{"reading":"INF"}`, `{"reading":"NaN"}`,
		`{"reading":1e999999999999999}`, `{"reading":1e-400}`, `{"reading":100000000000.00001}`,
		`{"title":1e1}`,
	} {
		request("PATCH", first, "admin", bad, 400, match)
	}
	request("PATCH", first, "reader", `{"reading":1.2300e-1}`, 204, ieee)
	_, raw = request("GET", first+"/reading/$value", "reader", "", 200, nil)
	if raw != "0.123" {
		t.Fatalf("exponent round trip: %s", raw)
	}
	request("PATCH", first, "reader", `{"reading":"0.123"}`, 400, ieee)
	request("PUT", first+"/reading", "reader", `{"value":-2.5}`, 204, nil)
	_, raw = request("GET", first+"/reading/$value", "reader", "", 200, nil)
	if raw != "-2.5" {
		t.Fatalf("Double property PUT: %s", raw)
	}
	request("DELETE", first+"/reading", "reader", "", 204, nil)
	request("GET", first+"/reading", "reader", "", 204, nil)
	request("PATCH", first, "reader", `{"reading":0}`, 204, match)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name IN ('reading','secret_reading')`, tableID)
	request("POST", collection, "reader", `{"title":"Double mutation denied","reading":1,"secret_reading":1}`, 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','secret_reading','create'),($1,'fixture_records','secret_reading','write'),($1,'fixture_records','secret_reading','read')`, role)
	h, _ := request("POST", collection, "reader", `{"title":"Double mutation create","reading":2.5,"secret_reading":1.2345e-1}`, 204, http.Header{"Content-Type": []string{"application/json; IEEE754Compatible=true"}})
	_, raw = request("GET", h.Get("OData-EntityId")+"?$select=reading,secret_reading", "reader", "", 200, nil)
	if !strings.Contains(raw, `"reading":2.5`) || !strings.Contains(raw, `"secret_reading":0.12345`) {
		t.Fatalf("Double insert values: %s", raw)
	}
	request("PATCH", first, "reader", `{"secret_reading":0.000001}`, 400, match)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='secret_reading' AND operation='write'`, role)
	request("PATCH", first, "reader", `{"reading":1,"secret_reading":0.1}`, 403, match)
	// The authorized first mutation must roll back when the second fails, even
	// for exponent inputs decoded under the transactional batch path.
	patch := func(body string) string {
		return "PATCH " + first + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + body
	}
	batch := func(success bool, status int, ops ...string) {
		t.Helper()
		media, body := changesetBody(t, ops...)
		h, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": []string{media}})
		ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
		if ok != success || len(results) == 0 || results[len(results)-1].status != status {
			t.Fatalf("Double changeset: %+v", results)
		}
	}
	batch(false, 403, patch(`{"reading":1e0}`), patch(`{"secret_reading":0.1}`))
	_, raw = request("GET", first+"/reading/$value", "reader", "", 200, nil)
	if raw != "0" {
		t.Fatalf("denied Double changeset was not rolled back: %s", raw)
	}
	batch(true, 204, patch(`{"reading":1e0}`), patch(`{"reading":-1.2e0}`))
	_, raw = request("GET", first+"/reading/$value", "reader", "", 200, nil)
	if raw != "-1.2" {
		t.Fatalf("Double changeset write: %s", raw)
	}
	const conditional = "28596acc-1c8f-441f-b1e6-c902338889c4"
	const upsert = "28596acc-1c8f-441f-b1e6-c902338889c5"
	target := collection + "(" + conditional + ")"
	request("PATCH", target, "reader", `{"title":"Double mutation conditional","reading":0.001}`, 204, create)
	request("PATCH", target, "reader", `{"title":"Double mutation duplicate","reading":0.001}`, 412, create)
	request("PATCH", collection+"("+upsert+")", "reader", `{"title":"Double mutation upsert","reading":0.002}`, 204, nil)
	request("PATCH", collection+"("+upsert+")", "reader", `{"reading":0.003}`, 204, nil)
	_, raw = request("GET", collection+"("+upsert+")/reading/$value", "reader", "", 200, nil)
	if raw != "0.003" {
		t.Fatalf("Double upsert: %s", raw)
	}
	exec(`UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1 AND logical_name='reading'`, tableID)
	request("PATCH", target, "reader", `{"reading":1}`, 400, match)
	request("POST", collection, "reader", `{"title":"Double mutation create only","reading":1}`, 204, nil)
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='reading'`, tableID)
	// Enabled create/update changes CSDL permission annotation without any
	// change to the metadata cast's read-only contract.
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	doc.Types = nil
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	found = false
	for _, typ := range doc.Types {
		if typ.Name == "testcatalogroute" {
			for _, p := range typ.Properties {
				if p.Name == "reading" {
					found = p.Type == "Edm.Double" && len(p.Annotations) == 0
				}
			}
		}
	}
	if !found {
		t.Fatal("writable Double CSDL missing")
	}
	exec(`UPDATE record_data.fixture_records SET reading='NaN' WHERE id=$1`, firstID)
	request("GET", first+"?$select=reading", "reader", "", 500, nil)
	exec(`UPDATE record_data.fixture_records SET reading=0 WHERE id=$1`, firstID)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES(gen_random_uuid(),$1,'wrong_reading','WrongReading','Double')`, tableID)
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='wrong_reading'`, tableID)
	request("PATCH", first, "admin", `{"wrong_reading":1}`, 500, match)
	request("GET", first+"?$select=wrong_reading", "admin", "", 500, nil)
}
