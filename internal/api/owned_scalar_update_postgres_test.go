package api

import (
	"context"
	"encoding/xml"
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
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.directRole, f.childSet)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(44), readerID)
	request("GET", key(44), "reader", "", 200, nil)
	patch(44, "reader", `{"rank_code":9}`, 404)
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
	request("PUT", key(41)+"/private_note", "reader", `{"value":"replacement"}`, 204, nil)
	request("DELETE", key(41)+"/private_note", "reader", "", 204, nil)
	request("GET", key(41)+"/private_note", "admin", "", 204, nil)
	// Wrong types, private owner assignments, bindings and unsupported
	// address/condition forms cannot become scalar mutations.
	for _, body := range []string{`{"rank_code":"9"}`, `{"_ldv_owner_id":"` + adminID + `"}`, `{"id":"` + f.id(42) + `"}`, `{"parent":null}`, `{"parent@odata.bind":"/other_owned_read_rows(` + f.id(4) + `)"}`} {
		patch(41, "admin", body, 400)
	}
	request("PATCH", path+"(title='update-own')", "admin", `{"rank_code":9}`, 400, star)
	request("PATCH", key(41), "admin", `{"rank_code":9}`, 501, http.Header{"If-Match": {`W/"stale"`}})
	request("PATCH", key(41), "admin", `{"rank_code":9}`, 404, nil)
	request("POST", path, "admin", `{"title":"not-created"}`, 404, nil)
	// Atomic rollback preserves both fields and incarnation.
	change := func(n int) string {
		return "PATCH " + key(n) + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + `{"rank_code":10}`
	}
	media, body := changesetBody(t, change(41), change(44))
	h, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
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
	patch(42, "reader", `{"rank_code":10}`, 204)
	patch(43, "reader", `{"rank_code":10}`, 404)
	patch(44, "reader", `{"rank_code":10}`, 404)
	exec(`UPDATE role_grants SET depth='deep' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patch(43, "reader", `{"rank_code":10}`, 204)
	patch(44, "reader", `{"rank_code":10}`, 404)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patch(44, "reader", `{"rank_code":10}`, 204)
	for n := 47; n <= 50; n++ {
		patch(n, "admin", `{"rank_code":10}`, 404)
	}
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
	media, body = changesetBody(t, change(41), change(44))
	h, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 2 || results[0].status != 204 || results[1].status != 204 {
		t.Fatalf("owned update commit %+v", results)
	}
}
