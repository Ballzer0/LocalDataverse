package api

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedLookupWrites(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const attr = "df27e30a-25f0-4cb9-b264-d38aad7e5235"
	const rel = "df27e30a-25f0-4cb9-b264-d38aad7e5236"
	left, right := f.id(96), f.id(95)
	third := f.id(98)
	c := base + f.childSet + "(" + third + ")"
	a, b := base+f.childSet+"("+left+")", base+f.childSet+"("+right+")"
	ref := a + "/ownedLink/$ref"
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN link_target uuid REFERENCES record_data.owned_read_rows(id)`)
	exec(`INSERT INTO record_data.owned_read_rows(id,title,_ldv_owner_id,_ldv_business_unit) SELECT $1,'lookup-third',$2,business_unit FROM principals WHERE id=$2`, third, readerID)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES($1,$2,'link_target','LinkTarget','Lookup')`, attr, f.childTable)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, attr, f.childTable)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reference_write,allow_owned_forward_read) VALUES($1,'OwnedLink',$2,$3,'linkedRows','ownedLink',true,true,true)`, rel, attr, f.childTable)
	defer func() {
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE id=$1`, rel)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1`, attr)
		exec(`DELETE FROM catalog_attributes WHERE id=$1`, attr)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN link_target`)
		exec(`DELETE FROM record_data.owned_read_rows WHERE id=$1`, third)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='link_target'`, f.directRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation IN ('append','appendto')`, f.directRole, f.childSet)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND NOT grantee_is_team`, f.childTable, right, readerID)
	}()
	body := func(target string) string { return `{"@odata.id":"` + f.origin + target + `"}` }
	bind := func(target string) string { return `{"ownedLink@odata.bind":"` + f.origin + target + `"}` }
	put := func(who, target string, status int) { t.Helper(); request("PUT", ref, who, body(target), status, nil) }
	patch := func(who, target string, status int, version string) {
		t.Helper()
		request("PATCH", a, who, bind(target), status, http.Header{"If-Match": {version}})
	}
	check := func(want string) {
		t.Helper()
		var got *string
		if err := db.QueryRow(ctx, `SELECT link_target::text FROM record_data.owned_read_rows WHERE id=$1`, left).Scan(&got); err != nil || (want == "" && got != nil) || (want != "" && (got == nil || *got != want)) {
			t.Fatalf("lookup target %v want %s: %v", got, want, err)
		}
	}
	put("admin", b, 400) // default disabled
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_write=true WHERE id=$1`, rel)
	if _, err := db.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=false WHERE id=$1`, rel); err == nil {
		t.Fatal("invalid flag accepted")
	}
	put("reader-no-groups", b, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'append','basic'),($1,$2,'appendto','global')`, f.directRole, f.childSet)
	put("reader-no-groups", b, 404)
	request("POST", base+grantAccessAction, "admin", strings.Replace(grantBody("owned_read_row", "id", right, readerID), "ReadAccess", "ReadAccess, WriteAccess", 1), 204, nil)
	put("reader-no-groups", b, 404) // shared scalar Write not enough for target
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, f.childSet)
	put("reader-no-groups", b, 404)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, f.childSet)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE id=$1`, attr)
	put("reader-no-groups", b, 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'link_target','read')`, f.directRole, f.childSet)
	put("reader-no-groups", b, 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'link_target','write')`, f.directRole, f.childSet)
	// Extra FK, unique index, and unknown update trigger cannot turn
	// this lookup into another record-existence or mutation oracle.
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT link_other_fk FOREIGN KEY(link_target) REFERENCES record_data.other_owned_read_rows(id) NOT VALID`)
	put("admin", b, 500)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT link_other_fk`)
	exec(`CREATE UNIQUE INDEX link_unique ON record_data.owned_read_rows(link_target)`)
	put("admin", b, 500)
	exec(`DROP INDEX record_data.link_unique`)
	exec(`CREATE TRIGGER unsafe_link BEFORE UPDATE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	put("admin", b, 500)
	exec(`DROP TRIGGER unsafe_link ON record_data.owned_read_rows`)
	check("")
	h, _ := request("GET", a, "admin", "", 200, nil)
	targetBefore, _ := request("GET", b, "admin", "", 200, nil)
	// First member binds; second attempts a different existing parent,
	// so the first FK assignment and version must roll back.
	first := "PATCH " + a + " HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n" + bind(b)
	second := "PATCH " + a + " HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n" + bind(a)
	media, wire := changesetBody(t, first, second)
	bh, raw := request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("lookup rollback %+v", results)
	}
	check("")
	h0, _ := request("GET", a, "admin", "", 200, nil)
	if h.Get("ETag") == "" || h0.Get("ETag") != h.Get("ETag") {
		t.Fatal("failed bind changed source ETag")
	}
	patch("reader-no-groups", b, 204, h.Get("ETag"))
	check(right)
	request("GET", a+"/ownedLink", "reader-no-groups", "", 200, nil)
	patch("reader-no-groups", b, 412, h.Get("ETag"))
	put("reader-no-groups", b, 204)
	put("reader-no-groups", a, 404) // replacement not supported
	request("DELETE", ref, "reader-no-groups", "", 400, nil)
	request("PATCH", a, "reader-no-groups", `{"ownedLink@odata.bind":null}`, 400, http.Header{"If-Match": {"*"}})
	request("PATCH", a, "reader-no-groups", bind(b), 400, nil) // no upsert
	request("PATCH", a, "reader-no-groups", strings.TrimSuffix(bind(b), "}")+`,"rank_code":8}`, 400, http.Header{"If-Match": {"*"}})
	request("PUT", base+f.childSet+"(title='http-grant-owned')/ownedLink/$ref", "admin", body(b), 400, nil)
	put("admin", base+f.childSet+"(title='http-grant-share')", 400)
	check(right)
	targetAfter, _ := request("GET", b, "admin", "", 200, nil)
	if targetBefore.Get("ETag") == "" || targetAfter.Get("ETag") != targetBefore.Get("ETag") {
		t.Fatal("bind modified target version")
	}
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", right, readerID, "systemuser", "systemuserid"), 204, nil)
	put("reader-no-groups", b, 404)
	check(right)
	// Replacement and clear require a distinct migration opt-in.
	request("PATCH", a, "admin", `{"ownedLink":null}`, 400, http.Header{"If-Match": {"*"}})
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_replace=true WHERE id=$1`, rel)
	if _, err := db.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_owned_forward_write=false WHERE id=$1`, rel); err == nil {
		t.Fatal("replace enabled without write")
	}
	// The new target is accessible, but an inaccessible old parent
	// cannot be detached. A clear and bare-null PATCH have identical gates.
	put("reader-no-groups", c, 404)
	request("DELETE", ref, "reader-no-groups", "", 404, nil)
	request("PATCH", a, "reader-no-groups", `{"ownedLink":null}`, 404, http.Header{"If-Match": {"*"}})
	check(right)
	request("POST", base+grantAccessAction, "admin", strings.Replace(grantBody("owned_read_row", "id", right, readerID), "ReadAccess", "ReadAccess, WriteAccess", 1), 204, nil)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	put("reader-no-groups", c, 404) // old parent scalar Write share is insufficient
	request("DELETE", ref, "reader-no-groups", "", 404, nil)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, f.childSet)
	put("reader-no-groups", c, 404) // old parent needs its own AppendTo
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, f.childSet)
	// A permitted old parent does not confer Read on a new target.
	put("reader-no-groups", base+f.childSet+"("+f.id(99)+")", 404)
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, adminID, third)
	put("reader-no-groups", c, 404)
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, readerID, third)
	check(right)
	before, _ := request("GET", a, "admin", "", 200, nil)
	thirdBefore, _ := request("GET", c, "admin", "", 200, nil)
	// First replacement rolls back with its ETag when a later member
	// requests a missing target. Include a clear in the same group.
	first = "PATCH " + a + " HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n" + bind(c)
	second = "PATCH " + a + " HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n" + bind(base+f.childSet+"("+f.id(99)+")")
	media, wire = changesetBody(t, first, changeDelete(ref), second)
	bh, raw = request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("replace rollback %+v", results)
	}
	check(right)
	after, _ := request("GET", a, "admin", "", 200, nil)
	if before.Get("ETag") == "" || after.Get("ETag") != before.Get("ETag") {
		t.Fatal("failed replace changed ETag")
	}
	patch("reader-no-groups", c, 204, before.Get("ETag"))
	check(third)
	patch("reader-no-groups", b, 412, before.Get("ETag"))
	check(third)
	oldAfter, _ := request("GET", b, "admin", "", 200, nil)
	newAfter, _ := request("GET", c, "admin", "", 200, nil)
	if oldAfter.Get("ETag") != targetBefore.Get("ETag") || newAfter.Get("ETag") != thirdBefore.Get("ETag") {
		t.Fatal("replacement mutated an endpoint parent")
	}
	request("DELETE", ref, "reader-no-groups", "", 204, nil)
	check("")
	request("DELETE", ref, "reader-no-groups", "", 204, nil)
	put("reader-no-groups", c, 204)
	request("PATCH", a, "reader-no-groups", `{"ownedLink@odata.bind":null}`, 204, http.Header{"If-Match": {"*"}})
	check("")
	put("reader-no-groups", c, 204)
	request("PATCH", a, "reader-no-groups", `{"ownedLink":null}`, 204, http.Header{"If-Match": {"*"}})
	check("")
	// Field denial applies to all clearing forms even with a null FK.
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='link_target' AND operation='write'`, f.directRole, f.childSet)
	request("DELETE", ref, "reader-no-groups", "", 403, nil)
	request("PATCH", a, "reader-no-groups", `{"ownedLink":null}`, 403, http.Header{"If-Match": {"*"}})
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'link_target','write')`, f.directRole, f.childSet)
	// A successful atomic group must resolve the binding produced by
	// previous members, not use the original source snapshot's value.
	second = "PATCH " + a + " HTTP/1.1\r\nContent-Type: application/json\r\nIf-Match: *\r\n\r\n" + bind(b)
	media, wire = changesetBody(t, first, changeDelete(ref), second)
	bh, raw = request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 3 {
		t.Fatalf("replace changeset %+v", results)
	}
	for _, r := range results {
		if r.status != 204 {
			t.Fatalf("replace member %+v", r)
		}
	}
	check(right)
	request("DELETE", ref, "reader-no-groups", "", 204, nil)
	check("")

	// The reverse path is separately enabled even after forward
	// reparent and clear are available on the same relationship.
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reverse_navigation=true,allow_owned_reverse_read=true,allow_reverse_reference_write=true WHERE id=$1`, rel)
	postReverse := func(who, parent, child string, status int) {
		t.Helper()
		request("POST", parent+"/linkedRows/$ref", who, body(child), status, nil)
	}
	delReverse := func(who, parent string, status int) {
		t.Helper()
		request("DELETE", parent+"/linkedRows("+left+")/$ref", who, "", status, nil)
	}
	postReverse("admin", b, a, 404)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_reverse_write=true WHERE id=$1`, rel)
	for _, flag := range []string{"allow_owned_reverse_read", "allow_reverse_reference_write", "allow_owned_forward_replace"} {
		// All identifiers here are fixed migration flags, not request input.
		if _, err := db.Exec(ctx, "UPDATE catalog_one_to_many_relationships SET "+flag+"=false WHERE id=$1", rel); err == nil {
			t.Fatalf("reverse missing prerequisite %s", flag)
		}
	}
	childBefore, _ := request("GET", a, "admin", "", 200, nil)
	parentBefore, _ := request("GET", b, "admin", "", 200, nil)
	postReverse("reader-no-groups", b, a, 204)
	check(right)
	childAfter, _ := request("GET", a, "admin", "", 200, nil)
	parentAfter, _ := request("GET", b, "admin", "", 200, nil)
	if childBefore.Get("ETag") == childAfter.Get("ETag") || parentBefore.Get("ETag") != parentAfter.Get("ETag") {
		t.Fatal("reverse association changed wrong version")
	}
	_, raw = request("GET", b+"/linkedRows/$count", "reader-no-groups", "", 200, nil)
	if raw != "1" {
		t.Fatalf("reverse related count %s", raw)
	}
	postReverse("reader-no-groups", b, a, 204)
	delReverse("reader-no-groups", c, 404) // never clear a child's different parent
	check(right)
	postReverse("reader-no-groups", c, b, 404) // shared child Read/Write not ordinary Append
	postReverse("admin", base+f.childSet+"(title='lookup-third')", a, 400)
	postReverse("admin", c, base+f.childSet+"(title='http-grant-owned')", 400)
	request("DELETE", b+"/linkedRows(title='http-grant-owned')/$ref", "admin", "", 400, nil)
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", right, readerID, "systemuser", "systemuserid"), 204, nil)
	delReverse("reader-no-groups", b, 404)
	postReverse("reader-no-groups", c, a, 404) // inaccessible old parent
	check(right)
	request("POST", base+grantAccessAction, "admin", strings.Replace(grantBody("owned_read_row", "id", right, readerID), "ReadAccess", "ReadAccess, WriteAccess", 1), 204, nil)
	// Reparenting followed by a targeted removal at the previous
	// address must not accidentally clear the newly assigned FK.
	moveReverse := changePost(c+"/linkedRows/$ref", body(a))
	oldRemove := changeDelete(b + "/linkedRows(" + left + ")/$ref")
	newRemove := changeDelete(c + "/linkedRows(" + left + ")/$ref")
	before, _ = request("GET", a, "admin", "", 200, nil)
	media, wire = changesetBody(t, moveReverse, oldRemove)
	bh, raw = request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("reverse rollback %+v", results)
	}
	check(right)
	after, _ = request("GET", a, "admin", "", 200, nil)
	if before.Get("ETag") != after.Get("ETag") {
		t.Fatal("wrong-parent rollback changed ETag")
	}
	media, wire = changesetBody(t, moveReverse, newRemove)
	bh, raw = request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 2 || results[0].status != 204 || results[1].status != 204 {
		t.Fatalf("reverse commit %+v", results)
	}
	check("")
	delReverse("reader-no-groups", b, 404)
	postReverse("reader-no-groups", c, a, 204)
	request("DELETE", c+"/linkedRows/$ref?$id="+url.QueryEscape(f.origin+a), "reader-no-groups", "", 204, nil)
	check("")
	// Reverse field security shares the forward lookup grants.
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='link_target' AND operation='write'`, f.directRole, f.childSet)
	postReverse("reader-no-groups", c, a, 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'link_target','write')`, f.directRole, f.childSet)
	// Independent multipart uses the same exact mutation executor.
	media, wire = batchBody(t, changePost(c+"/linkedRows/$ref", body(a)))
	bh, raw = request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	parts := readBatchResults(t, 200, bh, strings.NewReader(raw))
	if len(parts) != 1 || parts[0].status != 204 {
		t.Fatalf("reverse independent %+v", parts)
	}
	check(third)
	delReverse("reader-no-groups", c, 204)
	check("")
	// Even a lowercase, fully enabled owned navigation property must
	// not be reinterpreted as a clear by the scalar-only bulk action.
	postReverse("reader-no-groups", c, a, 204)
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='ownedlink' WHERE id=$1`, rel)
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=true WHERE table_id=$1`, f.childTable)
	request("POST", base+f.childSet+"/"+updateMultipleAction, "admin", bulkBody(bulkTarget("owned_read_row", "id", left, `"ownedlink":null`)), 400, nil)
	check(third)
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=false WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='ownedLink' WHERE id=$1`, rel)
	delReverse("reader-no-groups", c, 204)
	check("")

	testOwnedOrgLookup(t, ctx, db, request, base, f, left)
}

// The target needs global rights for organization ownership, not basic.
func testOwnedOrgLookup(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture, sourceID string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const table = "df27e30a-25f0-4cb9-b264-d38aad7e5237"
	const attr = "df27e30a-25f0-4cb9-b264-d38aad7e5238"
	const rel = "df27e30a-25f0-4cb9-b264-d38aad7e5239"
	const target = "df27e30a-25f0-4cb9-b264-d38aad7e5240"
	const set = "org_lookup_targets"
	exec(`CREATE TABLE record_data.org_lookup_targets(id uuid PRIMARY KEY,title text)`)
	exec(`INSERT INTO record_data.org_lookup_targets VALUES($1,'organization target')`, target)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,logical_collection_name,primary_id,primary_name,ownership) VALUES($1,'org_lookup_target','OrgLookupTarget',$2,$2,'id','title','OrganizationOwned')`, table, set)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id) VALUES(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true),(gen_random_uuid(),$1,'title','Title','String',false)`, table)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name) VALUES($1,$2)`, table, set)
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN org_link uuid REFERENCES record_data.org_lookup_targets(id)`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES($1,$2,'org_link','OrgLink','Lookup')`, attr, f.childTable)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, attr, table)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reference_write,allow_owned_forward_read,allow_owned_forward_write) VALUES($1,'OwnedOrgLink',$2,$3,'orgLinkedRows','orgLink',true,true,true,true)`, rel, attr, table)
	defer func() {
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE id=$1`, rel)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1`, attr)
		exec(`DELETE FROM catalog_attributes WHERE id=$1`, attr)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN org_link`)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.org_lookup_targets`)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.directRole, set)
	}()
	path := base + f.childSet + "(" + sourceID + ")/orgLink"
	body := `{"@odata.id":"` + f.origin + base + set + "(" + target + ")" + `"}`
	put := func(status int) { t.Helper(); request("PUT", path+"/$ref", "reader-no-groups", body, status, nil) }
	put(403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','global'),($1,$2,'write','global'),($1,$2,'appendto','basic')`, f.directRole, set)
	put(403)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, set)
	put(204)
	var actual string
	if err := db.QueryRow(ctx, `SELECT org_link::text FROM record_data.owned_read_rows WHERE id=$1`, sourceID).Scan(&actual); err != nil || actual != target {
		t.Fatalf("mixed lookup %s %v", actual, err)
	}
	request("GET", path, "reader-no-groups", "", 200, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_replace=true WHERE id=$1`, rel)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, set)
	request("DELETE", path+"/$ref", "reader-no-groups", "", 403, nil)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, set)
	request("DELETE", path+"/$ref", "reader-no-groups", "", 204, nil)
	var cleared *string
	if err := db.QueryRow(ctx, `SELECT org_link::text FROM record_data.owned_read_rows WHERE id=$1`, sourceID).Scan(&cleared); err != nil || cleared != nil {
		t.Fatalf("mixed clear %v %v", cleared, err)
	}
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reverse_navigation=true,allow_owned_reverse_read=true,allow_reverse_reference_write=true WHERE id=$1`, rel)
	collection := base + set + "(" + target + ")/orgLinkedRows"
	child := base + f.childSet + "(" + sourceID + ")"
	bind := `{"@odata.id":"` + f.origin + child + `"}`
	request("POST", collection+"/$ref", "admin", bind, 404, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_reverse_write=true WHERE id=$1`, rel)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, set)
	request("POST", collection+"/$ref", "reader-no-groups", bind, 403, nil)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, set)
	request("POST", collection+"/$ref", "reader-no-groups", bind, 204, nil)
	if err := db.QueryRow(ctx, `SELECT org_link::text FROM record_data.owned_read_rows WHERE id=$1`, sourceID).Scan(&actual); err != nil || actual != target {
		t.Fatalf("mixed reverse %s %v", actual, err)
	}
	request("DELETE", collection+"("+sourceID+")/$ref", "reader-no-groups", "", 204, nil)
	if err := db.QueryRow(ctx, `SELECT org_link::text FROM record_data.owned_read_rows WHERE id=$1`, sourceID).Scan(&cleared); err != nil || cleared != nil {
		t.Fatalf("mixed reverse clear %v %v", cleared, err)
	}
	// An operator cannot turn the opposite mixed orientation into an
	// unscoped legacy child update merely by setting the metadata flags.
	const oppositeAttr = "df27e30a-25f0-4cb9-b264-d38aad7e5241"
	const oppositeRel = "df27e30a-25f0-4cb9-b264-d38aad7e5242"
	exec(`ALTER TABLE record_data.org_lookup_targets ADD COLUMN owned_back uuid REFERENCES record_data.owned_read_rows(id)`)
	exec(`UPDATE catalog_record_routes SET allow_update=true WHERE table_id=$1`, table)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES($1,$2,'owned_back','OwnedBack','Lookup')`, oppositeAttr, table)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, oppositeAttr, f.childTable)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reference_write,allow_owned_forward_read,allow_owned_forward_write,allow_owned_forward_replace,allow_reverse_navigation,allow_owned_reverse_read,allow_reverse_reference_write,allow_owned_reverse_write) VALUES($1,'OppositeOwnedLink',$2,$3,'oppositeChildren','ownedBack',true,true,true,true,true,true,true,true,true)`, oppositeRel, oppositeAttr, f.childTable)
	defer func() {
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE id=$1`, oppositeRel)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1`, oppositeAttr)
		exec(`DELETE FROM catalog_attributes WHERE id=$1`, oppositeAttr)
	}()
	org := base + set + "(" + target + ")"
	request("POST", child+"/oppositeChildren/$ref", "admin", `{"@odata.id":"`+f.origin+org+`"}`, 404, nil)
	request("DELETE", child+"/oppositeChildren("+target+")/$ref", "admin", "", 404, nil)
	if err := db.QueryRow(ctx, `SELECT owned_back::text FROM record_data.org_lookup_targets WHERE id=$1`, target).Scan(&cleared); err != nil || cleared != nil {
		t.Fatalf("unsupported reverse mutated org child %v %v", cleared, err)
	}
}
