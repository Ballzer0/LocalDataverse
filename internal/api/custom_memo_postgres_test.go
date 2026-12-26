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

func testCustomMemoRecords(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const second = "28596acc-1c8f-441f-b1e6-c90233888991"
	const third = "28596acc-1c8f-441f-b1e6-c90233888992"
	const upsert = "28596acc-1c8f-441f-b1e6-c90233888993"
	first := collection + "(" + firstID + ")"
	path := func(id string) string { return collection + "(" + id + ")" }
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN memo text, ADD COLUMN private_memo varchar(40)`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_memo'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('create','write')`, role)
		exec(`UPDATE catalog_record_routes SET allow_create=false,allow_update=false WHERE table_id=$1`, tableID)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, tableID)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('memo','private_memo','bad_memo')`, tableID)
		exec(`DELETE FROM record_data.fixture_records WHERE title LIKE 'Memo fixture %' OR id IN ($1,$2,$3)`, second, third, upsert)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN memo,DROP COLUMN private_memo,DROP COLUMN IF EXISTS bad_memo`)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured,string_max_length,string_format_name)
        VALUES(gen_random_uuid(),$1,'memo','Memo','Memo',false,12,'RichText'),(gen_random_uuid(),$1,'private_memo','PrivateMemo','Memo',true,40,'Text')`, tableID)
	exec(`UPDATE record_data.fixture_records SET memo=$2,private_memo='hidden memo' WHERE id=$1`, firstID, "Z\nø")
	exec(`INSERT INTO record_data.fixture_records(id,title,memo,private_memo) VALUES($1,'Memo fixture empty','',NULL),($2,'Memo fixture null',NULL,'secret')`, second, third)
	read := func(token, address string, want any) {
		t.Helper()
		_, raw := request("GET", address+"?$select=memo,private_memo", token, "", 200, nil)
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil || row["memo"] != want {
			t.Fatalf("unexpected Memo record: %s", raw)
		}
		if token == "reader" {
			if _, exists := row["private_memo"]; exists {
				t.Fatalf("secured Memo leaked: %s", raw)
			}
		}
	}
	read("reader", first, "Z\nø")
	read("reader", path(second), "")
	read("reader", path(third), nil)
	h, raw := request("GET", first+"/memo", "reader", "", 200, nil)
	assertJSONProperty(t, h, raw, "$metadata#fixture_records("+firstID+")/memo", "Z\nø")
	_, raw = request("GET", first+"/memo/$value", "reader", "", 200, nil)
	if raw != "Z\nø" {
		t.Fatalf("raw Memo: %q", raw)
	}
	_, raw = request("GET", path(second)+"/memo/$value", "reader", "", 200, nil)
	if raw != "" {
		t.Fatalf("empty Memo: %q", raw)
	}
	request("GET", path(third)+"/memo", "reader", "", 204, nil)
	request("GET", first+"/private_memo", "reader", "", 404, nil)
	request("GET", first+"/private_memo/$value", "reader", "", 404, nil)
	for _, tc := range []struct{ filter, count string }{
		{"contains(memo,'z')", "1"}, {"endswith(memo,'ø')", "1"}, {"memo eq ''", "1"},
		{"memo eq null", "1"}, {"memo ne ''", "2"},
	} {
		_, raw = request("GET", collection+"/$count?$filter="+url.QueryEscape(tc.filter), "reader", "", 200, nil)
		if raw != tc.count {
			t.Fatalf("Memo count %s: %q", tc.filter, raw)
		}
	}
	request("GET", collection+"/$count?$filter="+url.QueryEscape("memo eq 1"), "reader", "", 400, nil)
	request("GET", collection+"/$count?$filter="+url.QueryEscape("contains(private_memo,'secret')"), "reader", "", 403, nil)
	request("GET", collection+"?$select=id&$orderby=private_memo", "reader", "", 403, nil)
	next := collection + "?$select=id&$orderby=memo&$count=true"
	for i, want := range []string{third, second, firstID} {
		_, raw = request("GET", next, "reader", "", 200, nil, "odata.maxpagesize=1")
		var page struct {
			Value []map[string]any
			Next  string `json:"@odata.nextLink"`
			Count int    `json:"@odata.count"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Value) != 1 || page.Value[0]["id"] != want ||
			len(page.Value[0]) != 1 || (page.Next == "") != (i == 2) || page.Count != 3 {
			t.Fatalf("Memo ordering and pagination: %s", raw)
		}
		next = page.Next
	}
	meta := base + "EntityDefinitions(" + tableID + ")/Attributes"
	typed := meta + "(LogicalName='memo')/" + memoAttributeCast
	_, raw = request("GET", typed+"?$select=MaxLength,Format,FormatName", "reader", "", 200, nil)
	var info struct {
		MetadataId, Format string
		MaxLength          int
		FormatName         struct{ Value string }
	}
	if err := json.Unmarshal([]byte(raw), &info); err != nil || info.MetadataId == "" || info.Format != "Text" || info.MaxLength != 12 || info.FormatName.Value != "RichText" {
		t.Fatalf("Memo metadata: %s", raw)
	}
	request("GET", meta+"("+info.MetadataId+")/"+memoAttributeCast, "reader", "", 200, nil)
	request("GET", meta+"("+info.MetadataId+")/"+stringAttributeCast, "reader", "", 404, nil)
	_, raw = request("GET", meta+"/"+memoAttributeCast+"?$select=LogicalName&$filter="+url.QueryEscape("FormatName/Value eq 'RichText'"), "reader", "", 200, nil)
	if !strings.Contains(raw, `"LogicalName":"memo"`) || strings.Contains(raw, "private_memo") {
		t.Fatalf("Memo format query: %s", raw)
	}
	request("PATCH", typed, "admin", `{"MaxLength":100}`, 405, nil)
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
				if p.Name == "memo" {
					found = p.Type == "Edm.String" && len(p.Annotations) == 1
				}
			}
		}
	}
	if !found || !strings.Contains(raw, `Name="FormatName" Type="Microsoft.Dynamics.CRM.MemoFormatName"`) {
		t.Fatal("Memo CSDL missing")
	}
	exec(`UPDATE catalog_record_routes SET allow_create=true,allow_update=true WHERE table_id=$1`, tableID)
	match := http.Header{"If-Match": []string{"*"}}
	request("PATCH", first, "admin", `{"memo":"disabled"}`, 400, match)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('memo','private_memo','title')`, tableID)
	request("PATCH", first, "reader", `{"memo":"denied"}`, 403, match)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','create','global'),($1,'fixture_records','write','global')`, role)
	request("PATCH", first, "reader", `{"memo":"changed","private_memo":"denied"}`, 403, match)
	read("reader", first, "Z\nø")
	for _, body := range []string{`{"memo":true}`, `{"memo":1}`, `{"memo":"1234567890123"}`, `{"memo":"\u0000"}`} {
		request("PATCH", first, "admin", body, 400, match)
	}
	request("PATCH", first, "reader", `{"memo":"åååååååååååå"}`, 204, match)
	read("reader", first, "åååååååååååå")
	request("PUT", first+"/memo", "reader", `{"value":"one\ntwo"}`, 204, nil)
	read("reader", first, "one\ntwo")
	request("DELETE", first+"/memo", "reader", "", 204, nil)
	read("reader", first, nil)
	request("POST", collection, "reader", `{"title":"Memo fixture denied","private_memo":"no"}`, 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_memo','create'),($1,'fixture_records','private_memo','read'),($1,'fixture_records','private_memo','write')`, role)
	h, _ = request("POST", collection, "reader", `{"title":"Memo fixture created","memo":"hello\nworld","private_memo":"allowed"}`, 204, nil)
	_, raw = request("GET", h.Get("OData-EntityId")+"?$select=memo,private_memo", "reader", "", 200, nil)
	if !strings.Contains(raw, `"memo":"hello\nworld"`) || !strings.Contains(raw, `"private_memo":"allowed"`) {
		t.Fatalf("Memo POST: %s", raw)
	}
	request("PATCH", path(upsert), "reader", `{"title":"Memo fixture upsert","memo":"upsert"}`, 204, nil)
	request("PATCH", path(upsert), "reader", `{"memo":"updated"}`, 204, nil)
	_, raw = request("GET", path(upsert)+"?$select=memo", "reader", "", 200, nil)
	if !strings.Contains(raw, `"memo":"updated"`) {
		t.Fatalf("Memo upsert: %s", raw)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_memo'`, role)
	request("GET", first+"/private_memo", "reader", "", 404, nil)
	request("PUT", first+"/private_memo", "reader", `{"value":"revoked"}`, 403, nil)
	for _, stmt := range []string{
		`UPDATE catalog_attributes SET string_max_length=1048577 WHERE table_id=$1 AND logical_name='memo'`,
		`UPDATE catalog_attributes SET string_format_name='Url' WHERE table_id=$1 AND logical_name='memo'`,
	} {
		if _, err := db.Exec(ctx, stmt, tableID); err == nil {
			t.Fatalf("bad Memo metadata accepted: %s", stmt)
		}
	}
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN bad_memo integer`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_custom_update)
		VALUES(gen_random_uuid(),$1,'bad_memo','BadMemo','Memo',true)`, tableID)
	request("GET", first, "admin", "", 500, nil)
	request("PATCH", first, "admin", `{"bad_memo":"123"}`, 500, match)
}
