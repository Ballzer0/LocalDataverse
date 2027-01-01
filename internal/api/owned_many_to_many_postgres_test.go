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

func testOwnedManyToMany(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, origin string, f ownedReverseFixture) {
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
	const relationship = "df27e30a-25f0-4cb9-b264-d38aad7e5226"
	const parentSet = "other_owned_read_rows"
	parentPath := base + parentSet + "(" + f.id(4) + ")"
	otherPath := base + parentSet + "(" + f.id(5) + ")"
	collection := parentPath + "/linkedChildren"
	childPath := base + f.childSet + "(" + f.id(1) + ")"
	reverse := childPath + "/linkedParents"
	bindings := []string{
		`NavigationPropertyBinding Path="linkedChildren" Target="owned_read_rows"`,
		`NavigationPropertyBinding Path="linkedParents" Target="other_owned_read_rows"`,
	}
	assertBindings := func(enabled bool) {
		t.Helper()
		raw := get(base+"$metadata", "admin", 200)
		for _, b := range bindings {
			if strings.Contains(raw, b) != enabled {
				t.Fatalf("unexpected binding availability %q: want %v", b, enabled)
			}
		}
	}
	exec(`INSERT INTO record_data.other_owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_business_unit)
		SELECT $1,'other-parent','parent-private',$2,_ldv_business_unit FROM record_data.other_owned_read_rows WHERE id=$3`, f.id(5), readerID, f.id(4))
	exec(`CREATE TABLE record_data.owned_read_bridge(left_id uuid NOT NULL REFERENCES record_data.other_owned_read_rows(id),
		right_id uuid NOT NULL REFERENCES record_data.owned_read_rows(id))`)
	exec(`INSERT INTO catalog_many_to_many_relationships(id,schema_name,entity1_table_id,entity2_table_id,
		entity1_intersect_attribute,entity2_intersect_attribute,entity1_navigation,entity2_navigation,intersect_entity_name,allow_record_navigation)
		VALUES($1,'OwnedReadBridge',$2,$3,'left_id','right_id','linkedChildren','linkedParents','owned_read_bridge',true)`, relationship, f.parentTable, f.childTable)
	defer func() {
		exec(`DELETE FROM catalog_many_to_many_relationships WHERE id=$1`, relationship)
		exec(`DROP TABLE record_data.owned_read_bridge`)
		exec(`DELETE FROM custom_record_shares WHERE table_id IN ($1,$2)`, f.parentTable, f.childTable)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.directRole, f.childSet)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
		exec(`DELETE FROM record_data.other_owned_read_rows WHERE id=$1`, f.id(5))
	}()
	// Duplicate edges are legal for the read-only bridge; one target must
	// still contribute exactly one result and one count.
	exec(`INSERT INTO record_data.owned_read_bridge VALUES
		($1,$2),($1,$2),($1,$3),($1,$4),($1,$1),($1,$5),($1,$6),($7,$8)`,
		f.id(4), f.id(1), f.id(2), f.id(5), f.id(7), f.id(8), f.id(5), f.id(3))
	get(collection, "admin", 404)
	get(reverse, "admin", 404)
	assertBindings(false)
	exec(`UPDATE catalog_many_to_many_relationships SET allow_owned_read=true WHERE id=$1`, relationship)
	if _, err := db.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET allow_record_navigation=false WHERE id=$1`, relationship); err == nil {
		t.Fatal("owned bridge enabled without record navigation")
	}
	assertBindings(true)
	get(base+"owned_read_bridge", "admin", 404)
	get(collection, "reader", 404)
	get(collection+"/$count", "reader", 404)
	get(parentPath+"?$expand=linkedChildren", "reader", 404)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.childTable, f.id(4), readerID)
	get(collection, "reader", 404) // sharing same GUID in child table isn't parent access
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	assertTitles := func(raw string, want ...string) {
		t.Helper()
		doc := decode(raw)
		var titles []string
		for _, v := range doc["value"].([]any) {
			m := v.(map[string]any)
			titles = append(titles, m["title"].(string))
			if _, ok := m["private_note"]; ok {
				t.Fatal("secured endpoint field disclosed")
			}
		}
		slices.Sort(want)
		if !slices.Equal(titles, want) || doc["@odata.count"] != float64(len(want)) {
			t.Fatalf("scoped bridge result %s want %v", raw, want)
		}
	}
	query := "?$select=title,private_note&$count=true&$orderby=title"
	assertTitles(get(collection+query, "reader", 200), "own", "outside", "team")
	assertTitles(get(reverse+query, "reader", 200), "outside")
	// Losing the signed group loses the group-only table grant.
	get(collection, "reader-no-groups", 403)
	assertTitles(get(otherPath+"/linkedChildren"+query, "reader", 200))
	if raw := get(collection+"/$count", "admin", 200); raw != "4" {
		t.Fatalf("admin count should exclude invalid ownership and duplicate edges: %s", raw)
	}
	if raw := get(collection+"/$count?$filter="+url.QueryEscape("title eq 'local' or title eq 'own'"), "reader", 200); raw != "1" {
		t.Fatalf("filtered count %s", raw)
	}
	get(collection+"?$filter="+url.QueryEscape("private_note eq 'private'"), "reader", 403)
	get(collection+"?$orderby=private_note", "reader", 403)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.groupRole, f.childSet)
	get(collection, "reader", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.groupRole, f.childSet)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.parentTable)
	assertTitles(get(reverse+query, "reader", 200))
	get(collection, "reader", 404)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=NULL WHERE id=$1`, f.id(4))
	get(collection, "admin", 404)
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, adminID, f.id(4))
	// A separate owned parent makes the reverse alternate-key expansion
	// pageable. Its source alias must resolve to a canonical GUID.
	exec(`INSERT INTO record_data.owned_read_bridge VALUES($1,$2)`, f.id(5), f.id(1))
	raw := get(base+f.childSet+"(title='own')?$expand="+url.QueryEscape("linkedParents($select=title;$orderby=title)"), "reader", 200, "odata.maxpagesize=1")
	reversePage := decode(raw)
	reverseNext := reversePage["linkedParents@odata.nextLink"].(string)
	if child := reversePage["linkedParents"].([]any); len(child) != 1 || child[0].(map[string]any)["title"] != "other-parent" || !strings.HasPrefix(reverseNext, reverse+"?") {
		t.Fatalf("reverse expansion %s", raw)
	}
	if rows := decode(get(reverseNext, "reader", 200))["value"].([]any); len(rows) != 1 || rows[0].(map[string]any)["title"] != "outside" {
		t.Fatalf("reverse continuation %v", rows)
	}
	exec(`DELETE FROM record_data.owned_read_bridge WHERE left_id=$1 AND right_id=$2`, f.id(5), f.id(1))
	get(reverseNext, "reader", 400)
	raw = get(parentPath+"?$select=title&$expand="+url.QueryEscape("linkedChildren($select=title;$filter=title eq 'outside' or title eq 'team';$orderby=title)"), "reader", 200, "odata.maxpagesize=1")
	page := decode(raw)
	next := page["linkedChildren@odata.nextLink"].(string)
	if page["linkedChildren"].([]any)[0].(map[string]any)["title"] != "outside" || !strings.HasPrefix(next, collection+"?") {
		t.Fatalf("expanded page %s", raw)
	}
	get(strings.Replace(next, collection, otherPath+"/linkedChildren", 1), "reader", 400)
	if r := decode(get(next, "reader", 200))["value"].([]any); len(r) != 1 || r[0].(map[string]any)["title"] != "team" {
		t.Fatalf("expanded continuation %v", r)
	}
	for _, order := range []string{"", "&$orderby=title"} {
		q := collection + "?$select=title&$filter=" + url.QueryEscape("title eq 'outside' or title eq 'team'") + order
		page := decode(get(q, "reader", 200, "odata.maxpagesize=1"))
		next := page["@odata.nextLink"].(string)
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.childTable)
		get(next, "reader", 400)
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.childTable, f.id(4), readerID)
		exec(`DELETE FROM record_data.owned_read_bridge WHERE left_id=$1 AND right_id=$1`, f.id(4))
		get(next, "reader", 400)
		exec(`INSERT INTO record_data.owned_read_bridge VALUES($1,$1)`, f.id(4))
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.parentTable)
		get(next, "reader", 404)
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	}
	media, body := batchBody(t, batchGET(collection+"/$count"), batchGET(reverse+"/$count"))
	h, br := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(br)))
	if len(results) != 2 || results[0].status != 200 || results[0].body != "3" || results[1].status != 200 || results[1].body != "1" {
		t.Fatalf("owned bridge batch %+v", results)
	}
	// Neither a validated FK on the bridge parent nor row grants on
	// both endpoints legitimize edges inherited from another table.
	exec(`CREATE TABLE record_data.owned_inherited_edges () INHERITS (record_data.owned_read_bridge)`)
	exec(`INSERT INTO record_data.owned_inherited_edges VALUES($1,$2)`, f.id(4), f.id(2))
	assertBindings(false)
	get(collection, "reader", 500)
	get(reverse, "admin", 500)
	exec(`DROP TABLE record_data.owned_inherited_edges`)
	assertBindings(true)
	exec(`ALTER TABLE record_data.owned_read_bridge DROP CONSTRAINT owned_read_bridge_right_id_fkey`)
	get(collection, "admin", 500)
	get(reverse, "admin", 500)
	assertBindings(false)
	exec(`ALTER TABLE record_data.owned_read_bridge ADD CONSTRAINT owned_read_bridge_right_id_fkey FOREIGN KEY(right_id) REFERENCES record_data.owned_read_rows(id)`)
	// A genuinely writable bridge doesn't change the owned endpoint gate.
	exec(`DELETE FROM record_data.owned_read_bridge WHERE ctid NOT IN (SELECT min(ctid) FROM record_data.owned_read_bridge GROUP BY left_id,right_id)`)
	exec(`ALTER TABLE record_data.owned_read_bridge ADD PRIMARY KEY(left_id,right_id)`)
	exec(`UPDATE catalog_many_to_many_relationships SET allow_reference_write=true WHERE id=$1`, relationship)
	request("DELETE", collection+"("+f.id(1)+")/$ref", "admin", "", 404, nil)
	request("DELETE", reverse+"("+f.id(4)+")/$ref", "admin", "", 404, nil)
	request("POST", collection+"/$ref", "admin", `{"@odata.id":"`+origin+base+f.childSet+"("+f.id(3)+`)"}`, 404, nil)
	request("POST", reverse+"/$ref", "admin", `{"@odata.id":"`+origin+otherPath+`"}`, 404, nil)
	var edgeCount int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM record_data.owned_read_bridge`).Scan(&edgeCount); err != nil || edgeCount != 7 {
		t.Fatalf("denied edge mutation changed bridge: %d %v", edgeCount, err)
	}
	assertTitles(get(collection+query, "reader", 200), "own", "outside", "team")
	// New owned mutation opt-in cannot make untracked legacy endpoints writable.
	exec(`UPDATE catalog_many_to_many_relationships SET allow_owned_reference_write=true WHERE id=$1`, relationship)
	request("POST", collection+"/$ref", "admin", `{"@odata.id":"`+origin+base+f.childSet+"("+f.id(3)+`)"}`, 404, nil)
	exec(`UPDATE catalog_many_to_many_relationships SET allow_owned_reference_write=false WHERE id=$1`, relationship)
	// Mixed ownership in both orientations, preserving the scoped
	// endpoint on a direct or reversed edge.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, f.parentTable)
	get(collection, "reader", 403)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	assertTitles(get(collection+query, "reader", 200), "own", "outside", "team")
	assertTitles(get(reverse+query, "reader", 200), "outside")
	request("DELETE", collection+"("+f.id(1)+")/$ref", "admin", "", 404, nil)
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, f.childTable)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','global')`, f.directRole, f.childSet)
	get(collection, "reader", 404)
	assertTitles(get(reverse+query, "reader", 200))
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	assertTitles(get(reverse+query, "reader", 200), "outside")
	request("DELETE", reverse+"("+f.id(4)+")/$ref", "admin", "", 404, nil)
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, f.childTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, f.childTable)
}
