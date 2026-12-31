package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

type ownedReverseFixture struct {
	childTable, parentTable, lookup, relationship, directRole, childSet, groupRole, origin string
	id                                                                                     func(int) string
}

// Exercise the reverse of the previously validated forward fixture while
// keeping its ordinary relationship flags and policy grants independent.
func testOwnedReverseCollections(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path, who string, status int, prefs ...string) string {
		t.Helper()
		_, raw := request("GET", path, who, "", status, nil, prefs...)
		return raw
	}
	decode := func(raw string) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("invalid JSON %s: %v", raw, err)
		}
		return out
	}
	const parentSet = "other_owned_read_rows"
	const parentKey = "df27e30a-25f0-4cb9-b264-d38aad7e5225"
	parentPath := base + parentSet + "(" + f.id(4) + ")"
	otherPath := base + parentSet + "(" + f.id(5) + ")"
	aliasPath := base + parentSet + "(title='outside')"
	collection := parentPath + "/ownedChildren"
	aliasCollection := aliasPath + "/ownedChildren"
	binding := `NavigationPropertyBinding Path="ownedChildren" Target="owned_read_rows"`
	// The physical parent fixture already has title uniqueness. Add its
	// migration-defined alternate key and another parent for edge isolation.
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'owned_parent_title','OwnedParentTitle',1)`, parentKey, f.parentTable)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position)
		SELECT $1::uuid,$2::uuid,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, parentKey, f.parentTable)
	exec(`INSERT INTO record_data.other_owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_business_unit)
		SELECT $1,'other-parent','parent-private',$2,_ldv_business_unit FROM record_data.other_owned_read_rows WHERE id=$3`, f.id(5), readerID, f.id(4))
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id IN ($1,$2)`, f.childTable, f.parentTable)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='parent_lookup'`, f.directRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.directRole, f.childSet)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
		exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_reverse_read=false,allow_reverse_reference_write=false,allow_reference_write=false WHERE id=$1`, f.relationship)
		exec(`UPDATE catalog_attributes SET is_secured=false WHERE id=$1`, f.lookup)
		exec(`UPDATE record_data.owned_read_rows SET parent_lookup=NULL WHERE parent_lookup=$1`, f.id(5))
		exec(`DELETE FROM record_data.other_owned_read_rows WHERE id=$1`, f.id(5))
		exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, parentKey)
	}()
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id IN ($1,$2,$3,$4,$5,$6,$7)`,
		f.id(4), f.id(1), f.id(2), f.id(5), f.id(6), f.id(7), f.id(8))
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(5), f.id(3))
	get(collection, "admin", 404)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_reverse_read=true WHERE id=$1`, f.relationship)
	if _, err := db.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reverse_navigation=false WHERE id=$1`, f.relationship); err == nil {
		t.Fatal("reverse scope without ordinary reverse opt-in accepted")
	}
	// Reverse permission is distinct from forward permission.
	get(base+f.childSet+"("+f.id(1)+")/parent", "admin", 404)
	get(collection, "reader", 404) // inaccessible parent even if some children are owned
	get(collection+"/$count", "reader", 404)
	get(parentPath+"?$expand=ownedChildren", "reader", 404)
	get(aliasCollection, "reader", 404)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	assertTitles := func(raw string, want ...string) {
		t.Helper()
		doc := decode(raw)
		var titles []string
		for _, v := range doc["value"].([]any) {
			m := v.(map[string]any)
			titles = append(titles, m["title"].(string))
			if _, ok := m["private_note"]; ok {
				t.Fatal("secured child field disclosed")
			}
		}
		slices.Sort(want)
		if !slices.Equal(titles, want) || doc["@odata.count"] != float64(len(want)) {
			t.Fatalf("scoped collection: %s want %v", raw, want)
		}
	}
	query := "?$select=title,private_note&$count=true&$orderby=title"
	assertTitles(get(collection+query, "reader", 200), "own", "team")
	assertTitles(get(aliasCollection+query, "reader", 200), "own", "team")
	assertTitles(get(otherPath+"/ownedChildren"+query, "reader", 200))
	if raw := get(otherPath+"/ownedChildren/$count", "reader", 200); raw != "0" {
		t.Fatalf("empty scoped collection count %s", raw)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.groupRole, f.childSet)
	get(parentPath, "reader", 200)
	get(collection, "reader", 403)
	get(collection+"/$count", "reader", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.groupRole, f.childSet)
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=NULL WHERE id=$1`, f.id(4))
	get(collection, "admin", 404)
	get(collection+"/$count", "reader", 404)
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, adminID, f.id(4))
	if raw := get(collection+"/$count", "reader", 200); raw != "2" {
		t.Fatalf("count %s", raw)
	}
	if raw := get(collection+"/$count?$filter="+url.QueryEscape("title eq 'local' or title eq 'own' or title eq 'child'"), "reader", 200); raw != "1" {
		t.Fatalf("scoped filtered count %s", raw)
	}
	get(collection+"?$filter="+url.QueryEscape("private_note eq 'private'"), "reader", 403)
	get(collection+"?$orderby=private_note", "reader", 403)
	// A child in another referenced parent's collection cannot enter
	// even with a direct read share.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read'),($1,$4,$3,'read')`, f.childTable, f.id(4), readerID, f.id(3))
	assertTitles(get(collection+query, "reader", 200), "own", "outside", "team")
	assertTitles(get(otherPath+"/ownedChildren"+query, "reader", 200), "child")
	// Direct collection and expansion use the same canonical parent
	// identity, child projection, filter and pagination behavior.
	raw := get(aliasPath+"?$select=title&$expand="+url.QueryEscape("ownedChildren($select=title;$filter=title eq 'outside' or title eq 'team';$orderby=title)"), "reader", 200, "odata.maxpagesize=1")
	parent := decode(raw)
	child := parent["ownedChildren"].([]any)
	next := parent["ownedChildren@odata.nextLink"].(string)
	if len(child) != 1 || child[0].(map[string]any)["title"] != "outside" || !strings.HasPrefix(next, collection+"?") {
		t.Fatalf("expanded continuation %s", raw)
	}
	get(strings.Replace(next, collection, otherPath+"/ownedChildren", 1), "reader", 400)
	nextBody := decode(get(next, "reader", 200))
	if len(nextBody["value"].([]any)) != 1 || nextBody["value"].([]any)[0].(map[string]any)["title"] != "team" {
		t.Fatalf("expanded page: %v", nextBody)
	}
	// Revocation of parent access must fail even on an already issued
	// continuation, while an anchor losing child access is invalid.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.parentTable)
	get(next, "reader", 404)
	get(collection+"/$count", "reader", 404)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	for _, order := range []string{"", "&$orderby=title"} {
		q := aliasCollection + "?$select=title&$filter=" + url.QueryEscape("title eq 'outside' or title eq 'team'") + order
		page := decode(get(q, "reader", 200, "odata.maxpagesize=1"))
		continuation := page["@odata.nextLink"].(string)
		if page["value"].([]any)[0].(map[string]any)["title"] != "outside" || !strings.HasPrefix(continuation, collection+"?") {
			t.Fatalf("unexpected child anchor %v", page)
		}
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(4))
		get(continuation, "reader", 400)
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.childTable, f.id(4), readerID)
		// The same visible anchor moved to another parent must not
		// authorize a resumed query under the old edge.
		exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(5), f.id(4))
		get(continuation, "reader", 400)
		exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(4), f.id(4))
	}
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE id=$1`, f.lookup)
	get(collection, "reader", 403)
	get(collection+"/$count", "reader", 403)
	get(parentPath+"?$expand=ownedChildren", "reader", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'parent_lookup','read')`, f.directRole, f.childSet)
	assertTitles(get(collection+query, "reader", 200), "own", "outside", "team")
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='parent_lookup'`, f.directRole, f.childSet)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE id=$1`, f.lookup)
	// Invalid native owner facts remain excluded even for the admin.
	if raw := get(collection+"/$count", "admin", 200); raw != "5" {
		t.Fatalf("admin valid children count %s", raw)
	}
	media, body := batchBody(t, batchGET(aliasCollection+"/$count"), batchGET(otherPath+"/ownedChildren/$count"))
	h, br := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(br)))
	if len(results) != 2 || results[0].status != 200 || results[0].body != "3" || results[1].status != 200 || results[1].body != "1" {
		t.Fatalf("reverse batch %+v", results)
	}
	if !strings.Contains(get(base+"$metadata", "admin", 200), binding) {
		t.Fatal("missing scoped reverse binding")
	}
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_read_rows_parent_lookup_fkey`)
	get(collection, "admin", 500)
	if strings.Contains(get(base+"$metadata", "admin", 200), binding) {
		t.Fatal("invalid reverse FK advertised")
	}
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_read_rows_parent_lookup_fkey FOREIGN KEY(parent_lookup) REFERENCES record_data.other_owned_read_rows(id)`)
	// Organization-owned parent to owned children: the child row scope
	// still applies, and the parent requires organization-wide Read.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, f.parentTable)
	get(collection, "reader", 403)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	assertTitles(get(collection+query, "reader", 200), "own", "outside", "team")
	// Owned parent to organization-owned children: parent scope and old
	// edge anchor still matter even though every valid child is globally readable.
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false,allow_update=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, f.childTable)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','global')`, f.directRole, f.childSet)
	get(collection, "reader", 404)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	page := decode(get(collection+"?$select=title", "reader", 200, "odata.maxpagesize=1"))
	next = page["@odata.nextLink"].(string)
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(5), f.id(1))
	get(next, "reader", 400)
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(4), f.id(1))
	// Independent reverse reference-write flag cannot authorize owned endpoints.
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reverse_reference_write=true,allow_reference_write=true WHERE id=$1`, f.relationship)
	request("DELETE", collection+"("+f.id(1)+")/$ref", "admin", "", 404, nil)
	var actual string
	if err := db.QueryRow(ctx, `SELECT parent_lookup::text FROM record_data.owned_read_rows WHERE id=$1`, f.id(1)).Scan(&actual); err != nil || actual != f.id(4) {
		t.Fatalf("denied reference changed edge: %s %v", actual, err)
	}
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, f.childTable)
	exec(`UPDATE catalog_record_routes SET allow_update=false,allow_owned_read=true WHERE table_id=$1`, f.childTable)
}
