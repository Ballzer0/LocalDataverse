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

func testCustomBigIntRecords(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const second = "28596acc-1c8f-441f-b1e6-c90233888995"
	const third = "28596acc-1c8f-441f-b1e6-c90233888996"
	const fourth = "28596acc-1c8f-441f-b1e6-c90233888997"
	const upsert = "28596acc-1c8f-441f-b1e6-c90233888998"
	path := func(id string) string { return collection + "(" + id + ")" }
	first := path(firstID)
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN wide bigint, ADD COLUMN private_wide bigint, ADD COLUMN narrow integer`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_wide'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('create','write')`, role)
		exec(`UPDATE catalog_record_routes SET allow_create=false,allow_update=false WHERE table_id=$1`, tableID)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, tableID)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('wide','private_wide','narrow','bad_wide')`, tableID)
		exec(`DELETE FROM record_data.fixture_records WHERE title LIKE 'BigInt fixture %' OR id IN ($1,$2,$3,$4)`, second, third, fourth, upsert)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN wide,DROP COLUMN private_wide,DROP COLUMN narrow,DROP COLUMN IF EXISTS bad_wide`)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured)
		VALUES(gen_random_uuid(),$1,'wide','Wide','BigInt',false),
		(gen_random_uuid(),$1,'private_wide','PrivateWide','BigInt',true),
		(gen_random_uuid(),$1,'narrow','Narrow','Integer',false)`, tableID)
	exec(`UPDATE record_data.fixture_records SET wide=9007199254740993,private_wide=-9223372036854775808,narrow=1 WHERE id=$1`, firstID)
	exec(`INSERT INTO record_data.fixture_records(id,title,wide,private_wide) VALUES
		($1,'BigInt fixture max',9223372036854775807,9007199254740992),
		($2,'BigInt fixture min',-9223372036854775808,0),
		($3,'BigInt fixture null',NULL,NULL)`, second, third, fourth)
	read := func(address, token string, want any) {
		t.Helper()
		_, raw := request("GET", address+"?$select=wide,private_wide", token, "", 200, nil)
		var row map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&row); err != nil || row["wide"] != want {
			t.Fatalf("native Int64: %s", raw)
		}
		if token == "reader" {
			if _, ok := row["private_wide"]; ok {
				t.Fatalf("secured Int64 leaked: %s", raw)
			}
		}
	}
	read(first, "reader", json.Number("9007199254740993"))
	read(path(second), "reader", json.Number("9223372036854775807"))
	read(path(third), "reader", json.Number("-9223372036854775808"))
	read(path(fourth), "reader", nil)
	h, raw := request("GET", first+"/wide", "reader", "", 200, nil)
	assertJSONProperty(t, h, raw, "$metadata#fixture_records("+firstID+")/wide", json.Number("9007199254740993"))
	_, raw = request("GET", path(third)+"/wide/$value", "reader", "", 200, nil)
	if raw != "-9223372036854775808" {
		t.Fatalf("raw Int64: %q", raw)
	}
	request("GET", first+"/private_wide", "reader", "", 404, nil)
	request("GET", path(fourth)+"/wide", "reader", "", 204, nil)
	request("GET", first, "reader", "", 406, http.Header{"Accept": []string{"application/json; IEEE754Compatible=true"}})
	for _, tc := range []struct{ filter, count string }{
		{"wide eq 9007199254740993", "1"}, {"wide ne 9007199254740993", "3"},
		{"wide gt 9007199254740992", "2"}, {"wide ge 9223372036854775807", "1"},
		{"wide lt -9223372036854775807", "1"}, {"wide eq null", "1"},
		{"not (wide gt 9007199254740992)", "2"}, {"wide ge null", "1"},
	} {
		_, raw = request("GET", collection+"/$count?$filter="+url.QueryEscape(tc.filter), "reader", "", 200, nil)
		if raw != tc.count {
			t.Fatalf("Int64 filter %s: %q", tc.filter, raw)
		}
	}
	for _, filter := range []string{"wide eq 9223372036854775808", "wide le -9223372036854775809", "wide eq '9007199254740993'", "wide eq 1.0", "narrow eq 2147483648", "narrow gt 2147483648"} {
		request("GET", collection+"/$count?$filter="+url.QueryEscape(filter), "reader", "", 400, nil)
	}
	request("GET", collection+"/$count?$filter="+url.QueryEscape("wide eq 0 or private_wide gt 9007199254740992"), "reader", "", 403, nil)
	request("GET", collection+"?$select=id&$orderby=private_wide", "reader", "", 403, nil)
	next := collection + "?$select=id&$orderby=wide&$count=true"
	for i, want := range []string{fourth, third, firstID, second} {
		_, raw = request("GET", next, "reader", "", 200, nil, "odata.maxpagesize=1")
		var page struct {
			Value []map[string]any
			Next  string `json:"@odata.nextLink"`
			Count int    `json:"@odata.count"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Value) != 1 || page.Value[0]["id"] != want || len(page.Value[0]) != 1 || page.Count != 4 || (page.Next == "") != (i == 3) {
			t.Fatalf("Int64 ordering/paging: %s", raw)
		}
		next = page.Next
	}
	meta := base + "EntityDefinitions(" + tableID + ")/Attributes"
	typed := meta + "(LogicalName='wide')/" + bigIntAttributeCast
	_, raw = request("GET", typed+"?$select=MinValue,MaxValue", "reader", "", 200, nil)
	if !strings.Contains(raw, `"MinValue":null`) || !strings.Contains(raw, `"MaxValue":null`) {
		t.Fatalf("unconfigured bounds: %s", raw)
	}
	exec(`UPDATE catalog_attributes SET bigint_min_value=-9007199254740993,bigint_max_value=9007199254740993 WHERE table_id=$1 AND logical_name='wide'`, tableID)
	_, raw = request("GET", typed+"?$select=MinValue,MaxValue", "reader", "", 200, nil)
	var bounds struct {
		MetadataId         string
		MinValue, MaxValue int64
	}
	if err := json.Unmarshal([]byte(raw), &bounds); err != nil || bounds.MetadataId == "" || bounds.MinValue != -9007199254740993 || bounds.MaxValue != 9007199254740993 {
		t.Fatalf("typed Int64 bounds: %s", raw)
	}
	request("GET", meta+"("+bounds.MetadataId+")/"+bigIntAttributeCast, "reader", "", 200, nil)
	request("GET", meta+"("+bounds.MetadataId+")/"+integerAttributeCast, "reader", "", 404, nil)
	request("GET", meta+"/"+bigIntAttributeCast+"?$select=Format", "reader", "", 400, nil)
	request("PATCH", typed, "admin", `{"MinValue":-100}`, 405, nil)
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
				if p.Name == "wide" {
					found = p.Type == "Edm.Int64" && len(p.Annotations) == 1
				}
			}
		}
	}
	if !found {
		t.Fatal("BigInt CSDL missing")
	}
	match := http.Header{"If-Match": []string{"*"}}
	exec(`UPDATE catalog_record_routes SET allow_create=true,allow_update=true WHERE table_id=$1`, tableID)
	request("PATCH", first, "admin", `{"wide":1}`, 400, match)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('wide','private_wide','narrow','title')`, tableID)
	request("PATCH", first, "reader", `{"wide":1}`, 403, match)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','create','global'),($1,'fixture_records','write','global')`, role)
	request("PATCH", first, "reader", `{"wide":2,"private_wide":1}`, 403, match)
	read(first, "reader", json.Number("9007199254740993"))
	for _, body := range []string{`{"wide":9007199254740994}`, `{"wide":-9007199254740994}`, `{"wide":9223372036854775808}`, `{"wide":"1"}`, `{"wide":1.0}`, `{"wide":true}`, `{"narrow":2147483648}`} {
		request("PATCH", first, "admin", body, 400, match)
	}
	request("PATCH", first, "reader", `{"wide":-9007199254740993}`, 204, match)
	read(first, "reader", json.Number("-9007199254740993"))
	request("PUT", first+"/wide", "reader", `{"value":42}`, 204, nil)
	read(first, "reader", json.Number("42"))
	request("DELETE", first+"/wide", "reader", "", 204, nil)
	read(first, "reader", nil)
	request("POST", collection, "reader", `{"title":"BigInt fixture denied","private_wide":0}`, 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_wide','create'),($1,'fixture_records','private_wide','write'),($1,'fixture_records','private_wide','read')`, role)
	h, _ = request("POST", collection, "reader", `{"title":"BigInt fixture created","wide":9007199254740993,"private_wide":9223372036854775807}`, 204, nil)
	_, raw = request("GET", h.Get("OData-EntityId")+"?$select=wide,private_wide", "reader", "", 200, nil)
	if !strings.Contains(raw, `"private_wide":9223372036854775807`) || !strings.Contains(raw, `"wide":9007199254740993`) {
		t.Fatalf("exact POST: %s", raw)
	}
	request("PATCH", path(upsert), "reader", `{"title":"BigInt fixture upsert","wide":-9007199254740993}`, 204, nil)
	request("PATCH", path(upsert), "reader", `{"wide":9007199254740993}`, 204, nil)
	_, raw = request("GET", path(upsert)+"/wide/$value", "reader", "", 200, nil)
	if raw != "9007199254740993" {
		t.Fatalf("upsert precision: %q", raw)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_wide'`, role)
	request("GET", first+"/private_wide", "reader", "", 404, nil)
	request("PUT", first+"/private_wide", "reader", `{"value":0}`, 403, nil)
	for _, sql := range []string{
		`UPDATE catalog_attributes SET bigint_min_value=10,bigint_max_value=1 WHERE table_id=$1 AND logical_name='wide'`,
		`UPDATE catalog_attributes SET bigint_min_value=0 WHERE table_id=$1 AND logical_name='narrow'`,
	} {
		if _, err := db.Exec(ctx, sql, tableID); err == nil {
			t.Fatalf("bad Int64 bounds: %s", sql)
		}
	}
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN bad_wide integer`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_custom_update) VALUES(gen_random_uuid(),$1,'bad_wide','BadWide','BigInt',true)`, tableID)
	request("GET", first, "admin", "", 500, nil)
	request("PATCH", first, "admin", `{"bad_wide":0}`, 500, match)
}
