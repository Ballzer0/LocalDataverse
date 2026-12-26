package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Native binary64 values use the same authorized read path as other scalars.
// Metadata precision is descriptive until mutation semantics are implemented.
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
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role)
		exec(`UPDATE catalog_record_routes SET allow_update=false WHERE table_id=$1`, tableID)
		exec(`DELETE FROM record_data.fixture_records WHERE id IN ($1,$2,$3)`, second, third, fourth)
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
		`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='reading'`,
	} {
		if _, err := db.Exec(ctx, sql, tableID); err == nil {
			t.Fatalf("invalid Double configuration accepted: %s", sql)
		}
	}
	exec(`UPDATE record_data.fixture_records SET reading='NaN' WHERE id=$1`, firstID)
	request("GET", first+"?$select=reading", "reader", "", 500, nil)
	exec(`UPDATE record_data.fixture_records SET reading=0 WHERE id=$1`, firstID)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES(gen_random_uuid(),$1,'wrong_reading','WrongReading','Double')`, tableID)
	request("GET", first+"?$select=wrong_reading", "admin", "", 500, nil)
}
