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

func testCustomChoiceRecords(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const local = "28596acc-1c8f-441f-b1e6-c90233888950"
	const global = "28596acc-1c8f-441f-b1e6-c90233888951"
	const second = "28596acc-1c8f-441f-b1e6-c90233888952"
	const third = "28596acc-1c8f-441f-b1e6-c90233888953"
	const fourth = "28596acc-1c8f-441f-b1e6-c90233888954"
	const keyed = "28596acc-1c8f-441f-b1e6-c90233888955"
	const upsert = "28596acc-1c8f-441f-b1e6-c90233888956"
	const altKey = "28596acc-1c8f-441f-b1e6-c90233888957"
	const mixedChoiceKey = "28596acc-1c8f-441f-b1e6-c90233888958"
	path := func(id string) string { return collection + "(" + id + ")" }
	first := path(firstID)
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN local_choice integer DEFAULT 10,
        ADD COLUMN shared_choice integer, ADD CONSTRAINT choice_fixture_title UNIQUE(title)`)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_create=false,allow_update=false WHERE table_id=$1`, tableID)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, tableID)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='shared_choice'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('create','write')`, role)
		exec(`DELETE FROM catalog_entity_keys WHERE id IN ($1,$2)`, altKey, mixedChoiceKey)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('local_choice','shared_choice')`, tableID)
		exec(`DELETE FROM catalog_choices WHERE id IN ($1,$2)`, local, global)
		exec(`DELETE FROM record_data.fixture_records WHERE title LIKE 'Choice fixture %' OR id IN ($1,$2,$3,$4,$5)`, second, third, fourth, keyed, upsert)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN local_choice,DROP COLUMN shared_choice,DROP CONSTRAINT choice_fixture_title`)
	}()
	exec(`INSERT INTO catalog_choices(id,name) VALUES($1,'fixture_shared_choice')`, global)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured,global_choice_id)
        VALUES(gen_random_uuid(),$1,'local_choice','LocalChoice','Picklist',false,NULL),
        (gen_random_uuid(),$1,'shared_choice','SharedChoice','Picklist',true,$2)`, tableID, global)
	exec(`INSERT INTO catalog_choices(id,attribute_id,name)
        SELECT $1,id,'fixture_local_choice' FROM catalog_attributes WHERE table_id=$2 AND logical_name='local_choice'`, local, tableID)
	// Labels and configured order deliberately differ from integer order.
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position,label) VALUES
        ($1,10,0,'[{"Label":"Alpha","LanguageCode":1033}]'),($1,2,1,'[{"Label":"Zulu","LanguageCode":1033}]'),
        ($1,0,2,'[{"Label":"Zero","LanguageCode":1033}]'),
        ($2,100,0,'[{"Label":"Alpha","LanguageCode":1033}]'),($2,200,1,'[{"Label":"Zulu","LanguageCode":1033}]')`, local, global)
	exec(`UPDATE record_data.fixture_records SET local_choice=10,shared_choice=100 WHERE id=$1`, firstID)
	exec(`INSERT INTO record_data.fixture_records(id,title,local_choice,shared_choice)
        VALUES($1,'Choice fixture smaller',2,200),($2,'Choice fixture zero',0,100),($3,'Choice fixture null',NULL,NULL)`, second, third, fourth)

	for _, tc := range []struct {
		address, field, token, want string
		status                      int
	}{
		{first, "local_choice", "reader", "10", 200}, {path(third), "local_choice", "reader", "0", 200},
		{path(fourth), "local_choice", "reader", "", 204}, {first, "shared_choice", "reader", "", 404},
		{first, "shared_choice", "admin", "100", 200},
	} {
		_, body := request("GET", tc.address+"/"+tc.field+"/$value", tc.token, "", tc.status, nil)
		if tc.status != 404 && body != tc.want {
			t.Fatalf("raw Choice: %q", body)
		}
	}
	for _, tc := range []struct {
		id     string
		want   any
		status int
	}{{firstID, json.Number("10"), 200}, {third, json.Number("0"), 200}, {fourth, nil, 204}} {
		h, body := request("GET", collection+"("+tc.id+")/local_choice", "reader", "", tc.status, nil)
		if tc.status == 200 {
			assertJSONProperty(t, h, body, "$metadata#fixture_records("+tc.id+")/local_choice", tc.want)
		} else if body != "" {
			t.Fatalf("null JSON property: %q", body)
		}
	}
	read := func(address, token string) map[string]any {
		t.Helper()
		_, raw := request("GET", address+"?$select=local_choice,shared_choice", token, "", 200, nil)
		var row map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	check := func(address string, localValue, globalValue any) {
		t.Helper()
		row := read(address, "admin")
		a, aOK := row["local_choice"]
		b, bOK := row["shared_choice"]
		if !aOK || !bOK || a != localValue || b != globalValue {
			t.Fatalf("unexpected native Choice values: %#v", row)
		}
	}
	check(first, json.Number("10"), json.Number("100"))
	check(path(third), json.Number("0"), json.Number("100"))
	check(path(fourth), nil, nil)
	if row := read(first, "reader"); row["local_choice"] != json.Number("10") {
		t.Fatalf("reader choice: %#v", row)
	} else if _, ok := row["shared_choice"]; ok {
		t.Fatalf("secured choice leaked: %#v", row)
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
				if p.Name == "local_choice" {
					found = p.Type == "Edm.Int32" && len(p.Annotations) == 1
				}
			}
		}
	}
	if !found {
		t.Fatal("missing read-only Choice CSDL")
	}
	for _, tc := range []struct {
		field, exp, id string
		options        int
	}{
		{"local_choice", "OptionSet", local, 3}, {"shared_choice", "GlobalOptionSet", global, 2},
	} {
		_, raw = request("GET", base+"EntityDefinitions("+tableID+")/Attributes(LogicalName='"+tc.field+"')/"+picklistAttributeCast+"?$select=LogicalName&$expand="+tc.exp, "reader", "", 200, nil)
		var data map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatal(err)
		}
		var metadata struct {
			ID      string `json:"MetadataId"`
			Options []struct{ Value int }
		}
		if err := json.Unmarshal(data[tc.exp], &metadata); err != nil || metadata.ID != tc.id || len(metadata.Options) != tc.options {
			t.Fatalf("Choice metadata does not match record mapping: %s", raw)
		}
	}
	count := func(filter, token string, status int, want string) {
		t.Helper()
		_, raw := request("GET", collection+"/$count?$filter="+url.QueryEscape(filter), token, "", status, nil)
		if status == 200 && strings.TrimSpace(raw) != want {
			t.Fatalf("%s count: %s", filter, raw)
		}
	}
	count("local_choice eq 0", "reader", 200, "1")
	count("local_choice ne 10", "reader", 200, "3")
	count("local_choice eq null", "reader", 200, "1")
	count("local_choice eq 999", "reader", 200, "0")
	for _, tc := range []struct{ filter, want string }{
		{"local_choice gt 2", "1"}, {"local_choice ge 2", "2"},
		{"local_choice lt 2", "1"}, {"local_choice le 2", "2"},
		{"local_choice gt null", "0"}, {"local_choice ge null", "1"},
		{"local_choice lt null", "0"}, {"local_choice le null", "1"},
		{"not (local_choice gt 2)", "3"},
		{"not (local_choice ge null)", "3"},
		// Numeric thresholds need not be members of the choice definition.
		{"local_choice gt 1 and local_choice lt 9", "1"},
	} {
		count(tc.filter, "reader", 200, tc.want)
	}
	count("local_choice gt 'Alpha'", "reader", 400, "")
	count("local_choice le false", "reader", 400, "")
	count("local_choice ge 0 or shared_choice gt null", "reader", 403, "")
	count("local_choice eq 'Alpha'", "reader", 400, "")
	count("local_choice eq true", "reader", 400, "")
	count("local_choice eq 10 or shared_choice eq 100", "reader", 403, "")
	request("GET", collection+"?$select=id&$orderby=shared_choice", "reader", "", 403, nil)
	next := collection + "?$select=id&$orderby=local_choice&$count=true"
	for i, id := range []string{fourth, third, second, firstID} {
		_, raw = request("GET", next, "reader", "", 200, nil, "odata.maxpagesize=1")
		var page struct {
			Value []map[string]any
			Next  string `json:"@odata.nextLink"`
			Count int    `json:"@odata.count"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Value) != 1 || page.Value[0]["id"] != id || len(page.Value[0]) != 1 || page.Count != 4 || (page.Next == "") != (i == 3) {
			t.Fatalf("Choice numeric ordering: %s", raw)
		}
		next = page.Next
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','shared_choice','read')`, role)
	count("shared_choice eq 100", "reader", 200, "2")
	count("shared_choice ge 100", "reader", 200, "3")
	// Check both range-filter and sort-only continuation permission revocation.
	var continuations []string
	for _, query := range []string{
		"$filter=" + url.QueryEscape("shared_choice ge 100") + "&$orderby=local_choice",
		"$orderby=shared_choice",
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
			ids := []string{third, second, firstID}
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
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='shared_choice'`, role)
	for _, next := range continuations {
		request("GET", next, "reader", "", 403, nil, "odata.maxpagesize=1")
	}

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
	patch(first, "admin", `{"local_choice":2}`, "*", 400)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('local_choice','shared_choice','title')`, tableID)
	patch(first, "reader", `{"local_choice":0}`, "*", 403)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','create','global'),($1,'fixture_records','write','global')`, role)
	patch(first, "reader", `{"local_choice":2,"shared_choice":200}`, "*", 403)
	check(first, json.Number("10"), json.Number("100"))
	patch(first, "reader", `{"local_choice":0}`, "*", 204)
	check(first, json.Number("0"), json.Number("100"))
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','shared_choice','write')`, role)
	patch(first, "reader", `{"local_choice":2,"shared_choice":10}`, "*", 400) // only valid in the other definition.
	check(first, json.Number("0"), json.Number("100"))
	for _, body := range []string{`{"local_choice":100}`, `{"local_choice":999}`, `{"local_choice":"Alpha"}`, `{"local_choice":"10"}`, `{"local_choice":true}`, `{"local_choice":1.0}`, `{"local_choice":2147483648}`} {
		patch(first, "admin", body, "*", 400)
	}
	patch(first, "reader", `{"local_choice":null,"shared_choice":200}`, "*", 204)
	check(first, nil, json.Number("200"))
	request("POST", collection, "reader", `{"title":"Choice fixture denied","shared_choice":100}`, 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','shared_choice','create')`, role)
	request("POST", collection, "reader", `{"title":"Choice fixture invalid create","local_choice":200}`, 400, nil)
	h, _ := request("POST", collection, "reader", `{"title":"Choice fixture default","shared_choice":100}`, 204, nil)
	check(h.Get("OData-EntityId"), json.Number("10"), json.Number("100"))
	patch(path(keyed), "reader", `{"title":"Choice fixture keyed","local_choice":2}`, "create", 204)
	patch(path(keyed), "reader", `{"title":"Choice fixture overwrite","local_choice":0}`, "create", 412)
	check(path(keyed), json.Number("2"), nil)
	patch(path(upsert), "reader", `{"title":"Choice fixture upsert","local_choice":999}`, "", 400)
	request("GET", path(upsert), "admin", "", 404, nil)
	patch(path(upsert), "reader", `{"title":"Choice fixture upsert","local_choice":0,"shared_choice":200}`, "", 204)
	patch(path(upsert), "reader", `{"local_choice":10,"shared_choice":100}`, "", 204)
	check(path(upsert), json.Number("10"), json.Number("100"))
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'choice_title','ChoiceTitle',1)`, altKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, altKey, tableID)
	alias := collection + "(title='Choice%20fixture%20alias')"
	patch(alias, "reader", `{"local_choice":2}`, "create", 204)
	patch(alias, "reader", `{"local_choice":0,"shared_choice":200}`, "", 204)
	check(alias, json.Number("0"), json.Number("200"))
	exec(`ALTER TABLE record_data.fixture_records ADD UNIQUE(title,local_choice)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'choice_mixed','ChoiceMixed',2)`, mixedChoiceKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,CASE logical_name WHEN 'title' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('title','local_choice')`, mixedChoiceKey, tableID)
	choiceAddress := collection + "(local_choice=0,title='Choice%20fixture%20typed')"
	patch(choiceAddress, "reader", `{"shared_choice":100}`, "create", 204)
	check(choiceAddress, json.Number("0"), json.Number("100"))
	patch(choiceAddress, "reader", `{"shared_choice":200,"local_choice":0}`, "", 204)
	check(choiceAddress, json.Number("0"), json.Number("200"))
	patch(choiceAddress, "reader", `{"shared_choice":100,"local_choice":2}`, "", 400)
	request("GET", collection+"(local_choice='0',title='Choice%20fixture%20typed')", "reader", "", 400, nil)
	request("GET", collection+"(local_choice=999,title='Choice%20fixture%20typed')", "reader", "", 404, nil)
	patch(collection+"(local_choice=999,title='Choice%20fixture%20invalid')", "admin", `{"shared_choice":100}`, "create", 400)
	patch(collection+"(local_choice=999,title='Choice%20fixture%20invalid')", "admin", `{"shared_choice":100}`, "", 400)
	// Retired choice values remain readable and queryable, but cannot be
	// explicitly written again. Unrelated writes do not rewrite old values.
	exec(`DELETE FROM catalog_choice_options WHERE choice_id=$1 AND value=2`, local)
	check(path(keyed), json.Number("2"), nil)
	check(collection+"(title='Choice%20fixture%20keyed',local_choice=2)", json.Number("2"), nil)
	count("local_choice eq 2", "reader", 200, "2")
	patch(path(keyed), "admin", `{"local_choice":2}`, "*", 400)
	patch(path(keyed), "admin", `{"shared_choice":100}`, "*", 204)
	check(path(keyed), json.Number("2"), json.Number("100"))
	exec(`DELETE FROM catalog_choices WHERE id=$1`, local)
	patch(first, "admin", `{"local_choice":null}`, "*", 500)
	request("GET", first+"?$select=local_choice", "admin", "", 500, nil)
}
