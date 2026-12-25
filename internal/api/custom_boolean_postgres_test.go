package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Exercise typed values through the same real HTTP, policy and PostgreSQL
// fixture as the other custom record conformance cases. The temporary schema
// is operator-owned; the public API must never change it.
func testCustomBooleanReads(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, ...string) (http.Header, string),
	requestWithHeaders func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const second = "28596acc-1c8f-441f-b1e6-c90233888910"
	const third = "28596acc-1c8f-441f-b1e6-c90233888911"
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN active boolean, ADD COLUMN private_flag boolean`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_flag'`, role)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('active','private_flag')`, tableID)
		exec(`DELETE FROM record_data.fixture_records WHERE id IN ($1,$2)`, second, third)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN IF EXISTS active, DROP COLUMN IF EXISTS private_flag`)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured)
        VALUES(gen_random_uuid(),$1,'active','Active','Boolean',false),
        (gen_random_uuid(),$1,'private_flag','PrivateFlag','Boolean',true)`, tableID)
	exec(`UPDATE record_data.fixture_records SET active=true,private_flag=false WHERE id=$1`, firstID)
	exec(`INSERT INTO record_data.fixture_records(id,title,active,private_flag)
        VALUES($1,'Boolean false',false,true),($2,'Boolean null',NULL,NULL)`, second, third)

	testBooleanMetadata(t, ctx, db, request, base, tableID)
	_, raw := request("GET", base+"$metadata", "reader", "", 200)
	if !strings.Contains(raw, `Name="active" Type="Edm.Boolean"`) ||
		!strings.Contains(raw, `EnumMember="Org.OData.Core.V1.Permission/Read"`) {
		t.Fatalf("Boolean CSDL missing: %s", raw)
	}
	_, raw = request("GET", base+"EntityDefinitions("+tableID+")/Attributes?$select=LogicalName,AttributeType&$filter="+url.QueryEscape("AttributeType eq Microsoft.Dynamics.CRM.AttributeTypeCode'Boolean'"), "reader", "", 200)
	var attributes struct {
		Value []struct{ LogicalName, AttributeType string }
	}
	if err := json.Unmarshal([]byte(raw), &attributes); err != nil || len(attributes.Value) != 2 {
		t.Fatalf("Boolean metadata filter: %s", raw)
	}
	for _, a := range attributes.Value {
		if a.AttributeType != "Boolean" || (a.LogicalName != "active" && a.LogicalName != "private_flag") {
			t.Fatalf("Boolean metadata: %s", raw)
		}
	}

	for _, tc := range []struct {
		id, field, want string
		status          int
	}{
		{firstID, "active", "true", 200}, {second, "active", "false", 200}, {third, "active", "", 204},
		{firstID, "private_flag", "", 404}, {third, "private_flag", "", 404},
	} {
		_, body := request("GET", collection+"("+tc.id+")/"+tc.field+"/$value", "reader", "", tc.status)
		if tc.status != 404 && body != tc.want {
			t.Fatalf("raw Boolean: %q", body)
		}
	}
	for _, tc := range []struct {
		id     string
		want   any
		status int
	}{{firstID, true, 200}, {second, false, 200}, {third, nil, 204}} {
		h, body := request("GET", collection+"("+tc.id+")/active", "reader", "", tc.status)
		if tc.status == 200 {
			assertJSONProperty(t, h, body, "$metadata#fixture_records("+tc.id+")/active", tc.want)
		} else if body != "" {
			t.Fatalf("null JSON property: %q", body)
		}
	}
	read := func(id, token string) map[string]any {
		t.Helper()
		_, raw := request("GET", collection+"("+id+")?$select=active,private_flag", token, "", 200)
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	for _, tc := range []struct {
		id   string
		want any
	}{{firstID, true}, {second, false}, {third, nil}} {
		row := read(tc.id, "reader")
		if got, ok := row["active"]; !ok || got != tc.want {
			t.Fatalf("Boolean value: %#v", row)
		}
		if _, ok := row["private_flag"]; ok {
			t.Fatalf("secured Boolean leaked: %#v", row)
		}
	}
	if row := read(firstID, "admin"); row["private_flag"] != false {
		t.Fatalf("admin read: %#v", row)
	}
	count := func(predicate, token string, status int, want string) {
		t.Helper()
		_, raw := request("GET", collection+"/$count?$filter="+url.QueryEscape(predicate), token, "", status)
		if status == 200 && strings.TrimSpace(raw) != want {
			t.Fatalf("%s count: %s, want %s", predicate, raw, want)
		}
	}
	count("active eq true", "reader", 200, "1")
	count("active ne true", "reader", 200, "2")
	count("active eq null", "reader", 200, "1")
	count("not (active eq false)", "reader", 200, "2")
	count("active eq false or active eq null", "reader", 200, "2")
	for _, predicate := range []string{"active eq 'true'", "title eq true", "active eq 1", "contains(active,'true')", "active eq truex"} {
		count(predicate, "reader", 400, "")
	}
	count("active eq true or private_flag eq false", "reader", 403, "")
	request("GET", collection+"?$select=id&$orderby=private_flag", "reader", "", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_flag','read')`, role)
	if row := read(firstID, "reader"); row["private_flag"] != false {
		t.Fatalf("granted read: %#v", row)
	}
	count("private_flag eq true", "reader", 200, "1")
	for _, order := range []struct {
		query string
		ids   []string
	}{{"active asc", []string{third, second, firstID}}, {"active desc", []string{firstID, second, third}}} {
		next := collection + "?$select=id&$orderby=" + url.QueryEscape(order.query) + "&$count=true"
		for i, id := range order.ids {
			_, raw = request("GET", next, "reader", "", 200, "odata.maxpagesize=1")
			var page struct {
				Rows  []map[string]any `json:"value"`
				Next  string           `json:"@odata.nextLink"`
				Count int              `json:"@odata.count"`
			}
			if err := json.Unmarshal([]byte(raw), &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Rows) != 1 || page.Rows[0]["id"] != id || len(page.Rows[0]) != 1 || page.Count != 3 ||
				(page.Next == "") != (i == len(order.ids)-1) {
				t.Fatalf("ordered page %d: %s", i, raw)
			}
			next = page.Next
		}
	}
	_, raw = request("GET", collection+"?$select=id&$orderby=private_flag", "reader", "", 200, "odata.maxpagesize=1")
	var page struct {
		Next string `json:"@odata.nextLink"`
	}
	if err := json.Unmarshal([]byte(raw), &page); err != nil || page.Next == "" {
		t.Fatalf("next link: %s", raw)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_flag'`, role)
	request("GET", page.Next, "reader", "", 403, "odata.maxpagesize=1")
	// The administrator still requires migration-owned field opt-ins.
	exec(`UPDATE catalog_record_routes SET allow_update=true,allow_create=true WHERE table_id=$1`, tableID)
	for _, body := range []string{`{"active":false}`, `{"active":"false"}`, `{"active":null}`} {
		request("PATCH", collection+"("+firstID+")", "admin", body, 400)
		request("POST", collection, "admin", body, 400)
	}
	exec(`UPDATE catalog_record_routes SET allow_update=false,allow_create=false WHERE table_id=$1`, tableID)
	if row := read(firstID, "admin"); row["active"] != true {
		t.Fatalf("write changed value: %#v", row)
	}
	testCustomBooleanWrites(t, ctx, db, requestWithHeaders, base, collection, tableID, firstID, role)
	// The reader must not coerce misleading catalog declarations from text.
	exec(`ALTER TABLE record_data.fixture_records ALTER COLUMN active TYPE text USING active::text`)
	request("GET", collection+"("+firstID+")?$select=active", "admin", "", 500)
	request("GET", collection+"?$filter=active%20eq%20true", "admin", "", 500)
}
