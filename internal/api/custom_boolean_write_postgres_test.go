package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testCustomBooleanWrites(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const keyID = "28596acc-1c8f-441f-b1e6-c90233888919"
	const newID = "28596acc-1c8f-441f-b1e6-c90233888920"
	const upsertID = "28596acc-1c8f-441f-b1e6-c90233888921"
	idPath := func(id string) string { return collection + "(" + id + ")" }
	first := idPath(firstID)
	patch := func(path, token, body, condition string, status int) {
		t.Helper()
		headers := http.Header{}
		if condition == "create" {
			headers.Set("If-None-Match", "*")
		} else if condition != "" {
			headers.Set("If-Match", condition)
		}
		request("PATCH", path, token, body, status, headers)
	}
	check := func(path string, active, private any) {
		t.Helper()
		_, raw := request("GET", path+"?$select=active,private_flag", "admin", "", 200, nil)
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		a, aOK := row["active"]
		p, pOK := row["private_flag"]
		if !aOK || !pOK || a != active || p != private {
			t.Fatalf("unexpected Boolean writes: %s", raw)
		}
	}
	exec(`ALTER TABLE record_data.fixture_records ADD CONSTRAINT boolean_test_title UNIQUE(title);
          ALTER TABLE record_data.fixture_records ALTER COLUMN active SET DEFAULT false;
          ALTER TABLE record_data.fixture_records ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid();
          CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.fixture_records FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_create=false,allow_update=false,emit_version=false WHERE table_id=$1`, tableID)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1`, tableID)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('create','write')`, role)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_flag'`, role)
		exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, keyID)
		exec(`DELETE FROM record_data.fixture_records WHERE title LIKE 'Boolean mutation %' OR id IN ($1,$2)`, newID, upsertID)
		exec(`UPDATE record_data.fixture_records SET active=true,private_flag=false WHERE id=$1`, firstID)
		exec(`DROP TRIGGER ldv_version ON record_data.fixture_records;
            ALTER TABLE record_data.fixture_records DROP COLUMN _ldv_version, DROP CONSTRAINT boolean_test_title, ALTER COLUMN active DROP DEFAULT`)
	}()
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'boolean_title','BooleanTitle',1)`, keyID, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, keyID, tableID)
	exec(`UPDATE catalog_record_routes SET allow_create=true,allow_update=true,emit_version=true WHERE table_id=$1`, tableID)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('active','private_flag','title')`, tableID)
	// CSDL no longer advertises a migration-enabled Boolean as read-only.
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
			for _, prop := range typ.Properties {
				if prop.Name == "active" {
					found = prop.Type == "Edm.Boolean" && len(prop.Annotations) == 0
				}
			}
		}
	}
	if !found {
		t.Fatal("enabled Boolean still advertised read-only")
	}
	patch(first, "reader", `{"active":false}`, "*", 403)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','write','global'),($1,'fixture_records','create','global')`, role)
	patch(first, "reader", `{"active":false,"private_flag":true}`, "*", 403)
	check(first, true, false) // no partial mutation when one field is denied.
	patch(first, "reader", `{"active":false}`, "*", 204)
	check(first, false, false)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_flag','write')`, role)
	patch(first, "reader", `{"active":null,"private_flag":true}`, "*", 204)
	check(first, nil, true)
	// Write permission does not grant read permission.
	_, raw = request("GET", first+"?$select=private_flag", "reader", "", 200, nil)
	if strings.Contains(raw, `"private_flag"`) {
		t.Fatalf("write grant leaked read: %s", raw)
	}
	// Wrong primitive types never coerce, including primary key or binding.
	for _, body := range []string{`{"active":"false"}`, `{"active":1}`, `{"active":[]}`, `{"active":{}}`, `{"title":true}`, `{"active":true,"active":false}`, `{"parent@odata.bind":false}`} {
		patch(first, "admin", body, "*", 400)
	}
	check(first, nil, true)
	h, _ := request("GET", first+"?$select=active", "admin", "", 200, nil)
	tag := h.Get("ETag")
	if tag == "" {
		t.Fatal("missing version")
	}
	patch(first, "admin", `{"active":true}`, tag, 204)
	patch(first, "admin", `{"active":false}`, tag, 412)
	check(first, true, true)
	// Create and write are independent, even on an existing upsert target.
	request("POST", collection, "reader", `{"title":"Boolean mutation denied","private_flag":false}`, 403, nil)
	patch(first, "reader", `{"private_flag":false}`, "", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_flag','create')`, role)
	h, _ = request("POST", collection, "reader", `{"title":"Boolean mutation default","private_flag":true}`, 204, nil)
	created := h.Get("OData-EntityId")
	if created == "" {
		t.Fatal("missing create identity")
	}
	check(created, false, true)
	patch(idPath(newID), "reader", `{"title":"Boolean mutation conditional","active":true,"private_flag":null}`, "create", 204)
	patch(idPath(newID), "reader", `{"title":"Boolean mutation overwrite","active":false}`, "create", 412)
	check(idPath(newID), true, nil)
	patch(idPath(upsertID), "reader", `{"title":"Boolean mutation upsert","active":false,"private_flag":true}`, "", 204)
	patch(idPath(upsertID), "reader", `{"active":true,"private_flag":false}`, "", 204)
	check(idPath(upsertID), true, false)
	// An alternate String address may mutate Boolean fields but cannot
	// accept a Boolean as a URL key value or repeated String key input.
	alias := collection + "(title='Boolean%20mutation%20alias')"
	patch(alias, "reader", `{"active":true}`, "create", 204)
	patch(alias, "reader", `{"active":false,"private_flag":true}`, "", 204)
	check(alias, false, true)
	patch(alias, "reader", `{"title":true,"active":true}`, "", 400)
	check(alias, false, true)
	patch(first, "reader", `{"active":false}`, "*", 204)
	exec(`UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1 AND logical_name='active'`, tableID)
	patch(first, "admin", `{"active":true}`, "*", 400)
	check(first, false, true)
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='active'`, tableID)
	exec(`UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1 AND logical_name='active'`, tableID)
	request("POST", collection, "admin", `{"title":"Boolean mutation opt-in denied","active":true}`, 400, nil)
	patch(first, "admin", `{"active":true}`, "", 400)
	check(first, false, true)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='active'`, tableID)
	exec(`ALTER TABLE record_data.fixture_records ADD CONSTRAINT boolean_required_fixture CHECK (active IS NOT NULL OR title='Boolean null')`)
	patch(first, "admin", `{"active":null}`, "*", 400)
	check(first, false, true)
	exec(`ALTER TABLE record_data.fixture_records DROP CONSTRAINT boolean_required_fixture`)
	// An incompatible physical column cannot be written, even for admin.
	exec(`ALTER TABLE record_data.fixture_records ALTER COLUMN active DROP DEFAULT;
        ALTER TABLE record_data.fixture_records ALTER COLUMN active TYPE text USING active::text`)
	patch(first, "admin", `{"active":true}`, "*", 500)
	exec(`ALTER TABLE record_data.fixture_records ALTER COLUMN active TYPE boolean USING active::boolean;
        ALTER TABLE record_data.fixture_records ALTER COLUMN active SET DEFAULT false`)
}
