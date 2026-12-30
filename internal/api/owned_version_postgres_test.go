package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedVersions(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	decode := func(raw string) map[string]any {
		t.Helper()
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	path := base + f.childSet
	key := func(n int) string { return path + "(" + f.id(n) + ")" }
	alt := func(title string) string { return path + "(title='" + title + "')" }
	metadata := base + "EntityDefinitions(LogicalName='owned_read_row')?$select=IsOptimisticConcurrencyEnabled"
	capable := func(want bool) {
		t.Helper()
		_, raw := request("GET", metadata, "admin", "", 200, nil)
		if decode(raw)["IsOptimisticConcurrencyEnabled"] != want {
			t.Fatalf("owned concurrency metadata %s", raw)
		}
	}
	advertised := func(want bool) {
		t.Helper()
		_, raw := request("GET", base+"$metadata", "admin", "", 200, nil)
		if strings.Contains(raw, `<EntitySet Name="owned_read_rows"`) != want {
			t.Fatalf("owned CSDL advertised=%v want=%v", !want, want)
		}
	}
	tag := func(address, who string) string {
		t.Helper()
		h, raw := request("GET", address+"?$select=title", who, "", 200, nil)
		got := h.Get("ETag")
		if !weakVersion.MatchString(got) || decode(raw)["@odata.etag"] != got || strings.Contains(raw, "_ldv_version") {
			t.Fatalf("owned token %v %s", h, raw)
		}
		return got
	}
	condition := func(v string) http.Header { return http.Header{"If-Match": {v}} }
	cache := func(v string) http.Header { return http.Header{"If-None-Match": {v}} }
	patch := func(address, who, body, v string, code int) {
		t.Helper()
		request("PATCH", address, who, body, code, condition(v))
	}
	del := func(address, who, v string, code int) {
		t.Helper()
		request("DELETE", address, who, "", code, condition(v))
	}
	capable(false)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_owned_version=true WHERE table_id=$1`, f.parentTable); err == nil {
		t.Fatal("version enabled without owned lifecycle")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_version=true,allow_owned_create=true,allow_owned_update=true,allow_owned_delete=true WHERE table_id=$1`, f.childTable)
	defer func() {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation IN ('create','write','delete')`, f.directRole, f.childSet)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
		exec(`UPDATE catalog_record_routes SET allow_owned_version=false,allow_owned_create=false,allow_owned_update=false,allow_owned_delete=false WHERE table_id=$1`, f.childTable)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM record_data.owned_read_rows WHERE id IN ($1,$2,$3)`, f.id(81), f.id(82), f.id(83))
		exec(`DROP TRIGGER IF EXISTS ldv_version ON record_data.owned_read_rows`)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN IF EXISTS _ldv_version`)
	}()
	capable(false)
	advertised(false)
	request("GET", key(1), "admin", "", 500, nil)
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	capable(false) // normal trigger is insufficient for tracked owned routes
	request("GET", key(1), "admin", "", 500, nil)
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_version`)
	capable(true)
	advertised(true)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('title','private_note','rank_code')`, f.childTable)
	for _, op := range []string{"create", "write", "delete"} {
		exec(`INSERT INTO role_grants VALUES($1,$2,$3,'basic')`, f.directRole, f.childSet, op)
	}
	for _, n := range []int{81, 82, 83} {
		who, title := "reader", "version-own"
		if n == 82 {
			who, title = "admin", "version-hidden"
		}
		if n == 83 {
			title = "version-delete"
		}
		request("PATCH", key(n), who, `{"title":"`+title+`"}`, 204, http.Header{"If-None-Match": {"*"}})
	}
	old := tag(key(81), "reader")
	hidden := tag(key(82), "admin")
	h, raw := request("GET", key(81)+"?$select=title", "reader", "", 304, cache(old))
	if h.Get("ETag") != old || raw != "" {
		t.Fatal("conditional owned GET not empty")
	}
	request("GET", key(81)+"?$select=title,private_note", "reader", "", 200, cache(old))
	request("GET", key(82)+"?$select=title", "reader", "", 404, cache(hidden))
	request("GET", path+"?$select=title&$top=1", "reader", "", 200, nil)
	patch(key(82), "reader", `{"rank_code":8}`, hidden, 404)
	patch(key(82), "reader", `{"rank_code":8}`, old, 404)
	del(key(82), "reader", hidden, 404)
	del(key(82), "reader", old, 404)
	patch(alt("version-hidden"), "reader", `{"rank_code":8}`, hidden, 404)
	del(alt("version-hidden"), "reader", hidden, 404)
	patch(key(81), "reader", `{"private_note":"denied"}`, old, 403)
	patch(key(81), "reader", `{"rank_code":8}`, hidden, 412)
	patch(key(81), "reader", `{"rank_code":8}`, old, 204)
	current := tag(key(81), "reader")
	if current == old {
		t.Fatal("version failed to rotate")
	}
	request("GET", key(81)+"?$select=title", "reader", "", 200, cache(old))
	patch(alt("version-own"), "reader", `{"rank_code":9}`, old, 412)
	patch(alt("version-own"), "reader", `{"rank_code":9}`, current, 204)
	newTag := tag(key(81), "reader")
	if newTag == current {
		t.Fatal("alternate version failed to rotate")
	}
	request("PUT", alt("version-own")+"/rank_code", "reader", `{"value":10}`, 204, condition(newTag))
	propertyTag := tag(key(81), "reader")
	if propertyTag == newTag {
		t.Fatal("property replacement did not rotate")
	}
	request("DELETE", alt("version-own")+"/rank_code", "reader", "", 412, condition(newTag))
	request("DELETE", alt("version-own")+"/rank_code", "reader", "", 204, condition(propertyTag))
	clearedTag := tag(key(81), "reader")
	if clearedTag == propertyTag {
		t.Fatal("property clear did not rotate")
	}
	request("GET", key(81)+"/rank_code", "reader", "", 204, nil)
	propertyTag = clearedTag
	// Read shares and global Write/Delete are independent; alternate
	// addressing requires the existing-row Read before token inspection.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation IN ('write','delete')`, f.directRole, f.childSet)
	patch(alt("version-hidden"), "reader", `{"rank_code":8}`, hidden, 404)
	del(alt("version-hidden"), "reader", hidden, 404)
	patch(key(82), "reader", `{"rank_code":8}`, old, 412)
	patch(key(82), "reader", `{"rank_code":8}`, hidden, 204)
	hidden = tag(key(82), "admin")
	request("GET", key(82)+"?$select=title", "reader", "", 404, cache(hidden))
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation IN ('write','delete')`, f.directRole, f.childSet)
	// Exact condition failure in a later changeset must roll back the
	// prior update, including its rotated ETag.
	change := func(address, body, v string) string {
		return "PATCH " + address + " HTTP/1.1\r\nIf-Match: " + v + "\r\nContent-Type: application/json\r\n\r\n" + body
	}
	media, payload := changesetBody(t, change(key(81), `{"rank_code":11}`, propertyTag), change(alt("version-own"), `{"rank_code":12}`, propertyTag))
	h, raw = request("POST", base+"$batch", "reader", payload, 200, http.Header{"Content-Type": {media}})
	ok, res := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(res) != 1 || res[0].status != 412 || res[0].id != "2" || tag(key(81), "reader") != propertyTag {
		t.Fatalf("owned version rollback %+v", res)
	}
	// Both upsert branches keep the normal version trigger and creation
	// generates independent tokens and tracked identities.
	request("PATCH", key(81), "reader", `{"rank_code":12}`, 204, nil)
	if tag(key(81), "reader") == propertyTag {
		t.Fatal("upsert version unchanged")
	}
	removeTag := tag(key(83), "reader")
	del(alt("version-delete"), "reader", old, 412)
	del(alt("version-delete"), "reader", removeTag, 204)
	request("GET", key(83), "admin", "", 404, nil)
	// Disabling the exact trigger, even if another table has a valid
	// version configuration, invalidates the route and its metadata.
	exec(`ALTER TABLE record_data.owned_read_rows DISABLE TRIGGER ldv_version`)
	capable(false)
	advertised(false)
	request("GET", key(81), "admin", "", 500, nil)
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_version`)
	capable(true)
	advertised(true)
}
