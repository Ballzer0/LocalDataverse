package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testUpsertMultipleHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, role, table, logical, set string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := base + set + "/" + upsertMultipleAction
	target := func(fields string) string {
		return fmt.Sprintf(`{"@odata.type":"Microsoft.Dynamics.CRM.%s",%s}`, logical, fields)
	}
	alias := func(code, fields string) string {
		return target(fmt.Sprintf(`"@odata.id":"%s(code='%s')",%s`, set, code, fields))
	}
	const existing = "a79fedc2-3d45-41b2-a600-256642000101"
	const newID = "a79fedc2-3d45-41b2-a600-256642000102"
	guidTarget := func(id, fields string) string { return bulkTarget(logical, "bulk_id", id, fields) }
	post := func(who string, status int, items ...string) {
		t.Helper()
		h, raw := request("POST", path, who, bulkBody(items...), status, http.Header{"If-None-Match": {"null"}})
		if h.Get("OData-EntityId") != "" || status == 204 && (raw != "" || h.Get("OData-Version") != "4.0") {
			t.Fatalf("upsert multiple response %s %v", raw, h)
		}
	}
	defer func() {
		exec(`UPDATE catalog_record_routes SET allow_create_multiple=false,allow_create=false,allow_update_multiple=true WHERE table_id=$1`, table)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1`, table)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, role, set)
		exec(`DELETE FROM record_data.bulk_fixture_rows WHERE title LIKE 'upsert-bulk-%'`)
	}()
	post("admin", 404, alias("UB-A", `"title":"upsert-bulk-a"`))
	exec(`UPDATE catalog_record_routes SET allow_create=true,allow_create_multiple=true,allow_update_multiple=false WHERE table_id=$1`, table)
	post("admin", 404, alias("UB-A", `"title":"upsert-bulk-a"`))
	_, raw := request("GET", base+"$metadata", "admin", "", 200, nil)
	if strings.Contains(raw, `Action Name="UpsertMultiple"`) {
		t.Fatal("upsert advertised without both capabilities")
	}
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=true WHERE table_id=$1`, table)
	_, raw = request("GET", base+"$metadata", "admin", "", 200, nil)
	if strings.Count(raw, `Action Name="UpsertMultiple" IsBound="true"`) != 1 {
		t.Fatal("missing action")
	}
	query := base + "sdkmessagefilters?" + url.Values{"$filter": {"sdkmessageid/name eq @message and primaryobjecttypecode eq @table"}, "@message": {"'UpsertMultiple'"}, "@table": {"'" + logical + "'"}, "$count": {"true"}}.Encode()
	_, raw = request("GET", query, "admin", "", 200, nil)
	if !strings.Contains(raw, `"@odata.count":0`) {
		t.Fatalf("UpsertMultiple must be inferred, not a filter row: %s", raw)
	}
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name IN ('title','code','quantity','note')`, table)
	exec(`INSERT INTO record_data.bulk_fixture_rows(bulk_id,title,code,quantity) VALUES($1,'upsert-bulk-existing','UB-A',1)`, existing)
	post("reader", 403, alias("UB-A", `"quantity":2`))
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','global')`, role, set)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, set)
	post("reader", 403, alias("UB-C", `"title":"upsert-bulk-c"`))
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','global')`, role, set)
	post("reader", 204, alias("UB-A", `"quantity":2`), alias("UB-B", `"title":"upsert-bulk-b","quantity":3`), guidTarget(newID, `"title":"upsert-bulk-guid","quantity":4`))
	state := func() string {
		t.Helper()
		var s string
		if err := db.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(r) ORDER BY bulk_id)::text FROM record_data.bulk_fixture_rows r WHERE title LIKE 'upsert-bulk-%'`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.bulk_fixture_rows WHERE (bulk_id=$1 AND quantity=2 AND code='UB-A') OR (code='UB-B' AND quantity=3) OR (bulk_id=$2 AND quantity=4)`, existing, newID).Scan(&count); err != nil || count != 3 {
		t.Fatalf("bulk branches %d %v", count, err)
	}
	before := state()
	// A migration-owned trigger could indirectly rename another target.
	// Reject this alias action before any DML rather than silently insert.
	exec(`CREATE FUNCTION record_data.bulk_rename_address() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.code='UB-Z'; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER bulk_rename_address BEFORE UPDATE ON record_data.bulk_fixture_rows FOR EACH ROW EXECUTE FUNCTION record_data.bulk_rename_address()`)
	post("reader", 400, guidTarget(existing, `"quantity":6`), alias("UB-A", `"quantity":7`))
	if state() != before {
		t.Fatal("indirect alias mutation occurred")
	}
	exec(`DROP TRIGGER bulk_rename_address ON record_data.bulk_fixture_rows`)
	exec(`DROP FUNCTION record_data.bulk_rename_address()`)

	good := alias("UB-A", `"quantity":6`)
	newAlias := alias("UB-C", `"title":"upsert-bulk-c","quantity":5`)
	post("reader", 400, good, alias("UB-A", `"quantity":7`))
	post("reader", 400, newAlias, newAlias)
	post("reader", 400, guidTarget(existing, `"quantity":6`), guidTarget(strings.ToUpper(existing), `"quantity":7`))
	post("reader", 400, good, guidTarget(existing, `"quantity":7`))
	post("reader", 400, guidTarget(existing, `"quantity":7`), good)
	post("reader", 400, guidTarget(existing, `"code":"UB-Z"`), good)
	post("reader", 400, good, alias("UB-B", `"code":"UB-Z","quantity":7`))
	post("reader", 403, good, alias("UB-B", `"note":"denied"`))
	post("reader", 400, good, alias("UB-B", `"quantity":"bad"`))
	post("reader", 400, good, alias("UB-B", `"bulk_parent":null`))
	post("reader", 400, target(`"@odata.id":"`+set+`(code='UB-A')","bulk_id":"`+existing+`","quantity":7`))
	for _, invalid := range []string{
		target(`"@odata.id":"other(code='UB-A')","quantity":7`),
		target(`"@odata.id":"http://example.invalid/` + set + `(code='UB-A')","quantity":7`),
		target(`"@odata.id":"` + set + `(code='UB-A')?x=y","quantity":7`),
		target(`"@odata.id":"` + set + `(code='UB-A')","@odata.id":"` + set + `(code='UB-B')","quantity":7`),
		target(`"@odata.id":"$1","quantity":7`),
	} {
		post("reader", 400, invalid)
	}
	if state() != before {
		t.Fatal("denial, duplicate or malformed target changed persisted rows")
	}
	request("POST", path, "reader", bulkBody(good), 501, http.Header{"If-Match": {"*"}})
	// Bulk action is a single non-identity result in both multipart profiles.
	op := changePost(path, bulkBody(good, newAlias))
	bad := changePost(path, bulkBody(alias("UB-B", `"note":"denied"`)))
	media, wire := changesetBody(t, op, bad)
	h, raw := request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	ok, parts := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(parts) != 1 || parts[0].status != 403 || state() != before {
		t.Fatalf("upsert group rollback %+v", parts)
	}
	media, wire = batchBody(t, op, bad)
	h, raw = request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	independent := readBatchResults(t, 200, h, strings.NewReader(raw))
	if len(independent) != 2 || independent[0].status != 204 || independent[0].header.Get("OData-EntityId") != "" || independent[1].status != 403 || state() == before {
		t.Fatalf("independent upsert %+v", independent)
	}
	media, wire = changesetBody(t, changePost(path, bulkBody(alias("UB-A", `"quantity":8`))), changePost(path, bulkBody(alias("UB-C", `"quantity":9`))))
	h, raw = request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	ok, parts = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(parts) != 2 || parts[0].status != 204 || parts[1].status != 204 {
		t.Fatalf("upsert commit %+v", parts)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.bulk_fixture_rows WHERE (code='UB-A' AND quantity=8) OR (code='UB-C' AND quantity=9)`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("batch branches %d %v", count, err)
	}
	// Scale regression: 100 distinct alternate addresses, initial create
	// followed by replay as updates, no duplicate rows.
	many := make([]string, 100)
	for i := range many {
		many[i] = alias(fmt.Sprintf("UB-scale-%03d", i), fmt.Sprintf(`"title":"upsert-bulk-scale-%03d","quantity":10`, i))
	}
	post("reader", 204, many...)
	for i := range many {
		many[i] = alias(fmt.Sprintf("UB-scale-%03d", i), `"quantity":11`)
	}
	post("reader", 204, many...)
	if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.bulk_fixture_rows WHERE code LIKE 'UB-scale-%' AND quantity=11`).Scan(&count); err != nil || count != 100 {
		t.Fatalf("bulk replay %d %v", count, err)
	}

}

func testOwnedBulkUpsert(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE catalog_record_routes SET allow_create_multiple=true,allow_update_multiple=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_create_multiple=false,allow_update_multiple=false WHERE table_id=$1`, f.childTable)
	var logical string
	if err := db.QueryRow(ctx, `SELECT logical_name FROM catalog_tables WHERE id=$1`, f.childTable).Scan(&logical); err != nil {
		t.Fatal(err)
	}
	path := base + f.childSet + "/" + upsertMultipleAction
	own := bulkTarget(logical, "id", f.id(71), `"rank_code":10`)
	hidden := bulkTarget(logical, "id", f.id(72), `"rank_code":11`)
	created := bulkTarget(logical, "id", f.id(73), `"title":"upsert-bulk-owned","rank_code":12`)
	// At this point caller owns 71 and cannot write 72, 73 is absent.
	request("POST", path, "reader", bulkBody(own, created, hidden), 404, nil)
	var rank int
	if err := db.QueryRow(ctx, `SELECT rank_code FROM record_data.owned_read_rows WHERE id=$1`, f.id(71)).Scan(&rank); err != nil || rank != 9 {
		t.Fatalf("owned upsert prefix changed %d %v", rank, err)
	}
	request("GET", base+f.childSet+"("+f.id(73)+")", "admin", "", 404, nil)
	request("POST", path, "reader", bulkBody(own, created), 204, nil)
	defer exec(`DELETE FROM record_data.owned_read_rows WHERE id=$1`, f.id(73))
	var owner string
	if err := db.QueryRow(ctx, `SELECT _ldv_owner_id::text,rank_code FROM record_data.owned_read_rows WHERE id=$1`, f.id(73)).Scan(&owner, &rank); err != nil || owner != readerID || rank != 12 {
		t.Fatalf("owned upsert created %s %d %v", owner, rank, err)
	}
	exec(`UPDATE record_data.owned_read_rows SET rank_code=9 WHERE id=$1`, f.id(71))
}
