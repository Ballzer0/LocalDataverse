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

// Called while the owned lifecycle fixture has both validated physical
// triggers active. Additional rows are isolated from the earlier read cases.
func testOwnedDelete(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := base + f.childSet
	key := func(n int) string { return path + "(" + f.id(n) + ")" }
	get := func(path, who string, status int) string {
		t.Helper()
		_, raw := request("GET", path, who, "", status, nil)
		return raw
	}
	del := func(n int, who string, status int) { t.Helper(); request("DELETE", key(n), who, "", status, nil) }
	alt := func(title string) string { return path + "(title='" + title + "')" }
	composite := func(title string) string { return path + "(rank_code=7,title='" + title + "')" }
	delAlt := func(address, who string, status int) { t.Helper(); request("DELETE", address, who, "", status, nil) }
	capability := func(set string, want bool) {
		t.Helper()
		var doc struct {
			Sets []csdlRecordSet `xml:"DataServices>Schema>EntityContainer>EntitySet"`
		}
		if err := xml.Unmarshal([]byte(get(base+"$metadata", "admin", 200)), &doc); err != nil {
			t.Fatal(err)
		}
		for _, s := range doc.Sets {
			if s.Name == set {
				if strings.Contains(s.Restrictions, `Property="Deletable" Bool="true"`) != want {
					t.Fatalf("delete capability %s: %s", set, s.Restrictions)
				}
				return
			}
		}
		t.Fatalf("set not advertised: %s", set)
	}
	for i := 1; i <= 10; i++ {
		exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit,rank_code)
			SELECT $1,'delete-'||title,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit,rank_code FROM record_data.owned_read_rows WHERE id=$2`, f.id(i+20), f.id(i))
	}
	for _, n := range []int{31, 32, 33} {
		exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit,rank_code)
			SELECT $1,$2,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit,rank_code FROM record_data.owned_read_rows WHERE id=$3`, f.id(n), "delete-extra-"+f.id(n), f.id(1))
	}
	defer func() {
		exec(`DELETE FROM role_grants WHERE role_id IN ($1,$2) AND entity=$3 AND operation='delete'`, f.directRole, f.groupRole, f.childSet)
		exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
		exec(`UPDATE catalog_record_routes SET allow_owned_delete=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM record_data.owned_read_rows WHERE title LIKE 'delete-%'`)
	}()
	del(21, "admin", 404)
	capability(f.childSet, false)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_owned_delete=true WHERE table_id=$1`, f.parentTable); err == nil {
		t.Fatal("delete without lifecycle enabled")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_delete=true WHERE table_id=$1`, f.childTable)
	capability(f.childSet, true)
	del(21, "reader", 403)
	delAlt(alt("delete-own"), "reader", 403)
	delAlt(alt("not-present"), "admin", 404)
	delAlt(path+"(rank_code=7)", "admin", 400)
	request("DELETE", alt("delete-own"), "admin", "", 501, http.Header{"If-Match": {`W/"stale"`}})
	request("DELETE", key(21), "admin", "", 501, http.Header{"If-Match": {`W/"stale"`}})
	get(key(21), "admin", 200)
	// Read shares cannot contribute to Delete scope.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(24), readerID)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, f.directRole, f.childSet)
	get(key(24), "reader", 200)
	del(24, "reader", 404)
	delAlt(alt("delete-outside"), "reader", 404)
	delAlt(composite("delete-local"), "reader", 404)
	delAlt(alt("delete-own-missing"), "reader", 404)
	// Denied key fields cannot be used as an existence oracle; even an
	// administrator may not address a secured alternate key.
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	delAlt(alt("delete-own"), "reader", 403)
	delAlt(alt("delete-own"), "admin", 400)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_title_key`)
	delAlt(alt("delete-own"), "admin", 500)
	get(key(21), "admin", 200)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_title_key UNIQUE(title)`)
	del(22, "reader", 404)
	del(23, "reader", 404)
	// An atomic group must roll back both the physical deletion and
	// share-registry cascade if any later row is outside Delete scope.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(21), adminID)
	media, body := changesetBody(t, changeDelete(composite("delete-own")), changeDelete(alt("delete-outside")))
	h, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 404 {
		t.Fatalf("scoped delete rollback %+v", results)
	}
	assertFacts := func(n, want int) {
		t.Helper()
		var share, identity int
		err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2),(SELECT count(*) FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2)`, f.childTable, f.id(n)).Scan(&share, &identity)
		if err != nil || share != want || identity != want {
			t.Fatalf("delete facts %d %d %v want %d", share, identity, err, want)
		}
	}
	get(key(21), "reader", 200)
	assertFacts(21, 1)
	delAlt(composite("delete-own"), "reader", 204)
	assertFacts(21, 0)
	delAlt(alt("delete-own"), "reader", 404)
	get(key(21), "admin", 404)
	// Owner-team grants without direct basic inheritance cannot delete an
	// individually owned row or another team's row.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.directRole, f.childSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, f.groupRole, f.childSet)
	exec(`UPDATE group_roles SET direct_basic=false WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	del(31, "reader", 404)
	del(26, "reader", 404)
	del(25, "reader-no-groups", 403)
	del(25, "reader", 204)
	exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	del(31, "reader", 204)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.groupRole, f.childSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','local')`, f.directRole, f.childSet)
	// Local Delete can reach this row, but alternate addressing cannot
	// until an independent local Read grant is present.
	delAlt(composite("delete-local"), "reader", 404)
	get(key(22), "admin", 200)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','local')`, f.directRole, f.childSet)
	delAlt(composite("delete-local"), "reader", 204)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.directRole, f.childSet)
	del(23, "reader", 404)
	del(24, "reader", 404)
	exec(`UPDATE role_grants SET depth='deep' WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.directRole, f.childSet)
	del(23, "reader", 204)
	del(24, "reader", 404)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.directRole, f.childSet)
	// Global Delete is insufficient without row Read for alternate
	// addressing. Revoking and restoring the share affects Read only.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(24))
	delAlt(alt("delete-outside"), "reader", 404)
	get(key(24), "admin", 200)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(24), readerID)
	delAlt(alt("delete-outside"), "reader", 204)
	assertFacts(24, 0)
	del(26, "reader", 204)
	for _, n := range []int{27, 28, 29, 30} {
		del(n, "admin", 404)
	}
	// GUID deletion needs Delete, not an independent table Read grant.
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='delete'`, f.directRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
	get(key(32), "reader", 403)
	delAlt(alt("delete-extra-"+f.id(32)), "reader", 403)
	del(32, "reader", 204)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.groupRole, f.childSet)
	// A real owned lookup alternate key remains read-only even for admin.
	const lookupKey = "df27e30a-25f0-4cb9-b264-d38aad7e5251"
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_delete_lookup_key UNIQUE(parent_lookup,title)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'owned_delete_lookup','OwnedDeleteLookup',3)`, lookupKey, f.childTable)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) SELECT $1,$2,id,CASE WHEN logical_name='parent_lookup' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('parent_lookup','title')`, lookupKey, f.childTable)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=true WHERE id=$1`, f.relationship)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=true,allow_owned_lookup_property_read=true WHERE id=$1`, f.lookup)
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(4), f.id(33))
	lookupAddress := path + "(_parent_lookup_value=" + f.id(4) + ",title='delete-extra-" + f.id(33) + "')"
	get(lookupAddress, "admin", 200)
	delAlt(lookupAddress, "admin", 400)
	get(key(33), "admin", 200)
	exec(`UPDATE catalog_attributes SET allow_owned_lookup_property_read=false,allow_lookup_property_read=false WHERE id=$1`, f.lookup)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=false WHERE id=$1`, f.relationship)
	exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, lookupKey)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_delete_lookup_key`)
	// Physical cascading effects and unrelated DELETE triggers are not
	// part of the first owned-delete contract, even for admin.
	exec(`CREATE TABLE record_data.owned_delete_child(id uuid PRIMARY KEY,parent_id uuid REFERENCES record_data.owned_read_rows(id) ON DELETE CASCADE)`)
	exec(`INSERT INTO record_data.owned_delete_child VALUES($1,$1)`, f.id(33))
	capability(f.childSet, false)
	del(33, "admin", 500)
	get(key(33), "admin", 200)
	exec(`DROP TABLE record_data.owned_delete_child`)
	exec(`CREATE FUNCTION record_data.owned_delete_extra_trigger() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN OLD;END$$`)
	exec(`CREATE TRIGGER extra_owned_delete BEFORE DELETE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.owned_delete_extra_trigger()`)
	capability(f.childSet, false)
	del(33, "admin", 500)
	exec(`DROP TRIGGER extra_owned_delete ON record_data.owned_read_rows`)
	exec(`DROP FUNCTION record_data.owned_delete_extra_trigger()`)
	capability(f.childSet, true)
	// An organization-owned API DELETE must not indirectly mutate an
	// owned row through a cascading edge and another FK SET NULL.
	const rootID = "df27e30a-25f0-4cb9-b264-d38aad7e5250"
	const rootSet = "owned_delete_roots"
	exec(`CREATE TABLE record_data.owned_delete_roots(id uuid PRIMARY KEY)`)
	exec(`CREATE TABLE record_data.owned_delete_middle(id uuid PRIMARY KEY REFERENCES record_data.owned_delete_roots(id) ON DELETE CASCADE)`)
	exec(`INSERT INTO record_data.owned_delete_roots VALUES($1)`, f.id(33))
	exec(`INSERT INTO record_data.owned_delete_middle VALUES($1)`, f.id(33))
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN delete_link uuid REFERENCES record_data.owned_delete_middle(id) ON DELETE SET NULL`)
	exec(`UPDATE record_data.owned_read_rows SET delete_link=$1 WHERE id=$1`, f.id(33))
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES($1,'owned_delete_root','OwnedDeleteRoot',$2,'id','id','OrganizationOwned',$2)`, rootID, rootSet)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id) VALUES(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true)`, rootID)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_delete) VALUES($1,$2,true)`, rootID, rootSet)
	defer func() {
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN IF EXISTS delete_link`)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, rootID)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, rootID)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, rootID)
		exec(`DROP TABLE record_data.owned_delete_middle,record_data.owned_delete_roots`)
	}()
	root := base + rootSet + "(" + f.id(33) + ")"
	capability(rootSet, false)
	request("DELETE", root, "admin", "", 500, nil)
	get(root, "admin", 200)
	var actual string
	if err := db.QueryRow(ctx, `SELECT delete_link::text FROM record_data.owned_read_rows WHERE id=$1`, f.id(33)).Scan(&actual); err != nil || actual != f.id(33) {
		t.Fatalf("cascade changed owned row %s %v", actual, err)
	}
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN delete_link`)
	// A delete-induced UPDATE can itself cascade via a different
	// relationship. The reverse effect graph must catch that too.
	exec(`ALTER TABLE record_data.owned_delete_middle DROP CONSTRAINT owned_delete_middle_id_fkey`)
	exec(`ALTER TABLE record_data.owned_delete_middle ADD COLUMN root_ref uuid UNIQUE REFERENCES record_data.owned_delete_roots(id) ON DELETE SET NULL`)
	exec(`UPDATE record_data.owned_delete_middle SET root_ref=id`)
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN delete_link uuid REFERENCES record_data.owned_delete_middle(root_ref) ON UPDATE CASCADE`)
	exec(`UPDATE record_data.owned_read_rows SET delete_link=$1 WHERE id=$1`, f.id(33))
	capability(rootSet, false)
	request("DELETE", root, "admin", "", 500, nil)
	if err := db.QueryRow(ctx, `SELECT delete_link::text FROM record_data.owned_read_rows WHERE id=$1`, f.id(33)).Scan(&actual); err != nil || actual != f.id(33) {
		t.Fatalf("delete-induced update changed owned row %s %v", actual, err)
	}
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN delete_link`)
	capability(rootSet, true)
	request("DELETE", root, "admin", "", 204, nil)
	// Built-in Account DELETE is also guarded against a migration's
	// unapproved FK cascade into an owned custom table.
	exec(`INSERT INTO accounts(id,owner_id,business_unit,name) SELECT $1,$2,_ldv_business_unit,'owned delete guard' FROM record_data.owned_read_rows WHERE id=$1`, f.id(33), adminID)
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN account_link uuid REFERENCES public.accounts(id) ON DELETE CASCADE`)
	exec(`UPDATE record_data.owned_read_rows SET account_link=$1 WHERE id=$1`, f.id(33))
	account := base + "accounts(" + f.id(33) + ")"
	request("DELETE", account, "admin", "", 500, nil)
	get(account, "admin", 200)
	get(key(33), "admin", 200)
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN account_link`)
	request("DELETE", account, "admin", "", 204, nil)
	// A valid owned deletion and an authorized second deletion can
	// commit together. Remaining malformed records stay untouched.
	exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit,rank_code)
		SELECT $1,'delete-final',private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit,rank_code FROM record_data.owned_read_rows WHERE id=$2`, f.id(34), f.id(1))
	media, body = changesetBody(t, changeDelete(key(33)), changeDelete(alt("delete-final")))
	h, raw = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 2 || results[0].status != 204 || results[1].status != 204 {
		t.Fatalf("scoped delete changeset %+v", results)
	}
	get(key(33), "admin", 404)
	get(key(34), "admin", 404)
}
