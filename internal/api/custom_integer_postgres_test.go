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

func testCustomIntegerRecords(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const second = "28596acc-1c8f-441f-b1e6-c90233888940"
	const third = "28596acc-1c8f-441f-b1e6-c90233888941"
	const fourth = "28596acc-1c8f-441f-b1e6-c90233888942"
	const keyed = "28596acc-1c8f-441f-b1e6-c90233888943"
	const upsert = "28596acc-1c8f-441f-b1e6-c90233888944"
	const aliasID = "28596acc-1c8f-441f-b1e6-c90233888945"
	const numericKey = "28596acc-1c8f-441f-b1e6-c90233888947"
	const mixedKey = "28596acc-1c8f-441f-b1e6-c90233888948"
	path := func(id string) string { return collection + "(" + id + ")" }
	first := path(firstID)
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN quantity integer DEFAULT 7,
        ADD COLUMN private_quantity integer, ADD CONSTRAINT integer_fixture_title UNIQUE(title)`)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_create=false,allow_update=false,allow_delete=false WHERE table_id=$1`, tableID)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, tableID)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_quantity'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('create','write','delete')`, role)
		exec(`DELETE FROM catalog_entity_keys WHERE id IN ($1,$2,$3)`, aliasID, numericKey, mixedKey)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('quantity','private_quantity')`, tableID)
		exec(`DELETE FROM record_data.fixture_records WHERE title LIKE 'Integer fixture %' OR id IN ($1,$2,$3,$4,$5)`, second, third, fourth, keyed, upsert)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN quantity,DROP COLUMN private_quantity,DROP CONSTRAINT integer_fixture_title`)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured)
        VALUES(gen_random_uuid(),$1,'quantity','Quantity','Integer',false),(gen_random_uuid(),$1,'private_quantity','PrivateQuantity','Integer',true)`, tableID)
	exec(`UPDATE record_data.fixture_records SET quantity=10,private_quantity=-2147483648 WHERE id=$1`, firstID)
	exec(`INSERT INTO record_data.fixture_records(id,title,quantity,private_quantity)
        VALUES($1,'Integer fixture negative',-2,2147483647),($2,'Integer fixture smaller',2,0),($3,'Integer fixture null',NULL,NULL)`, second, third, fourth)

	for _, tc := range []struct {
		address, field, token, want string
		status                      int
	}{
		{first, "quantity", "reader", "10", 200}, {path(second), "quantity", "reader", "-2", 200},
		{path(fourth), "quantity", "reader", "", 204}, {first, "private_quantity", "reader", "", 404},
		{first, "private_quantity", "admin", "-2147483648", 200},
	} {
		_, body := request("GET", tc.address+"/"+tc.field+"/$value", tc.token, "", tc.status, nil)
		if tc.status != 404 && body != tc.want {
			t.Fatalf("raw Integer: %q", body)
		}
	}
	for _, tc := range []struct {
		id     string
		want   any
		status int
	}{{firstID, json.Number("10"), 200}, {second, json.Number("-2"), 200}, {fourth, nil, 204}} {
		h, body := request("GET", collection+"("+tc.id+")/quantity", "reader", "", tc.status, nil)
		if tc.status == 200 {
			assertJSONProperty(t, h, body, "$metadata#fixture_records("+tc.id+")/quantity", tc.want)
		} else if body != "" {
			t.Fatalf("null JSON property: %q", body)
		}
	}
	read := func(address, token string) map[string]any {
		t.Helper()
		_, raw := request("GET", address+"?$select=quantity,private_quantity", token, "", 200, nil)
		var row map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	check := func(address, token string, want any) {
		t.Helper()
		row := read(address, token)
		if got, ok := row["quantity"]; !ok || got != want {
			t.Fatalf("unexpected native integer: %#v", row)
		}
		if token == "reader" {
			if _, ok := row["private_quantity"]; ok {
				t.Fatalf("secured integer leaked: %#v", row)
			}
		}
	}
	check(first, "reader", json.Number("10"))
	check(path(second), "reader", json.Number("-2"))
	check(path(fourth), "reader", nil)
	if got := read(first, "admin")["private_quantity"]; got != json.Number("-2147483648") {
		t.Fatalf("minimum integer: %#v", got)
	}
	if got := read(path(second), "admin")["private_quantity"]; got != json.Number("2147483647") {
		t.Fatalf("maximum integer: %#v", got)
	}
	_, raw := request("GET", base+"$metadata", "reader", "", 200, nil)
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
				if p.Name == "quantity" {
					found = p.Type == "Edm.Int32" && len(p.Annotations) == 1
				}
			}
		}
	}
	if !found {
		t.Fatal("missing read-only Int32 CSDL")
	}
	_, raw = request("GET", base+"EntityDefinitions("+tableID+")/Attributes?$select=LogicalName,AttributeType&$filter="+url.QueryEscape("AttributeType eq Microsoft.Dynamics.CRM.AttributeTypeCode'Integer'"), "reader", "", 200, nil)
	var metadata struct {
		Value []struct{ LogicalName, AttributeType string }
	}
	if err := json.Unmarshal([]byte(raw), &metadata); err != nil || len(metadata.Value) != 2 {
		t.Fatalf("Integer metadata: %s", raw)
	}
	for _, v := range metadata.Value {
		if v.AttributeType != "Integer" || (v.LogicalName != "quantity" && v.LogicalName != "private_quantity") {
			t.Fatalf("Integer metadata: %s", raw)
		}
	}
	count := func(filter, token string, status int, want string) {
		t.Helper()
		_, raw := request("GET", collection+"/$count?$filter="+url.QueryEscape(filter), token, "", status, nil)
		if status == 200 && strings.TrimSpace(raw) != want {
			t.Fatalf("%s count: %s", filter, raw)
		}
	}
	count("quantity eq -2", "reader", 200, "1")
	count("quantity eq +10", "reader", 200, "1")
	count("quantity ne 10", "reader", 200, "3")
	count("quantity eq null", "reader", 200, "1")
	count("not (quantity eq -2)", "reader", 200, "3")
	// Compare the complete nullable truth table, not only positive rows.
	for _, tc := range []struct{ filter, want string }{
		{"quantity gt 2", "1"}, {"quantity ge 2", "2"},
		{"quantity lt 2", "1"}, {"quantity le 2", "2"},
		{"quantity gt null", "0"}, {"quantity ge null", "1"},
		{"quantity lt null", "0"}, {"quantity le null", "1"},
		{"not (quantity gt 2)", "3"}, {"not (quantity le 2)", "2"},
		{"not (quantity lt null)", "4"}, {"not (quantity ge null)", "3"},
		{"quantity ge -2147483648 and quantity le 2147483647", "3"},
		{"not (quantity gt 2 or quantity lt 0)", "2"},
		{"quantity gt 0 and (quantity lt 10 or quantity eq 10)", "2"},
	} {
		count(tc.filter, "reader", 200, tc.want)
	}
	for _, filter := range []string{"quantity gt '2'", "quantity ge true", "title lt 'z'", "title le null", "id gt null", "quantity gt 2147483648", "quantity le 1.0"} {
		count(filter, "reader", 400, "")
	}
	count("quantity gt 0 or private_quantity gt null", "reader", 403, "")
	count("not (private_quantity ge 0)", "reader", 403, "")
	for _, filter := range []string{"quantity eq '10'", "quantity eq true", "title eq 10", "quantity eq 2147483648", "quantity eq -2147483649", "quantity eq 1e1", "quantity eq 1.0", "contains(quantity,'1')"} {
		count(filter, "reader", 400, "")
	}
	count("quantity eq 10 or private_quantity eq 0", "reader", 403, "")
	request("GET", collection+"?$select=id&$orderby=private_quantity", "reader", "", 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_quantity','read')`, role)
	count("private_quantity eq -2147483648", "reader", 200, "1")
	count("private_quantity ge -2147483648", "reader", 200, "3")
	count("private_quantity gt 0", "reader", 200, "1")
	for _, order := range []struct {
		query string
		ids   []string
	}{{"quantity asc", []string{fourth, second, third, firstID}}, {"quantity desc", []string{firstID, third, second, fourth}}} {
		next := collection + "?$select=id&$orderby=" + url.QueryEscape(order.query) + "&$count=true"
		for i, id := range order.ids {
			_, raw = request("GET", next, "reader", "", 200, nil, "odata.maxpagesize=1")
			var page struct {
				Value []map[string]any
				Next  string `json:"@odata.nextLink"`
				Count int    `json:"@odata.count"`
			}
			if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Value) != 1 || page.Value[0]["id"] != id || len(page.Value[0]) != 1 || page.Count != 4 || (page.Next == "") != (i == len(order.ids)-1) {
				t.Fatalf("integer ordering page: %s", raw)
			}
			next = page.Next
		}
	}
	// Check both range-filter and sort-only continuation permission revocation.
	var continuations []string
	for _, query := range []string{
		"$filter=" + url.QueryEscape("private_quantity ge -2147483648") + "&$orderby=quantity",
		"$orderby=private_quantity",
	} {
		_, raw = request("GET", collection+"?$select=id&"+query+"&$count=true", "reader", "", 200, nil, "odata.maxpagesize=1")
		var page struct {
			Value []map[string]any
			Next  string `json:"@odata.nextLink"`
			Count int    `json:"@odata.count"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil || page.Next == "" || len(page.Value) != 1 || len(page.Value[0]) != 1 {
			t.Fatalf("missing or malformed continuation: %s", raw)
		}
		continuations = append(continuations, page.Next)
		if strings.HasPrefix(query, "$filter=") {
			ids := []string{second, third, firstID}
			for i, id := range ids {
				if len(page.Value) != 1 || len(page.Value[0]) != 1 || page.Value[0]["id"] != id || page.Count != len(ids) || (page.Next == "") != (i == len(ids)-1) {
					t.Fatalf("range pagination: %#v", page)
				}
				if page.Next != "" {
					_, raw = request("GET", page.Next, "reader", "", 200, nil, "odata.maxpagesize=1")
					page.Value, page.Next, page.Count = nil, "", 0
					if err := json.Unmarshal([]byte(raw), &page); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_quantity'`, role)
	for _, next := range continuations {
		request("GET", next, "reader", "", 403, nil, "odata.maxpagesize=1")
	}

	// The migration permits but does not turn on either write operation.
	patch := func(address, token, body, condition string, status int) {
		t.Helper()
		h := http.Header{}
		if condition == "create" {
			h.Set("If-None-Match", "*")
		} else if condition != "" {
			h.Set("If-Match", condition)
		}
		request("PATCH", address, token, body, status, h)
	}
	exec(`UPDATE catalog_record_routes SET allow_create=true,allow_update=true WHERE table_id=$1`, tableID)
	patch(first, "admin", `{"quantity":0}`, "*", 400)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('quantity','private_quantity','title')`, tableID)
	patch(first, "reader", `{"quantity":0}`, "*", 403)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','create','global'),($1,'fixture_records','write','global')`, role)
	patch(first, "reader", `{"quantity":0,"private_quantity":1}`, "*", 403)
	check(first, "admin", json.Number("10"))
	patch(first, "reader", `{"quantity":-2147483648}`, "*", 204)
	check(first, "reader", json.Number("-2147483648"))
	for _, body := range []string{`{"quantity":2147483648}`, `{"quantity":-2147483649}`, `{"quantity":1.0}`, `{"quantity":1e1}`, `{"quantity":"10"}`, `{"quantity":true}`, `{"title":1}`, `{"id":1}`, `{"quantity":1,"quantity":2}`, `{"lookup@odata.bind":1}`} {
		patch(first, "admin", body, "*", 400)
	}
	check(first, "admin", json.Number("-2147483648"))
	patch(first, "reader", `{"quantity":null}`, "*", 204)
	check(first, "reader", nil)
	request("POST", collection, "reader", `{"title":"Integer fixture denied","private_quantity":0}`, 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_quantity','create')`, role)
	h, _ := request("POST", collection, "reader", `{"title":"Integer fixture default","private_quantity":0}`, 204, nil)
	check(h.Get("OData-EntityId"), "reader", json.Number("7"))
	patch(path(keyed), "reader", `{"title":"Integer fixture keyed","quantity":2147483647}`, "create", 204)
	patch(path(keyed), "reader", `{"title":"Integer fixture overwrite","quantity":0}`, "create", 412)
	check(path(keyed), "reader", json.Number("2147483647"))
	patch(path(upsert), "reader", `{"title":"Integer fixture upsert","quantity":0,"private_quantity":1}`, "", 403)
	request("GET", path(upsert), "admin", "", 404, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_quantity','write')`, role)
	patch(path(upsert), "reader", `{"title":"Integer fixture upsert","quantity":0,"private_quantity":1}`, "", 204)
	check(path(upsert), "reader", json.Number("0"))
	patch(path(upsert), "reader", `{"quantity":-3}`, "", 204)
	check(path(upsert), "reader", json.Number("-3"))
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'integer_title','IntegerTitle',1)`, aliasID, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, aliasID, tableID)
	alias := collection + "(title='Integer%20fixture%20alias')"
	patch(alias, "reader", `{"quantity":3}`, "create", 204)
	patch(alias, "reader", `{"quantity":12}`, "", 204)
	check(alias, "reader", json.Number("12"))
	patch(alias, "reader", `{"title":12,"quantity":13}`, "", 400)
	check(alias, "reader", json.Number("12"))
	// Metadata is migration-managed, with unknown facets preserved as null.
	meta := base + "EntityDefinitions(" + tableID + ")/Attributes"
	quantityMetadata := meta + "(LogicalName='quantity')/" + integerAttributeCast
	_, raw = request("GET", quantityMetadata+"?$select=LogicalName,MinValue,MaxValue,Format", "reader", "", 200, nil)
	var facets map[string]any
	if err := json.Unmarshal([]byte(raw), &facets); err != nil || facets["LogicalName"] != "quantity" {
		t.Fatalf("Integer cast: %s", raw)
	}
	for _, field := range []string{"MinValue", "MaxValue", "Format"} {
		if value, ok := facets[field]; !ok || value != nil {
			t.Fatalf("unset facet %s: %s", field, raw)
		}
	}
	id, ok := facets["MetadataId"].(string)
	if !ok || id == "" {
		t.Fatalf("missing Integer metadata ID: %s", raw)
	}
	exec(`UPDATE catalog_attributes SET integer_min_value=-10,integer_max_value=10,integer_format='Duration' WHERE id=$1`, id)
	for _, address := range []string{quantityMetadata, meta + "(" + id + ")/" + integerAttributeCast, base + "EntityDefinitions(LogicalName='testcatalogroute')/Attributes(LogicalName='quantity')/" + integerAttributeCast} {
		_, raw = request("GET", address+"?$select=MinValue,MaxValue,Format", "reader", "", 200, nil)
		facets = nil
		if err := json.Unmarshal([]byte(raw), &facets); err != nil || facets["MinValue"] != float64(-10) || facets["MaxValue"] != float64(10) || facets["Format"] != "Duration" ||
			facets["MetadataId"] != id || len(facets) != 5 {
			t.Fatalf("configured Integer facets: %s", raw)
		}
	}
	_, raw = request("GET", meta+"/"+integerAttributeCast+"?$select=LogicalName,MinValue,MaxValue,Format", "reader", "", 200, nil)
	var integers struct{ Value []map[string]any }
	if err := json.Unmarshal([]byte(raw), &integers); err != nil || len(integers.Value) != 2 {
		t.Fatalf("Integer cast list: %s", raw)
	}
	for _, attribute := range integers.Value {
		switch attribute["LogicalName"] {
		case "quantity":
			if attribute["Format"] != "Duration" || attribute["MinValue"] != float64(-10) {
				t.Fatalf("incorrect configured facets: %s", raw)
			}
		case "private_quantity":
			if attribute["Format"] != nil || attribute["MinValue"] != nil {
				t.Fatalf("incorrect unspecified facets: %s", raw)
			}
		default:
			t.Fatalf("foreign attribute in cast: %s", raw)
		}
	}
	request("GET", meta+"(LogicalName='title')/"+integerAttributeCast, "reader", "", 404, nil)
	request("GET", meta+"?$select=MinValue", "reader", "", 400, nil)
	request("GET", meta+"/"+integerAttributeCast+"?$select=MaxLength", "reader", "", 400, nil)
	request("PATCH", quantityMetadata, "admin", `{"MaxValue":100}`, 405, nil)
	for _, sql := range []string{
		`UPDATE catalog_attributes SET integer_min_value=11 WHERE id=$1`,
		`UPDATE catalog_attributes SET integer_format='Unsupported' WHERE id=$1`,
		`UPDATE catalog_attributes SET integer_max_value=10 WHERE table_id=$1 AND logical_name='title'`,
	} {
		arg := id
		if strings.Contains(sql, "table_id") {
			arg = tableID
		}
		if _, err := db.Exec(ctx, sql, arg); err == nil {
			t.Fatalf("invalid facet configuration accepted: %s", sql)
		}
	}
	// Existing rows and defaults are not silently rewritten. Each supplied
	// integer must satisfy the migration-owned bounds on every write path.
	check(alias, "reader", json.Number("12"))
	patch(alias, "reader", `{"quantity":11}`, "", 400)
	check(alias, "reader", json.Number("12"))
	patch(alias, "reader", `{"quantity":10}`, "", 204)
	check(alias, "reader", json.Number("10"))
	patch(first, "admin", `{"quantity":-11,"title":"Integer fixture forbidden rename"}`, "*", 400)
	check(first, "admin", nil)
	patch(first, "reader", `{"quantity":-10}`, "*", 204)
	check(first, "reader", json.Number("-10"))
	patch(first, "reader", `{"quantity":null}`, "*", 204)
	check(first, "reader", nil)
	request("POST", collection, "admin", `{"title":"Integer fixture outside","quantity":11}`, 400, nil)
	const outside = "28596acc-1c8f-441f-b1e6-c90233888946"
	patch(path(outside), "admin", `{"title":"Integer fixture outside","quantity":-11}`, "create", 400)
	patch(path(outside), "admin", `{"title":"Integer fixture outside","quantity":11}`, "", 400)
	request("GET", path(outside), "admin", "", 404, nil)
	patch(collection+"(title='Integer%20fixture%20outside')", "admin", `{"quantity":11}`, "create", 400)
	patch(collection+"(title='Integer%20fixture%20outside')", "admin", `{"quantity":-11}`, "", 400)
	request("GET", collection+"(title='Integer%20fixture%20outside')", "admin", "", 404, nil)
	// Native typed alternate keys share the existing exact catalog resolver
	// and write policy, including the newly configured integer bounds.
	exec(`ALTER TABLE record_data.fixture_records ADD UNIQUE(quantity), ADD UNIQUE(title,quantity)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES
	    ($1,$3,'integer_number','IntegerNumber',2),($2,$3,'integer_mixed','IntegerMixed',3)`, numericKey, mixedKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='quantity'`, numericKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,CASE logical_name WHEN 'title' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('title','quantity')`, mixedKey, tableID)
	number := func(n string) string { return collection + "(quantity=" + n + ")" }
	check(number("-2"), "reader", json.Number("-2"))
	check(number("2147483647"), "reader", json.Number("2147483647")) // historical value
	check(collection+"(quantity=2,title='Integer%20fixture%20smaller')", "reader", json.Number("2"))
	request("GET", number("-2"), "unknown", "", 403, nil)
	for _, bad := range []string{number("'-2'"), number("null"), number("true"), number("2147483648"), number("2.0"), collection + "(title=2)", collection + "(quantity=2,private_quantity=0)"} {
		status := 400
		if strings.Contains(bad, "private_quantity") {
			status = 403
		}
		request("GET", bad, "reader", "", status, nil)
	}
	request("GET", number("5"), "reader", "", 404, nil)
	patch(number("5"), "reader", `{"title":"Integer fixture numeric","quantity":"5"}`, "create", 400)
	patch(number("5"), "reader", `{"title":"Integer fixture numeric","quantity":6}`, "create", 400)
	patch(number("11"), "admin", `{"title":"Integer fixture numeric"}`, "create", 400)
	patch(number("5"), "reader", `{"title":"Integer fixture numeric","quantity":5}`, "create", 204)
	check(number("5"), "reader", json.Number("5"))
	patch(number("5"), "reader", `{"title":"Integer fixture numeric overwrite"}`, "create", 412)
	patch(number("5"), "reader", `{"quantity":6}`, "*", 400)
	patch(number("5"), "reader", `{"title":"Integer fixture numeric renamed"}`, "*", 204)
	patch(number("5"), "reader", `{"title":"Integer fixture numeric upsert","quantity":5}`, "", 204)
	patch(number("5"), "reader", `{"title":"Integer fixture numeric upsert","quantity":6}`, "", 400)
	patch(number("-5"), "reader", `{"title":"Integer fixture numeric created"}`, "", 204)
	check(number("-5"), "reader", json.Number("-5"))
	exec(`UPDATE catalog_record_routes SET allow_delete=true WHERE table_id=$1`, tableID)
	request("DELETE", number("5"), "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','delete','global')`, role)
	request("DELETE", number("5"), "reader", "", 204, nil)
	request("GET", number("5"), "reader", "", 404, nil)
	request("DELETE", collection+"(title='Integer%20fixture%20numeric%20created',quantity=-5)", "reader", "", 204, nil)
	request("GET", number("-5"), "reader", "", 404, nil)
	// A wider physical type cannot be silently narrowed or written.
	exec(`ALTER TABLE record_data.fixture_records ALTER COLUMN quantity TYPE bigint`)
	request("GET", first+"?$select=quantity", "admin", "", 500, nil)
	patch(first, "admin", `{"quantity":1}`, "*", 500)
}
