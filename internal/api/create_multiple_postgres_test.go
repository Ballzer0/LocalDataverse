package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func createdBulkIDs(t *testing.T, raw string, n int) []string {
	t.Helper()
	var result struct {
		Context string   `json:"@odata.context"`
		IDs     []string `json:"Ids"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Context != "$metadata#Microsoft.Dynamics.CRM.CreateMultipleResponse" || !validBulkIDs(result.IDs, n) {
		t.Fatalf("bulk response %s %v", raw, err)
	}
	seen := map[string]bool{}
	for _, id := range result.IDs {
		if seen[id] {
			t.Fatal("duplicate returned ID")
		}
		seen[id] = true
	}
	return result.IDs
}

func testCreateMultipleHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, role, table, logical, set string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := base + set + "/" + createMultipleAction
	target := func(fields string) string {
		return fmt.Sprintf(`{"@odata.type":"Microsoft.Dynamics.CRM.%s",%s}`, logical, fields)
	}
	post := func(who string, status int, targets ...string) []string {
		t.Helper()
		h, raw := request("POST", path, who, bulkBody(targets...), status, http.Header{"If-None-Match": {"null"}})
		if status == 200 {
			if h.Get("OData-EntityId") != "" {
				t.Fatal("bulk response has singleton identity")
			}
			return createdBulkIDs(t, raw, len(targets))
		}
		if strings.Contains(raw, `"Ids"`) {
			t.Fatal("failed bulk exposed identities")
		}
		return nil
	}
	count := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.bulk_fixture_rows WHERE title LIKE 'create-%'`).Scan(&n); err != nil || n != want {
			t.Fatalf("bulk row count %d want %d: %v", n, want, err)
		}
	}
	defer func() {
		exec(`DELETE FROM record_data.bulk_fixture_rows WHERE title LIKE 'create-%'`)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND (entity=$2 AND operation='create' OR entity IN ('sdkmessages','sdkmessagefilters'))`, role, set)
		exec(`UPDATE catalog_record_routes SET allow_create_multiple=false,allow_create=false WHERE table_id=$1`, table)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1`, table)
	}()
	post("admin", 404, target(`"title":"create-disabled"`))
	exec(`UPDATE catalog_record_routes SET allow_create=true WHERE table_id=$1`, table)
	post("admin", 404, target(`"title":"create-disabled"`))
	exec(`UPDATE catalog_record_routes SET allow_create_multiple=true WHERE table_id=$1`, table)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_create=false WHERE table_id=$1`, table); err == nil {
		t.Fatal("bulk without create")
	}
	_, raw := request("GET", base+"$metadata", "admin", "", 200, nil)
	if strings.Count(raw, `Action Name="CreateMultiple"`) != 1 || !strings.Contains(raw, `Name="Ids" Type="Collection(Edm.Guid)"`) {
		t.Fatal("create CSDL missing")
	}
	post("admin", 400, target(`"title":"create-disabled-field"`))
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name IN ('title','code','note','quantity')`, table)
	post("reader", 403, target(`"title":"create-denied"`))
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','global'),($1,'sdkmessages','read','global'),($1,'sdkmessagefilters','read','global')`, role, set)
	query := base + "sdkmessagefilters?" + url.Values{"$filter": {"sdkmessageid/name eq @message and primaryobjecttypecode eq @table"}, "@message": {"'CreateMultiple'"}, "@table": {"'" + logical + "'"}, "$expand": {"sdkmessageid($select=name)"}, "$count": {"true"}}.Encode()
	_, raw = request("GET", query, "reader", "", 200, nil)
	if !strings.Contains(raw, `"@odata.count":1`) || !strings.Contains(raw, `"name":"CreateMultiple"`) {
		t.Fatalf("create capability %s", raw)
	}
	const explicit = "a79fedc2-3d45-41b2-a600-256642000100"
	ids := post("reader", 200, target(`"title":"create-generated","quantity":17`), target(`"bulk_id":"`+explicit+`","title":"create-explicit","quantity":19`))
	if ids[1] != explicit {
		t.Fatal("explicit ID order")
	}
	for i, id := range ids {
		var q int
		if err := db.QueryRow(ctx, `SELECT quantity FROM record_data.bulk_fixture_rows WHERE bulk_id=$1`, id).Scan(&q); err != nil || q != 17+i*2 {
			t.Fatalf("ordered record %d %v", q, err)
		}
	}
	count(2)
	good := target(`"title":"create-prefix"`)
	post("reader", 403, good, target(`"title":"create-secret","note":"denied"`))
	post("reader", 400, good, target(`"title":"create-invalid","quantity":"bad"`))
	post("reader", 400, good, target(`"title":"create-invalid","bulk_parent":null`))
	post("reader", 400, good, `{"@odata.type":"Microsoft.Dynamics.CRM.wrong","title":"create-wrong"}`)
	post("reader", 409, good, target(`"bulk_id":"`+explicit+`","title":"create-conflict"`))
	count(2)
	request("POST", path, "reader", bulkBody(good), 501, http.Header{"If-Match": {"*"}})
	// A large response must reserve enough wire bytes before mutations.
	many := make([]string, 120)
	for i := range many {
		many[i] = target(fmt.Sprintf(`"title":"create-many-%d"`, i))
	}
	media, wire := changesetBody(t, changePost(path, bulkBody(many...)), changePost(path, bulkBody(target(`"bulk_id":"`+explicit+`","title":"create-conflict"`))))
	h, raw := request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	ok, parts := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(parts) != 1 || parts[0].status != 409 {
		t.Fatalf("bulk rollback %+v", parts)
	}
	count(2)
	media, wire = changesetBody(t, changePost(path, bulkBody(many...)), changePost(path, bulkBody(good)))
	h, raw = request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	ok, parts = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(parts) != 2 || parts[0].status != 200 || parts[1].status != 200 {
		t.Fatalf("bulk commit %+v", parts)
	}
	createdBulkIDs(t, parts[0].body, len(many))
	createdBulkIDs(t, parts[1].body, 1)
	count(123)
	media, wire = batchBody(t, changePost(path, bulkBody(many...)), changePost(path, bulkBody(target(`"bulk_id":"`+explicit+`","title":"create-conflict"`))))
	h, raw = request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	independent := readBatchResults(t, 200, h, strings.NewReader(raw))
	if len(independent) != 2 || independent[0].status != 200 || independent[1].status != 409 {
		t.Fatalf("independent create %+v", independent)
	}
	createdBulkIDs(t, independent[0].body, len(many))
	count(243)
}

func testOwnedCreateMultiple(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE catalog_record_routes SET allow_create_multiple=true WHERE table_id=$1`, f.childTable)
	defer exec(`UPDATE catalog_record_routes SET allow_create_multiple=false WHERE table_id=$1`, f.childTable)
	// Existing scalar create fixture has granted basic Create and Read.
	var logical string
	if err := db.QueryRow(ctx, `SELECT logical_name FROM catalog_tables WHERE id=$1`, f.childTable).Scan(&logical); err != nil {
		t.Fatal(err)
	}
	target := func(fields string) string {
		return fmt.Sprintf(`{"@odata.type":"Microsoft.Dynamics.CRM.%s",%s}`, logical, fields)
	}
	path := base + f.childSet + "/" + createMultipleAction
	good := target(`"title":"create-bulk-owned"`)
	request("POST", path, "reader", bulkBody(good, target(`"title":"create-bulk-denied","private_note":"denied"`)), 403, nil)
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.owned_read_rows WHERE title LIKE 'create-bulk-%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("owned prefix %d %v", n, err)
	}
	_, raw := request("POST", path, "reader", bulkBody(good, target(`"title":"create-bulk-owned-2"`)), 200, nil)
	for _, id := range createdBulkIDs(t, raw, 2) {
		var owner string
		var tracked bool
		if err := db.QueryRow(ctx, `SELECT r._ldv_owner_id::text,EXISTS(SELECT 1 FROM ldv_internal.custom_record_identities i WHERE i.table_id=$2 AND i.record_id=r.id) FROM record_data.owned_read_rows r WHERE r.id=$1`, id, f.childTable).Scan(&owner, &tracked); err != nil || owner != readerID || !tracked {
			t.Fatalf("owned identity %s %v %v", owner, tracked, err)
		}
	}
}
