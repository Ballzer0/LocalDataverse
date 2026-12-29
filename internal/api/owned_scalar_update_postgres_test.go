package api

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedScalarUpdate(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := base + f.childSet
	key := func(n int) string { return path + "(" + f.id(n) + ")" }
	star := http.Header{"If-Match": {"*"}}
	alt := func(title string) string { return path + "(title='" + title + "')" }
	composite := func(title string, n int) string { return path + fmt.Sprintf("(rank_code=%d,title='%s')", n, title) }
	patchAlt := func(address, who, payload string, status int) http.Header {
		t.Helper()
		h, _ := request("PATCH", address, who, payload, status, star)
		return h
	}
	patch := func(n int, who, body string, status int) {
		t.Helper()
		request("PATCH", key(n), who, body, status, star)
	}
	rank := func(n int, want int) {
		t.Helper()
		var actual int
		if err := db.QueryRow(ctx, `SELECT rank_code FROM record_data.owned_read_rows WHERE id=$1`, f.id(n)).Scan(&actual); err != nil || actual != want {
			t.Fatalf("row %d rank %d, want %d: %v", n, actual, want, err)
		}
	}
	capability := func(want bool) {
		t.Helper()
		_, raw := request("GET", base+"$metadata", "admin", "", 200, nil)
		var doc struct {
			Sets []csdlRecordSet `xml:"DataServices>Schema>EntityContainer>EntitySet"`
		}
		if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatal(err)
		}
		for _, s := range doc.Sets {
			if s.Name == f.childSet {
				if strings.Contains(s.Restrictions, `Property="Updatable" Bool="true"`) != want {
					t.Fatalf("owned update capability %s", s.Restrictions)
				}
				return
			}
		}
		t.Fatal("owned set absent")
	}
	for i := 1; i <= 10; i++ {
		exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,rank_code,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit)
			SELECT $1,'update-'||title,private_note,7,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit FROM record_data.owned_read_rows WHERE id=$2`, f.id(40+i), f.id(i))
	}
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id IN ($1,$2) AND entity=$3 AND operation='write'`, f.directRole, f.groupRole, f.childSet)
		exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
		exec(`UPDATE catalog_record_routes SET allow_owned_update=false WHERE table_id=$1`, f.childTable)
		exec(`UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM record_data.owned_read_rows WHERE title LIKE 'update-%'`)
	}()
	patch(41, "admin", `{"rank_code":8}`, 404)
	capability(false)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_owned_update=true WHERE table_id=$1`, f.parentTable); err == nil {
		t.Fatal("owned update without tracked lifecycle")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_update=true WHERE table_id=$1`, f.childTable)
	capability(true)
	patch(41, "admin", `{"rank_code":8}`, 400) // field opt-in remains independent
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('title','rank_code','private_note')`, f.childTable)
	patch(41, "reader", `{"rank_code":8}`, 403)
	patchAlt(alt("update-own"), "reader", `{"rank_code":8}`, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.directRole, f.childSet)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(44), readerID)
	request("GET", key(44), "reader", "", 200, nil)
	patch(44, "reader", `{"rank_code":9}`, 404)
	patchAlt(alt("update-outside"), "reader", `{"rank_code":9}`, 404)
	patchAlt(alt("missing"), "reader", `{"rank_code":9}`, 404)
	rank(44, 7)
	patch(42, "reader", `{"rank_code":9}`, 404)
	patch(43, "reader", `{"rank_code":9}`, 404)
	patch(46, "reader", `{"rank_code":9}`, 404)
	patch(51, "reader", `{"rank_code":9}`, 404)
	patch(41, "reader", `{"rank_code":8,"private_note":"denied"}`, 403)
	rank(41, 7)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','write')`, f.directRole, f.childSet)
	var originalGeneration string
	if err := db.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(41)).Scan(&originalGeneration); err != nil {
		t.Fatal(err)
	}
	patch(41, "reader", `{"rank_code":8,"private_note":"write-only"}`, 204)
	rank(41, 8)
	_, raw := request("GET", key(41)+"?$select=rank_code,private_note", "reader", "", 200, nil)
	if strings.Contains(raw, "write-only") || strings.Contains(raw, "private_note") {
		t.Fatalf("Write implied Read: %s", raw)
	}
	_, raw = request("GET", key(41)+"/private_note/$value", "admin", "", 200, nil)
	if raw != "write-only" {
		t.Fatalf("private update %s", raw)
	}
	// Alternate address selects the same row with independent Read and
	// Write and returns only the canonical GUID in the response header.
	h := patchAlt(alt("update-own"), "reader", `{"rank_code":8}`, 204)
	if h.Get("OData-EntityId") != key(41) {
		t.Fatalf("wrong alternate identity %v", h)
	}
	h = patchAlt(composite("update-own", 8), "reader", `{"private_note":"alternate"}`, 204)
	if h.Get("OData-EntityId") != key(41) {
		t.Fatalf("wrong composite identity %v", h)
	}
	request("PUT", composite("update-own", 8)+"/private_note", "reader", `{"value":"replacement"}`, 204, nil)
	request("DELETE", alt("update-own")+"/private_note", "reader", "", 204, nil)
	request("GET", key(41)+"/private_note", "admin", "", 204, nil)
	// Wrong types, private owner assignments, bindings and unsupported
	// address/condition forms cannot become scalar mutations.
	for _, body := range []string{`{"rank_code":"9"}`, `{"_ldv_owner_id":"` + adminID + `"}`, `{"id":"` + f.id(42) + `"}`, `{"parent":null}`, `{"parent@odata.bind":"/other_owned_read_rows(` + f.id(4) + `)"}`} {
		patch(41, "admin", body, 400)
	}
	patchAlt(alt("update-own"), "admin", `{"title":"update-own"}`, 400)
	patchAlt(composite("update-own", 8), "admin", `{"rank_code":8}`, 400)
	request("PUT", alt("update-own")+"/title", "admin", `{"value":"update-renamed"}`, 400, nil)
	request("DELETE", alt("update-own")+"/title", "admin", "", 400, nil)
	patchAlt(path+"(rank_code=8)", "admin", `{"private_note":"bad"}`, 400)
	patchAlt(composite("update-own", 7), "admin", `{"private_note":"missing"}`, 404)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	patchAlt(alt("update-own"), "reader", `{"rank_code":9}`, 403)
	patchAlt(alt("update-own"), "admin", `{"rank_code":9}`, 400)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_title_key`)
	patchAlt(alt("update-own"), "admin", `{"rank_code":9}`, 500)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_title_key UNIQUE(title)`)
	request("PATCH", alt("update-own"), "admin", `{"rank_code":9}`, 501, http.Header{"If-Match": {`W/"stale"`}})
	request("PATCH", key(41), "admin", `{"rank_code":9}`, 501, http.Header{"If-Match": {`W/"stale"`}})
	request("PATCH", key(41), "admin", `{"rank_code":9}`, 404, nil)
	request("POST", path, "admin", `{"title":"not-created"}`, 404, nil)
	// Atomic rollback preserves both fields and incarnation.
	change := func(address string) string {
		return "PATCH " + address + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + `{"rank_code":10}`
	}
	media, body := changesetBody(t, change(alt("update-own")), change(alt("update-outside")))
	h, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("owned update rollback %+v", results)
	}
	rank(41, 8)
	rank(44, 7)
	var currentGeneration string
	if err := db.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(41)).Scan(&currentGeneration); err != nil || currentGeneration != originalGeneration {
		t.Fatalf("update changed incarnation %s %v", currentGeneration, err)
	}
	// Write-only by GUID does not require a table Read grant.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
	request("GET", key(41), "reader", "", 403, nil)
	patchAlt(alt("update-own"), "reader", `{"rank_code":9}`, 403)
	patch(41, "reader", `{"rank_code":9}`, 204)
	rank(41, 9)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.groupRole, f.childSet)
	// Group-role membership and direct-basic inheritance are independent.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.groupRole, f.childSet)
	exec(`UPDATE group_roles SET direct_basic=false WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	patch(41, "reader", `{"rank_code":10}`, 404)
	patch(45, "reader-no-groups", `{"rank_code":10}`, 403)
	patch(45, "reader", `{"rank_code":10}`, 204)
	patch(46, "reader", `{"rank_code":10}`, 404)
	exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	patch(41, "reader", `{"rank_code":10}`, 204)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.groupRole, f.childSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','local')`, f.directRole, f.childSet)
	patchAlt(alt("update-local"), "reader", `{"rank_code":10}`, 404) // no scoped Read
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','local')`, f.directRole, f.childSet)
	patchAlt(alt("update-local"), "reader", `{"rank_code":10}`, 204)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.directRole, f.childSet)
	patch(43, "reader", `{"rank_code":10}`, 404)
	patch(44, "reader", `{"rank_code":10}`, 404)
	exec(`UPDATE role_grants SET depth='deep' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patch(43, "reader", `{"rank_code":10}`, 204)
	patch(44, "reader", `{"rank_code":10}`, 404)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(44))
	patchAlt(alt("update-outside"), "reader", `{"rank_code":10}`, 404) // global Write alone not enough
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(44), readerID)
	patchAlt(alt("update-outside"), "reader", `{"rank_code":10}`, 204)
	rank(44, 10)
	for n := 47; n <= 50; n++ {
		patch(n, "admin", `{"rank_code":10}`, 404)
	}
	// A valid lookup alternate key is still read-only on owned routes.
	const lookupKey = "df27e30a-25f0-4cb9-b264-d38aad7e5256"
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_update_lookup_key UNIQUE(parent_lookup,title)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'owned_update_lookup','OwnedUpdateLookup',3)`, lookupKey, f.childTable)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) SELECT $1,$2,id,CASE WHEN logical_name='parent_lookup' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('parent_lookup','title')`, lookupKey, f.childTable)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=true WHERE id=$1`, f.relationship)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=true,allow_owned_lookup_property_read=true WHERE id=$1`, f.lookup)
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(4), f.id(41))
	lookupAddress := path + "(_parent_lookup_value=" + f.id(4) + ",title='update-own')"
	request("GET", lookupAddress, "admin", "", 200, nil)
	patchAlt(lookupAddress, "admin", `{"rank_code":11}`, 400)
	exec(`UPDATE catalog_attributes SET allow_owned_lookup_property_read=false,allow_lookup_property_read=false WHERE id=$1`, f.lookup)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=false WHERE id=$1`, f.relationship)
	exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, lookupKey)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_update_lookup_key`)
	// A metadata UUID is not a scalar write if storage makes it a FK.
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN scalar_ref uuid REFERENCES record_data.other_owned_read_rows(id)`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_custom_update) VALUES(gen_random_uuid(),$1,'scalar_ref','ScalarRef','Uniqueidentifier',true)`, f.childTable)
	patch(41, "admin", `{"scalar_ref":"`+f.id(4)+`"}`, 400)
	exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='scalar_ref'`, f.childTable)
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN scalar_ref`)
	// No indirect mutation of other rows, even for local administrator.
	exec(`CREATE TABLE record_data.owned_update_dep(id uuid PRIMARY KEY,code text REFERENCES record_data.owned_read_rows(title) ON UPDATE CASCADE)`)
	capability(false)
	patch(41, "admin", `{"rank_code":11}`, 500)
	exec(`DROP TABLE record_data.owned_update_dep`)
	exec(`CREATE FUNCTION record_data.owned_update_extra() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW;END$$`)
	exec(`CREATE TRIGGER owned_update_extra BEFORE UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.owned_update_extra()`)
	capability(false)
	patch(41, "admin", `{"rank_code":11}`, 500)
	exec(`DROP TRIGGER owned_update_extra ON record_data.owned_read_rows`)
	exec(`DROP FUNCTION record_data.owned_update_extra()`)
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN generated_rank integer GENERATED ALWAYS AS (rank_code+1) STORED`)
	capability(false)
	patch(41, "admin", `{"rank_code":11}`, 500)
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN generated_rank`)
	capability(true)
	media, body = changesetBody(t, change(alt("update-own")), change(alt("update-outside")))
	h, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 2 || results[0].status != 204 || results[1].status != 204 {
		t.Fatalf("owned update commit %+v", results)
	}
}
