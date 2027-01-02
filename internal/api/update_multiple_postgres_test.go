package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func bulkTarget(logical, key, id, fields string) string {
	return fmt.Sprintf(`{"@odata.type":"Microsoft.Dynamics.CRM.%s","%s":"%s",%s}`, logical, key, id, fields)
}
func bulkBody(items ...string) string { return `{"Targets":[` + strings.Join(items, ",") + `]}` }

func testUpdateMultipleHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, role string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const table = "a79fedc2-3d45-41b2-a600-256642000001"
	const one = "a79fedc2-3d45-41b2-a600-256642000002"
	const two = "a79fedc2-3d45-41b2-a600-256642000003"
	const absent = "a79fedc2-3d45-41b2-a600-256642000004"
	const attr = "a79fedc2-3d45-41b2-a600-256642000005"
	const rel = "a79fedc2-3d45-41b2-a600-256642000006"
	const alt = "a79fedc2-3d45-41b2-a600-256642000007"
	const set = "bulk_fixture_rows"
	const logical = "bulk_fixture_row"
	path := base + set
	action := path + "/" + updateMultipleAction
	exec(`CREATE TABLE record_data.bulk_fixture_rows(bulk_id uuid PRIMARY KEY,title text NOT NULL,code text UNIQUE,quantity integer,note text,parent_lookup uuid REFERENCES record_data.bulk_fixture_rows(bulk_id),_ldv_version uuid NOT NULL DEFAULT gen_random_uuid())`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.bulk_fixture_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`INSERT INTO record_data.bulk_fixture_rows(bulk_id,title,code,quantity,note) VALUES($1,'one','A',1,'private one'),($2,'two','B',2,'private two')`, one, two)
	exec(`UPDATE record_data.bulk_fixture_rows SET parent_lookup=$2 WHERE bulk_id=$1`, one, two)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,logical_collection_name,primary_id,primary_name,ownership) VALUES($1,$2,'BulkFixtureRow',$3,'bulk_logical_collection','bulk_id','title','OrganizationOwned')`, table, logical, set)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured,allow_custom_update) VALUES
		(gen_random_uuid(),$1,'bulk_id','BulkId','Uniqueidentifier',true,false,false),
		(gen_random_uuid(),$1,'title','Title','String',false,false,true),
		(gen_random_uuid(),$1,'code','Code','String',false,false,true),
		(gen_random_uuid(),$1,'quantity','Quantity','Integer',false,false,true),
		(gen_random_uuid(),$1,'note','Note','String',false,true,true),
		($2,$1,'parent_lookup','ParentLookup','Lookup',false,false,false)`, table, attr)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, attr, table)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reference_write) VALUES($1,'BulkSelf',$2,$3,'bulk_children','bulk_parent',true,true)`, rel, attr, table)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'bulk_code','BulkCode',1)`, alt, table)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) SELECT $1,$2,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='code'`, alt, table)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_update,emit_version) VALUES($1,$2,true,true)`, table, set)
	defer func() {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, role, set)
		exec(`DELETE FROM catalog_entity_keys WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE id=$1`, rel)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1`, attr)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.bulk_fixture_rows`)
	}()
	target := func(id, fields string) string { return bulkTarget(logical, "bulk_id", id, fields) }
	post := func(who string, status int, items ...string) http.Header {
		t.Helper()
		h, raw := request("POST", action, who, bulkBody(items...), status, http.Header{"If-None-Match": {"null"}})
		if status == 204 && (raw != "" || h.Get("OData-EntityId") != "" || h.Get("OData-Version") != "4.0") {
			t.Fatalf("bulk success response %s %v", raw, h)
		}
		return h
	}
	type state struct {
		title, version string
		quantity       int
		parent         *string
	}
	read := func(id string) state {
		t.Helper()
		var v state
		if err := db.QueryRow(ctx, `SELECT title,_ldv_version::text,quantity,parent_lookup::text FROM record_data.bulk_fixture_rows WHERE bulk_id=$1`, id).Scan(&v.title, &v.version, &v.quantity, &v.parent); err != nil {
			t.Fatal(err)
		}
		return v
	}
	check := func(id string, want int) {
		t.Helper()
		if v := read(id); v.quantity != want {
			t.Fatalf("quantity %s %d want %d", id, v.quantity, want)
		}
	}
	same := func(a, b state) bool {
		return a.title == b.title && a.version == b.version && a.quantity == b.quantity && ((a.parent == nil && b.parent == nil) || (a.parent != nil && b.parent != nil && *a.parent == *b.parent))
	}
	post("admin", 404, target(one, `"quantity":10`))
	_, raw := request("GET", base+"$metadata", "admin", "", 200, nil)
	if strings.Contains(raw, `Action Name="UpdateMultiple"`) {
		t.Fatal("disabled bulk action advertised")
	}
	testSDKDiscoveryHTTP(t, ctx, db, request, base, role, table, logical, set)
	testCreateMultipleHTTP(t, ctx, db, request, base, role, table, logical, set)
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=true WHERE table_id=$1`, table)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=false WHERE table_id=$1`, table); err == nil {
		t.Fatal("bulk without update capability")
	}
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	if strings.Count(raw, `Action Name="UpdateMultiple" IsBound="true"`) != 1 || !strings.Contains(raw, `Name="Targets" Type="Collection(Microsoft.Dynamics.CRM.crmbaseentity)" Nullable="false"`) {
		t.Fatal("incorrect bound action discovery")
	}
	post("reader", 403, target(one, `"quantity":10`))
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','global'),($1,$2,'write','global')`, role, set)
	testUpsertMultipleHTTP(t, ctx, db, request, base, role, table, logical, set)
	t0, u0 := read(one), read(two)
	post("reader", 204, target(one, `"quantity":10,"title":"changed"`), target(two, `"quantity":20`))
	check(one, 10)
	check(two, 20)
	if v := read(one); v.version == t0.version || v.title != "changed" || v.parent == nil || *v.parent != two {
		t.Fatal("first row update did not preserve identity/reference")
	}
	if read(two).version == u0.version {
		t.Fatal("second row version unchanged")
	}
	post("reader", 204, target(one, `"quantity":11`), target(strings.ToUpper(one), `"quantity":999,"note":"ignored"`), target(two, `"quantity":21`))
	check(one, 11)
	check(two, 21)
	first, second := read(one), read(two)
	// Catalog facts may be reused within an action, but never across
	// requests; bounds and every target's value are still checked.
	exec(`UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, table)
	post("reader", 400, target(one, `"quantity":12`), target(two, `"title":"denied-catalog"`))
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='title'`, table)
	exec(`UPDATE catalog_attributes SET integer_min_value=0,integer_max_value=100 WHERE table_id=$1 AND logical_name='quantity'`, table)
	post("reader", 400, target(one, `"quantity":12`), target(two, `"quantity":101`))
	exec(`UPDATE catalog_attributes SET integer_min_value=NULL,integer_max_value=NULL WHERE table_id=$1 AND logical_name='quantity'`, table)
	if !same(first, read(one)) || !same(second, read(two)) {
		t.Fatal("cached catalog facts bypassed current flags or target bounds")
	}

	post("reader", 403, target(one, `"quantity":12`), target(two, `"note":"denied"`))
	post("reader", 404, target(one, `"quantity":12`), target(absent, `"quantity":99`))
	post("reader", 400, target(one, `"quantity":12`), target(two, `"quantity":"invalid"`))
	post("reader", 400, target(one, `"quantity":12`), target(two, `"bulk_parent":null`)) // not a reference clear
	post("reader", 400, target(one, `"quantity":12`), bulkTarget("wrong_type", "bulk_id", two, `"quantity":22`))
	post("reader", 400, target(one, `"quantity":12`), `{"@odata.type":"Microsoft.Dynamics.CRM.bulk_fixture_row","code":"B","quantity":22}`)
	if !same(first, read(one)) || !same(second, read(two)) {
		t.Fatal("denied bulk changed rows or version")
	}
	post("reader", 409, target(one, `"quantity":12`), target(two, `"code":"A"`))
	if !same(first, read(one)) || !same(second, read(two)) {
		t.Fatal("unique conflict did not roll back")
	}
	request("POST", base+"accounts/"+updateMultipleAction, "admin", bulkBody(target(one, `"quantity":12`)), 404, nil)
	request("POST", action, "reader", bulkBody(target(one, `"quantity":12`)), 501, http.Header{"If-Match": {"*"}})
	request("POST", action+"?$select=title", "reader", bulkBody(target(one, `"quantity":12`)), 400, nil)
	request("POST", action, "reader", bulkBody(target(one, `"quantity":12`)), 400, nil, "return=representation")
	request("POST", action, "reader", bulkBody(`{"@odata.type":"Microsoft.Dynamics.CRM.bulk_fixture_row","@odata.id":"bulk_fixture_rows(code='A')","quantity":9}`), 400, nil)
	request("POST", action, "reader", bulkBody(`{"@odata.type":"Microsoft.Dynamics.CRM.bulk_fixture_row","bulk_id":"`+one+`","quantity":9,"quantity":10}`), 400, nil)
	// An action is a single result inside the existing atomic executor.
	good := changePost(action, bulkBody(target(one, `"quantity":30`), target(two, `"quantity":40`)))
	bad := changePost(action, bulkBody(target(absent, `"quantity":99`)))
	media, wire := changesetBody(t, good, bad)
	h, raw := request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("bulk group rollback %+v", results)
	}
	if !same(first, read(one)) || !same(second, read(two)) {
		t.Fatal("batch rollback changed bulk prefix")
	}
	patch := "PATCH " + path + "(" + two + ") HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n" + `{"quantity":41}`
	media, wire = changesetBody(t, good, patch)
	h, raw = request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 2 || results[0].status != 204 || results[1].status != 204 || results[0].header.Get("OData-EntityId") != "" {
		t.Fatalf("bulk group commit %+v", results)
	}
	check(one, 30)
	check(two, 41)
	media, wire = batchBody(t, good, bad)
	h, raw = request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	parts := readBatchResults(t, 200, h, strings.NewReader(raw))
	if len(parts) != 2 || parts[0].status != 204 || parts[1].status != 404 {
		t.Fatalf("independent bulk %+v", parts)
	}
	check(one, 30)
	check(two, 40)
	// Raw duplicate targets consume units even when the mutation is
	// deduplicated. The outer envelope is rejected before any DML.
	many := make([]string, 1000)
	for i := range many {
		many[i] = target(one, `"quantity":55`)
	}
	media, wire = batchBody(t, changePost(action, bulkBody(many...)), good)
	request("POST", base+"$batch", "reader", wire, 413, http.Header{"Content-Type": {media}})
	check(one, 30)
	post("reader", 400, append(many, many[0])...)
	check(one, 30)
	post("reader", 204, many...)
	check(one, 55)
	// Real 100-row distinct-record smoke test, not only a duplicate
	// coalescing stress case. A missing final record rolls all 100 back.
	exec(`INSERT INTO record_data.bulk_fixture_rows(bulk_id,title,quantity) SELECT ('a79fedc2-3d45-41b2-a601-'||lpad(i::text,12,'0'))::uuid,'scale-'||i,0 FROM generate_series(1,100) i`)
	distinct := make([]string, 100)
	for i := range distinct {
		distinct[i] = target(fmt.Sprintf("a79fedc2-3d45-41b2-a601-%012d", i+1), `"quantity":101`)
	}
	post("reader", 204, distinct...)
	countScale := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.bulk_fixture_rows WHERE title LIKE 'scale-%' AND quantity=$1`, want).Scan(&n); err != nil || n != 100 {
			t.Fatalf("distinct bulk %d rows at %d: %v", n, want, err)
		}
	}
	countScale(101)
	for i := range distinct {
		distinct[i] = target(fmt.Sprintf("a79fedc2-3d45-41b2-a601-%012d", i+1), `"quantity":102`)
	}
	post("reader", 404, append(distinct, target(absent, `"quantity":102`))...)
	countScale(101)
}

func testOwnedUpdateMultipleHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const logical = "owned_read_row"
	one, two, other := f.id(96), f.id(98), f.id(95)
	exec(`INSERT INTO record_data.owned_read_rows(id,title,rank_code,_ldv_owner_id,_ldv_business_unit) SELECT $1,'bulk-owned-two',7,$2,business_unit FROM principals WHERE id=$2`, two, readerID)
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_update_multiple=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM record_data.owned_read_rows WHERE id=$1`, two)
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND NOT grantee_is_team`, f.childTable, other, readerID)
	}()
	path := base + f.childSet + "/" + updateMultipleAction
	target := func(id, fields string) string { return bulkTarget(logical, "id", id, fields) }
	post := func(who string, status int, items ...string) {
		t.Helper()
		request("POST", path, who, bulkBody(items...), status, nil)
	}
	type state struct {
		rank    int
		version string
	}
	read := func(id string) state {
		t.Helper()
		var v state
		if err := db.QueryRow(ctx, `SELECT rank_code,_ldv_version::text FROM record_data.owned_read_rows WHERE id=$1`, id).Scan(&v.rank, &v.version); err != nil {
			t.Fatal(err)
		}
		return v
	}
	post("reader-no-groups", 204, target(one, `"rank_code":31`), target(two, `"rank_code":32`))
	oneBefore, twoBefore, otherBefore := read(one), read(two), read(other)
	if oneBefore.rank != 31 || twoBefore.rank != 32 {
		t.Fatal("owned bulk did not update both rows")
	}
	post("reader-no-groups", 404, target(one, `"rank_code":33`), target(other, `"rank_code":34`))
	if read(one) != oneBefore || read(other) != otherBefore {
		t.Fatal("owned bulk escaped row scope or changed prior version")
	}
	// Existing tracked scalar Write share may authorize GUID bulk
	// without conferring Read or navigation permissions.
	request("POST", base+grantAccessAction, "admin", strings.Replace(grantBody(logical, "id", other, readerID), "ReadAccess", "WriteAccess", 1), 204, nil)
	request("GET", base+f.childSet+"("+other+")", "reader-no-groups", "", 404, nil)
	post("reader-no-groups", 204, target(one, `"rank_code":33`), target(other, `"rank_code":34`))
	if read(one).rank != 33 || read(other).rank != 34 {
		t.Fatal("shared bulk scalar write not persisted")
	}
	request("POST", base+revokeAccessAction, "admin", revokeBody(logical, "id", other, readerID, "systemuser", "systemuserid"), 204, nil)
	oneBefore, otherBefore = read(one), read(other)
	post("reader-no-groups", 404, target(one, `"rank_code":35`), target(other, `"rank_code":36`))
	if read(one) != oneBefore || read(other) != otherBefore {
		t.Fatal("revoked bulk write changed row")
	}
	post("admin", 400, target(two, `"parent_lookup":null`))
	if read(two) != twoBefore {
		t.Fatal("bulk structural lookup mutation changed row")
	}
}
