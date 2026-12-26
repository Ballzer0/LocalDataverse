package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"mime"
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
	stringAccept := http.Header{"Accept": []string{"application/json; IEEE754Compatible=true"}}
	checkMedia := func(h http.Header) {
		t.Helper()
		media, params, err := mime.ParseMediaType(h.Get("Content-Type"))
		if err != nil || media != "application/json" || params["ieee754compatible"] != "true" {
			t.Fatalf("missing negotiated media type: %v", h)
		}
	}
	h, raw = request("GET", first+"?$select=wide,narrow,private_wide,title", "reader", "", 200, stringAccept)
	checkMedia(h)
	if !strings.Contains(raw, `"wide":"9007199254740993"`) || !strings.Contains(raw, `"narrow":1`) ||
		strings.Contains(raw, "private_wide") || !strings.Contains(h.Get("Vary"), "Accept") {
		t.Fatalf("string-number projection: %s %v", raw, h)
	}
	for _, tc := range []struct{ id, want string }{{firstID, "9007199254740993"}, {second, "9223372036854775807"}, {third, "-9223372036854775808"}} {
		h, raw = request("GET", path(tc.id)+"/wide", "reader", "", 200, stringAccept)
		checkMedia(h)
		assertJSONProperty(t, h, raw, "$metadata#fixture_records("+tc.id+")/wide", tc.want)
	}
	h, raw = request("GET", path(third)+"/wide/$value", "reader", "", 200, stringAccept)
	if raw != "-9223372036854775808" || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Fatalf("raw value is not JSON: %q %v", raw, h)
	}
	h, raw = request("GET", collection+"?$select=wide,narrow&$count=true", "reader", "", 200, stringAccept, "odata.maxpagesize=1")
	checkMedia(h)
	var stringPage struct {
		Count string `json:"@odata.count"`
		Next  string `json:"@odata.nextLink"`
		Value []map[string]any
	}
	if err := json.Unmarshal([]byte(raw), &stringPage); err != nil || stringPage.Count != "4" || stringPage.Next == "" || len(stringPage.Value) != 1 {
		t.Fatalf("negotiated count/page: %s", raw)
	}
	h, raw = request("GET", stringPage.Next, "reader", "", 200, stringAccept, "odata.maxpagesize=1")
	checkMedia(h)
	if !strings.Contains(raw, `"@odata.count":"4"`) {
		t.Fatalf("negotiated continuation: %s", raw)
	}
	// An independent batch gives each inner response its own representation.
	media, body := batchBody(t, "GET "+first+"/wide HTTP/1.1\r\nAccept: application/json; IEEE754Compatible=true\r\n\r\n", batchGET(first+"/wide"))
	h, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": []string{media}})
	parts := readBatchResults(t, 200, h, strings.NewReader(raw))
	if len(parts) != 2 || parts[0].status != 200 || parts[1].status != 200 {
		t.Fatalf("batch numeric modes: %+v", parts)
	}
	checkMedia(parts[0].header)
	assertJSONProperty(t, parts[0].header, parts[0].body, "$metadata#fixture_records("+firstID+")/wide", "9007199254740993")
	assertJSONProperty(t, parts[1].header, parts[1].body, "$metadata#fixture_records("+firstID+")/wide", json.Number("9007199254740993"))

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
	h, raw = request("GET", typed+"?$select=MinValue,MaxValue", "reader", "", 200, stringAccept)
	checkMedia(h)
	if !strings.Contains(raw, `"MinValue":"-9007199254740993"`) || !strings.Contains(raw, `"MaxValue":"9007199254740993"`) {
		t.Fatalf("string-number metadata bounds: %s", raw)
	}
	h, raw = request("GET", meta+"/"+bigIntAttributeCast+"?$select=LogicalName,MinValue,MaxValue", "reader", "", 200, stringAccept)
	checkMedia(h)
	if !strings.Contains(raw, `"MinValue":null`) || !strings.Contains(raw, `"MinValue":"-9007199254740993"`) {
		t.Fatalf("collection metadata bounds: %s", raw)
	}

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
	stringMatch := match.Clone()
	stringMatch.Set("Content-Type", "application/json; IEEE754Compatible=true")
	stringBody := http.Header{"Content-Type": []string{"application/json; IEEE754Compatible=true"}}
	for _, bad := range []string{`{"wide":42}`, `{"wide":9007199254740993}`, `{"wide":"9223372036854775808"}`, `{"wide":"1e1"}`, `{"wide":"1.2"}`, `{"wide":" 1"}`, `{"narrow":"42"}`, `{"wide":"9007199254740994"}`} {
		request("PATCH", first, "admin", bad, 400, stringMatch)
	}
	request("PATCH", first, "reader", `{"wide":"-9007199254740993","private_wide":"0"}`, 403, stringMatch)
	read(first, "reader", json.Number("9007199254740993"))
	request("PATCH", first, "reader", `{"wide":"-9007199254740993","narrow":42,"title":"123"}`, 204, stringMatch)
	_, raw = request("GET", first+"?$select=wide,narrow,title", "reader", "", 200, nil)
	if !strings.Contains(raw, `"wide":-9007199254740993`) || !strings.Contains(raw, `"narrow":42`) ||
		!strings.Contains(raw, `"title":"123"`) {
		t.Fatalf("catalog type resolution: %s", raw)
	}
	// A changeset must use the same parser and roll back on a denied field.
	change := func(body string) string {
		return "PATCH " + first + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json; IEEE754Compatible=true\r\n\r\n" + body
	}
	media, body = changesetBody(t, change(`{"wide":"9007199254740993"}`), change(`{"private_wide":"1"}`))
	h, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": []string{media}})
	atomic, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if atomic || len(results) != 1 || results[0].status != 403 {
		t.Fatalf("denied string-number changeset: %t %+v", atomic, results)
	}
	read(first, "reader", json.Number("-9007199254740993"))
	media, body = changesetBody(t, change(`{"wide":"9007199254740993"}`), change(`{"narrow":5,"title":"Route fixture"}`))
	h, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": []string{media}})
	atomic, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !atomic || len(results) != 2 || results[0].status != 204 || results[1].status != 204 {
		t.Fatalf("committed string-number changeset: %t %+v", atomic, results)
	}
	read(first, "reader", json.Number("9007199254740993"))
	request("PUT", first+"/wide", "reader", `{"value":"-9007199254740993"}`, 204, stringBody)
	read(first, "reader", json.Number("-9007199254740993"))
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
	h, _ = request("POST", collection, "reader", `{"title":"BigInt fixture string","wide":"9007199254740993","private_wide":"9223372036854775807","narrow":11}`, 204, stringBody)
	_, raw = request("GET", h.Get("OData-EntityId")+"?$select=wide,private_wide,narrow", "reader", "", 200, stringAccept)
	if !strings.Contains(raw, `"wide":"9007199254740993"`) || !strings.Contains(raw, `"private_wide":"9223372036854775807"`) ||
		!strings.Contains(raw, `"narrow":11`) {
		t.Fatalf("string-number POST: %s", raw)
	}
	// A request's wire mode cannot change equality of a String alternate
	// key in the body and URL. A conflicting key still fails atomically.
	const aliasID = "28596acc-1c8f-441f-b1e6-c90233888999"
	exec(`ALTER TABLE record_data.fixture_records ADD CONSTRAINT bigint_wire_title UNIQUE(title)`)
	defer func() {
		exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, aliasID)
		exec(`ALTER TABLE record_data.fixture_records DROP CONSTRAINT bigint_wire_title`)
	}()
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'bigint_wire_title','BigIntWireTitle',1)`, aliasID, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, aliasID, tableID)
	alias := collection + "(title='BigInt%20fixture%20wire%20alias')"
	createHeader := stringBody.Clone()
	createHeader.Set("If-None-Match", "*")
	request("PATCH", alias, "reader", `{"title":"BigInt fixture wire alias","wide":"9007199254740993"}`, 204, createHeader)
	_, raw = request("GET", alias+"/wide/$value", "reader", "", 200, nil)
	if raw != "9007199254740993" {
		t.Fatalf("alternate-key wire value: %q", raw)
	}
	request("PATCH", collection+"(title='BigInt%20fixture%20wire%20conflict')", "reader", `{"title":"mismatch","wide":"0"}`, 400, createHeader)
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
