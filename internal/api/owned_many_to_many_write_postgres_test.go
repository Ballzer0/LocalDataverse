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

// Run against the strict registered-team lifecycle fixture after the
// sharing actions have been enabled. Both endpoint keys are stable.
func testOwnedManyToManyWrites(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err == nil {
			t.Fatal("invalid owned N:N route accepted")
		}
	}
	const relationship = "df27e30a-25f0-4cb9-b264-d38aad7e5230"
	left, right := f.id(96), f.id(95)
	a, b := base+f.childSet+"("+left+")", base+f.childSet+"("+right+")"
	forward, reverse := a+"/ownedOutgoing", b+"/ownedIncoming"
	aa, bb := base+f.childSet+"(title='http-grant-owned')", base+f.childSet+"(rank_code=7,title='http-grant-share')"
	altForward, altReverse := aa+"/ownedOutgoing", bb+"/ownedIncoming"
	// Prior share tests intentionally changed rank_code. Fix the composite fixture.
	exec(`UPDATE record_data.owned_read_rows SET rank_code=7 WHERE id=$1`, right)

	exec(`CREATE TABLE record_data.owned_write_bridge(left_id uuid REFERENCES record_data.owned_read_rows(id),right_id uuid REFERENCES record_data.owned_read_rows(id),PRIMARY KEY(left_id,right_id))`)
	exec(`INSERT INTO catalog_many_to_many_relationships(id,schema_name,entity1_table_id,entity2_table_id,entity1_intersect_attribute,entity2_intersect_attribute,entity1_navigation,entity2_navigation,intersect_entity_name,allow_record_navigation,allow_owned_read,allow_reference_write) VALUES($1,'OwnedWriteBridge',$2,$2,'left_id','right_id','ownedOutgoing','ownedIncoming','owned_write_bridge',true,true,true)`, relationship, f.childTable)
	defer func() {
		exec(`DELETE FROM catalog_many_to_many_relationships WHERE id=$1`, relationship)
		exec(`DROP TABLE record_data.owned_write_bridge`)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation IN ('append','appendto')`, f.directRole, f.childSet)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND NOT grantee_is_team`, f.childTable, right, readerID)
	}()
	body := func(path string) string { return `{"@odata.id":"` + f.origin + path + `"}` }
	post := func(who, path, target string, status int) {
		t.Helper()
		request("POST", path+"/$ref", who, body(target), status, nil)
	}
	del := func(who, path, id string, status int) {
		t.Helper()
		request("DELETE", path+"("+id+")/$ref", who, "", status, nil)
	}
	count := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.owned_write_bridge`).Scan(&n); err != nil || n != want {
			t.Fatalf("edge count %d want %d %v", n, want, err)
		}
	}
	post("admin", forward, b, 404)
	exec(`UPDATE catalog_many_to_many_relationships SET allow_owned_reference_write=true WHERE id=$1`, relationship)
	reject(`UPDATE catalog_many_to_many_relationships SET allow_owned_read=false WHERE id=$1`, relationship)
	reject(`UPDATE catalog_many_to_many_relationships SET allow_reference_write=false WHERE id=$1`, relationship)
	post("reader-no-groups", forward, b, 403) // missing Append
	exec(`INSERT INTO role_grants VALUES($1,$2,'append','basic'),($1,$2,'appendto','basic')`, f.directRole, f.childSet)
	post("reader-no-groups", forward, b, 404) // missing target Read and ordinary Write/Append scope
	post("reader-no-groups", altForward, bb, 404)
	grant := func(mask string) {
		t.Helper()
		request("POST", base+grantAccessAction, "admin", strings.Replace(grantBody("owned_read_row", "id", right, readerID), "ReadAccess", mask, 1), 204, nil)
	}
	grant("ReadAccess, WriteAccess")
	post("reader-no-groups", forward, b, 404) // scalar Write share cannot authorize relationship
	post("reader-no-groups", altForward, bb, 404)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	post("reader-no-groups", forward, b, 404) // independent target Append basic
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='append'`, f.directRole, f.childSet)
	hBefore, _ := request("GET", a, "admin", "", 200, nil)
	tBefore, _ := request("GET", b, "admin", "", 200, nil)
	post("reader-no-groups", forward, b, 204)
	post("reader-no-groups", forward, b, 204)
	count(1)
	post("reader-no-groups", reverse, a, 404) // source AppendTo is independent
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, f.childSet)
	post("reader-no-groups", reverse, a, 204)
	count(1)
	_, raw := request("GET", forward+"/$count", "reader-no-groups", "", 200, nil)
	if raw != "1" {
		t.Fatalf("authorized edge count %s", raw)
	}
	// Single and composite scalar addresses share the scoped endpoint
	// locks; GUID/alias mixtures, reverse navigation and $id removal
	// must affect exactly the same pair, without updating either record.
	post("reader-no-groups", altForward, b, 204)
	post("reader-no-groups", forward, bb, 204)
	post("reader-no-groups", altReverse, aa, 204)
	count(1)
	request("DELETE", altForward+"/$ref?$id="+url.QueryEscape(f.origin+bb), "reader-no-groups", "", 204, nil)
	count(0)
	post("reader-no-groups", altForward, bb, 204)
	del("reader-no-groups", altReverse, "title='http-grant-owned'", 204)
	count(0)
	post("reader-no-groups", altForward, bb, 204)
	var exact int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.owned_write_bridge WHERE left_id=$1 AND right_id=$2`, left, right).Scan(&exact); err != nil || exact != 1 {
		t.Fatalf("wrong alternate edge %d %v", exact, err)
	}
	post("reader-no-groups", base+f.childSet+"(title='edge-missing')/ownedOutgoing", bb, 404)
	post("reader-no-groups", altForward, base+f.childSet+"(title='edge-missing')", 404)
	post("reader-no-groups", altForward, base+f.childSet+"(rank_code=7)", 400)
	post("reader-no-groups", altForward, base+f.childSet+"(rank_code=8,title='http-grant-share')", 404)
	post("admin", altForward, base+f.childSet+"(_parent_lookup_value="+f.id(4)+",title='own')", 400)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	post("reader-no-groups", altForward, b, 403)
	post("reader-no-groups", forward, bb, 403)
	post("admin", altForward, bb, 400)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_title_key`)
	post("admin", altForward, bb, 500)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_title_key UNIQUE(title)`)
	count(1)
	// Missing underlying source AppendTo must fail, not use another grant.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='appendto'`, f.directRole, f.childSet)
	del("reader-no-groups", forward, right, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'appendto','global')`, f.directRole, f.childSet)
	// No foreign-key existence probe on a third relation, or arbitrary
	// trigger effects, even for System Administrator.
	exec(`CREATE TABLE record_data.edge_other(id uuid PRIMARY KEY)`)
	exec(`ALTER TABLE record_data.owned_write_bridge ADD CONSTRAINT edge_extra_fk FOREIGN KEY(left_id) REFERENCES record_data.edge_other(id) NOT VALID`)
	del("admin", forward, right, 500)
	exec(`ALTER TABLE record_data.owned_write_bridge DROP CONSTRAINT edge_extra_fk`)
	exec(`DROP TABLE record_data.edge_other`)
	exec(`CREATE TRIGGER unsafe_edge BEFORE DELETE ON record_data.owned_write_bridge FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	del("admin", forward, right, 500)
	exec(`DROP TRIGGER unsafe_edge ON record_data.owned_write_bridge`)
	count(1)
	// First removal must roll back if later member targets missing row.
	media, wire := changesetBody(t, changeDelete(altForward+"(rank_code=7,title='http-grant-share')/$ref"), changePost(altForward+"/$ref", body(base+f.childSet+"(title='edge-missing')")))
	h, raw := request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("edge rollback %+v", results)
	}
	count(1)
	del("reader-no-groups", reverse, left, 204)
	del("reader-no-groups", forward, right, 404)
	count(0)
	media, wire = batchBody(t, changePost(altForward+"/$ref", body(bb)))
	h, raw = request("POST", base+"$batch", "reader-no-groups", wire, 200, http.Header{"Content-Type": {media}})
	parts := readBatchResults(t, 200, h, strings.NewReader(raw))
	if len(parts) != 1 || parts[0].status != 204 {
		t.Fatalf("edge multipart %+v", parts)
	}
	count(1)
	// Revoked target Read and an otherwise authorized source cannot
	// expose or modify the edge. Both endpoint ETags remain unchanged.
	request("POST", base+revokeAccessAction, "admin", revokeBody("owned_read_row", "id", right, readerID, "systemuser", "systemuserid"), 204, nil)
	del("reader-no-groups", forward, right, 404)
	post("reader-no-groups", forward, b, 404)
	post("reader-no-groups", altForward, bb, 404)
	del("reader-no-groups", altReverse, "title='http-grant-owned'", 404)
	count(1)
	hAfter, _ := request("GET", a, "admin", "", 200, nil)
	tAfter, _ := request("GET", b, "admin", "", 200, nil)
	if hBefore.Get("ETag") == "" || hBefore.Get("ETag") != hAfter.Get("ETag") || tBefore.Get("ETag") != tAfter.Get("ETag") {
		t.Fatal("edge mutation changed endpoint version")
	}
	del("admin", forward, right, 204)
	count(0)
}

func testMixedOwnedManyToManyWrites(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const orgTable = "df27e30a-25f0-4cb9-b264-d38aad7e5231"
	const rel = "df27e30a-25f0-4cb9-b264-d38aad7e5232"
	const orgRow = "df27e30a-25f0-4cb9-b264-d38aad7e5233"
	const orgSet = "org_edge_rows"
	const orgKey = "df27e30a-25f0-4cb9-b264-d38aad7e5234"
	exec(`CREATE TABLE record_data.org_edge_rows(id uuid PRIMARY KEY,title text UNIQUE)`)
	exec(`INSERT INTO record_data.org_edge_rows VALUES($1,'organization-endpoint')`, orgRow)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,logical_collection_name,primary_id,primary_name,ownership) VALUES($1,'org_edge_row','OrgEdgeRow',$2,$2,'id','title','OrganizationOwned')`, orgTable, orgSet)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id) VALUES(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true),(gen_random_uuid(),$1,'title','Title','String',false)`, orgTable)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name) VALUES($1,$2)`, orgTable, orgSet)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'org_edge_key','OrgEdgeKey',1)`, orgKey, orgTable)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) SELECT $1,$2,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, orgKey, orgTable)
	exec(`CREATE TABLE record_data.mixed_write_bridge(left_id uuid REFERENCES record_data.org_edge_rows(id),right_id uuid REFERENCES record_data.owned_read_rows(id),PRIMARY KEY(left_id,right_id))`)
	exec(`INSERT INTO catalog_many_to_many_relationships(id,schema_name,entity1_table_id,entity2_table_id,entity1_intersect_attribute,entity2_intersect_attribute,entity1_navigation,entity2_navigation,intersect_entity_name,allow_record_navigation,allow_owned_read,allow_reference_write,allow_owned_reference_write) VALUES($1,'MixedWriteBridge',$2,$3,'left_id','right_id','mixedOut','mixedIn','mixed_write_bridge',true,true,true,true)`, rel, orgTable, f.childTable)
	defer func() {
		exec(`DELETE FROM catalog_many_to_many_relationships WHERE id=$1`, rel)
		exec(`DROP TABLE record_data.mixed_write_bridge`)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, orgTable)
		exec(`DELETE FROM catalog_entity_keys WHERE table_id=$1`, orgTable)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, orgTable)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, orgTable)
		exec(`DROP TABLE record_data.org_edge_rows`)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND (entity=$2 OR (entity=$3 AND operation IN ('append','appendto')))`, f.directRole, orgSet, f.childSet)
	}()
	a := base + orgSet + "(" + orgRow + ")"
	b := base + f.childSet + "(" + f.id(96) + ")"
	bad := base + f.childSet + "(" + f.id(95) + ")"
	post := func(path, target string, status int) {
		t.Helper()
		request("POST", path+"/$ref", "reader-no-groups", `{"@odata.id":"`+f.origin+target+`"}`, status, nil)
	}
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','global'),($1,$2,'write','global'),($1,$2,'append','global'),($1,$2,'appendto','global'),($1,$3,'append','basic'),($1,$3,'appendto','basic')`, f.directRole, orgSet, f.childSet)
	post(a+"/mixedOut", b, 204)
	post(b+"/mixedIn", a, 204)
	orgAlt := base + orgSet + "(title='organization-endpoint')"
	post(orgAlt+"/mixedOut", b, 204)
	post(b+"/mixedIn", orgAlt, 204)
	post(a+"/mixedOut", bad, 404)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='append'`, f.directRole, orgSet)
	post(a+"/mixedOut", b, 403)
	post(b+"/mixedIn", a, 403)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='append'`, f.directRole, orgSet)
	request("DELETE", b+"/mixedIn(title='organization-endpoint')/$ref", "reader-no-groups", "", 204, nil)
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.mixed_write_bridge`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("mixed edge count %d %v", n, err)
	}
}
