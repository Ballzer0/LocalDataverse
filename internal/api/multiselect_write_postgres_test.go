package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testMultiSelectWrite(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const table = "623cbaf9-5a0e-4f4a-a732-74f3a1aa6101"
	const local = "623cbaf9-5a0e-4f4a-a732-74f3a1aa6102"
	const global = "623cbaf9-5a0e-4f4a-a732-74f3a1aa6103"
	const id = "623cbaf9-5a0e-4f4a-a732-74f3a1aa6104"
	const created = "623cbaf9-5a0e-4f4a-a732-74f3a1aa6105"
	const upserted = "623cbaf9-5a0e-4f4a-a732-74f3a1aa6106"
	const key = "623cbaf9-5a0e-4f4a-a732-74f3a1aa6107"
	exec(`CREATE TABLE record_data.multiselect_writes(id uuid PRIMARY KEY,title text NOT NULL UNIQUE,options integer[],private_options integer[],create_only integer[],update_only integer[],read_only integer[],_ldv_version uuid NOT NULL DEFAULT gen_random_uuid())`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='multiselect_writes'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='multiselect_writes'`, role)
		exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, key)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_choices WHERE id=$1`, global)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.multiselect_writes`)
	}()
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.multiselect_writes FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`INSERT INTO record_data.multiselect_writes(id,title,options,private_options) VALUES($1,'Existing',ARRAY[1,2],ARRAY[1000])`, id)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
 VALUES($1,'multiselect_write','MultiSelectWrite','multiselect_writes','id','title','OrganizationOwned','multiselect_writes')`, table)
	exec(`INSERT INTO catalog_choices(id,name) VALUES($1,'multi_write_global')`, global)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,virtual_attribute_type_name,is_primary_id,is_secured,global_choice_id,allow_multiselect_read,allow_custom_create,allow_custom_update) VALUES
 (gen_random_uuid(),$1,'id','Id','Uniqueidentifier',NULL,true,false,NULL,false,false,false),
 (gen_random_uuid(),$1,'title','Title','String',NULL,false,false,NULL,false,true,true),
 (gen_random_uuid(),$1,'options','Options','Virtual','MultiSelectPicklistType',false,false,NULL,true,true,true),
 (gen_random_uuid(),$1,'private_options','PrivateOptions','Virtual','MultiSelectPicklistType',false,true,$2,true,true,true),
 (gen_random_uuid(),$1,'create_only','CreateOnly','Virtual','MultiSelectPicklistType',false,false,$2,true,true,false),
 (gen_random_uuid(),$1,'update_only','UpdateOnly','Virtual','MultiSelectPicklistType',false,false,$2,true,false,true),
 (gen_random_uuid(),$1,'read_only','ReadOnly','Virtual','MultiSelectPicklistType',false,false,$2,true,false,false)`, table, global)
	exec(`INSERT INTO catalog_choices(id,attribute_id,attribute_type,name)
 SELECT $2,id,'Virtual','multi_write_local' FROM catalog_attributes WHERE table_id=$1 AND logical_name='options'`, table, local)
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position)
 SELECT $1,n,n FROM generate_series(1,150) n`, local)
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position) VALUES($1,-2147483648,151),($1,2147483647,152),($1,0,153),($2,1000,0),($2,2000,1)`, local, global)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_create,allow_update,emit_version) VALUES($1,'multiselect_writes',true,true,true)`, table)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'title_key','TitleKey',1)`, key, table)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, key, table)
	set := base + "multiselect_writes"
	path := func(v string) string { return set + "(" + v + ")" }
	first := path(id)
	star := http.Header{"If-Match": {"*"}}
	absent := http.Header{"If-None-Match": {"*"}}
	patch := func(p, who, body string, want int, h http.Header) {
		t.Helper()
		request("PATCH", p, who, body, want, h)
	}
	read := func(p string) (http.Header, map[string]any) {
		t.Helper()
		h, raw := request("GET", p, "admin", "", 200, nil)
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return h, row
	}
	check := func(p string, options, private any) {
		t.Helper()
		_, row := read(p)
		if row["options"] != options || row["private_options"] != private {
			t.Fatalf("unexpected values: %v", row)
		}
	}
	patch(first, "reader", `{"options":"3,2"}`, 403, star)
	exec(`INSERT INTO role_grants VALUES($1,'multiselect_writes','read','global'),($1,'multiselect_writes','write','global')`, role)
	patch(first, "reader", `{"options":"3,2","private_options":"2000"}`, 403, star)
	patch(first, "reader", `{"private_options":"not-an-option"}`, 403, star)
	patch(first, "reader", `{"options":"3"}`, 403, nil)
	check(first, "1,2", "1000")
	patch(first, "reader", `{"options":" 3, 2 "}`, 204, star)
	check(first, "3,2", "1000")
	// IEEE number negotiation does not alter this string-valued property.
	ieee := http.Header{"If-Match": {"*"}, "Content-Type": {"application/json;IEEE754Compatible=true"}}
	patch(first, "reader", `{"options":2}`, 400, ieee)
	patch(first, "reader", `{"options":"3,2"}`, 204, ieee)
	check(first, "3,2", "1000")
	exec(`INSERT INTO role_field_grants VALUES($1,'multiselect_writes','private_options','create')`, role)
	patch(first, "reader", `{"private_options":"2000"}`, 403, star)
	exec(`INSERT INTO role_field_grants VALUES($1,'multiselect_writes','private_options','write')`, role)
	patch(first, "reader", `{"private_options":"2000, 1000","options":"0,-2147483648,2147483647"}`, 204, star)
	check(first, "0,-2147483648,2147483647", "2000,1000")
	// Read remains independent of write. Body/header negotiation cannot
	// coerce numeric or array JSON into the supported string.
	_, raw := request("GET", first+"?$select=private_options", "reader", "", 200, nil)
	if strings.Contains(raw, "private_options") {
		t.Fatalf("write grant exposed field: %s", raw)
	}
	before, _ := read(first)
	for _, bad := range []string{`""`, `" "`, `"1,1"`, `"1,,2"`, `"1,"`, `",1"`, `"01"`, `"+1"`, `"-0"`, `"1.0"`, `"1e0"`, `"2147483648"`, `"-2147483649"`, `"1000"`, `1`, `true`, `[1,2]`, `{}`, `"1'); DROP TABLE principals;--"`} {
		patch(first, "reader", `{"options":`+bad+`,"title":"Wrong"}`, 400, star)
	}
	after, row := read(first)
	if after.Get("ETag") != before.Get("ETag") || row["title"] != "Existing" {
		t.Fatalf("denied mutations changed row: %v", row)
	}
	patch(first, "reader", `{"options":"1,2","private_options":"1"}`, 400, star)
	check(first, "0,-2147483648,2147483647", "2000,1000")
	vals := make([]string, 151)
	for i := range vals {
		vals[i] = strconv.Itoa(i + 1)
	}
	patch(first, "admin", `{"options":"`+strings.Join(vals[:150], ",")+`"}`, 204, star)
	patch(first, "admin", `{"options":"`+strings.Join(vals, ",")+`"}`, 400, star)
	check(first, strings.Join(vals[:150], ","), "2000,1000")
	exec(`DELETE FROM catalog_choice_options WHERE choice_id=$1 AND value=150`, local)
	check(first, strings.Join(vals[:150], ","), "2000,1000")
	patch(first, "admin", `{"options":"150"}`, 400, star)
	patch(first, "admin", `{"options":"2"}`, 412, http.Header{"If-Match": {before.Get("ETag")}})
	request("PUT", first+"/options", "reader", `{"value":"3,2"}`, 204, nil)
	check(first, "3,2", "2000,1000")
	request("DELETE", first+"/options", "reader", "", 204, nil)
	check(first, nil, "2000,1000")
	var isNull bool
	if err := db.QueryRow(ctx, `SELECT options IS NULL FROM record_data.multiselect_writes WHERE id=$1`, id).Scan(&isNull); err != nil || !isNull {
		t.Fatalf("clear did not persist SQL null: %v %t", err, isNull)
	}
	patch(first, "admin", `{"options":null}`, 204, star)
	patch(first, "admin", `{"create_only":"1000"}`, 400, star)
	patch(first, "admin", `{"update_only":"1000"}`, 204, star)
	patch(first, "admin", `{"read_only":"1000"}`, 400, star)
	request("POST", set, "reader", `{"title":"Rejected","options":"1"}`, 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'multiselect_writes','create','global')`, role)
	h, _ := request("POST", set, "reader", `{"title":"Posted","options":"2,1","private_options":"1000","create_only":"2000"}`, 204, nil)
	posted := h.Get("OData-EntityId")
	if posted == "" {
		t.Fatal("missing created identity")
	}
	check(posted, "2,1", "1000")
	request("POST", set, "admin", `{"title":"NoUpdateOnly","update_only":"1000"}`, 400, nil)
	patch(path(created), "reader", `{"title":"Conditional","options":"3,1"}`, 204, absent)
	patch(path(created), "reader", `{"title":"Conditional","options":"1"}`, 412, absent)
	check(path(created), "3,1", nil)
	patch(path(upserted), "reader", `{"title":"Unconditional","options":"1,2","private_options":"1000"}`, 204, nil)
	check(path(upserted), "1,2", "1000")
	patch(path(upserted), "reader", `{"options":"2,1"}`, 204, nil)
	check(path(upserted), "2,1", "1000")
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='multiselect_writes' AND operation='create'`, role)
	patch(path(upserted), "reader", `{"private_options":"2000"}`, 403, nil)
	check(path(upserted), "2,1", "1000")
	patch(path(upserted), "reader", `{"private_options":"2000"}`, 204, star)
	check(path(upserted), "2,1", "2000")
	patch(set+"(title='Alternate')", "reader", `{"options":"3,2"}`, 204, absent)
	patch(set+"(title='Alternate')", "reader", `{"options":"1"}`, 204, star)
	check(set+"(title='Alternate')", "1", nil)
	// Verify both transaction branches and rollback of successful first
	// changeset operations when the next selection has an invalid member.
	change := func(p, body string) string {
		return "PATCH " + p + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + body
	}
	batch := func(ops ...string) (bool, []changesetResult) {
		t.Helper()
		media, body := changesetBody(t, ops...)
		h, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
		return readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	}
	patch(first, "reader", `{"options":"1,2"}`, 204, star)
	ok, res := batch(change(first, `{"options":"3"}`), change(path(upserted), `{"options":"999"}`))
	if ok || len(res) != 1 || res[0].status != 400 || res[0].id != "2" {
		t.Fatalf("changeset rollback: %+v", res)
	}
	check(first, "1,2", "2000,1000")
	ok, res = batch(change(first, `{"options":"3"}`), change(path(upserted), `{"options":"2"}`))
	if !ok || len(res) != 2 || res[0].status != 204 || res[1].status != 204 {
		t.Fatalf("changeset success: %+v", res)
	}
	check(first, "3", "2000,1000")
	check(path(upserted), "2", "2000")
	// CSDL should now only annotate the still-read-only field.
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	var doc struct {
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, typ := range doc.Types {
		if typ.Name == "multiselect_write" {
			for _, p := range typ.Properties {
				if p.Name == "options" || p.Name == "read_only" {
					if p.Type != "Edm.String" || (p.Name == "read_only") != (len(p.Annotations) == 1) {
						t.Fatalf("incorrect CSDL permissions: %+v", p)
					}
					count++
				}
			}
		}
	}
	if count != 2 {
		t.Fatal("missing CSDL fields")
	}
	// The enabled write field remains readable and physically typed; a
	// migration cannot disable its read gate while mutation opt-ins exist.
	if _, err := db.Exec(ctx, `UPDATE catalog_attributes SET allow_multiselect_read=false WHERE table_id=$1 AND logical_name='options'`, table); err == nil {
		t.Fatal("mutation without read gate accepted")
	}
	exec(`DELETE FROM catalog_choices WHERE id=$1`, local)
	patch(first, "admin", `{"options":null}`, 500, star)
	exec(`INSERT INTO catalog_choices(id,attribute_id,attribute_type,name)
 SELECT $2,id,'Virtual','multi_write_local' FROM catalog_attributes WHERE table_id=$1 AND logical_name='options'`, table, local)
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position) VALUES($1,1,0)`, local)
	exec(`ALTER TABLE record_data.multiselect_writes ALTER COLUMN options TYPE text USING options::text`)
	patch(first, "admin", `{"options":"1"}`, 500, star)
}
