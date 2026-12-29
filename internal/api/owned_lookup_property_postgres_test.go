package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedLookupProperties(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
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
	const lookup = "_parent_lookup_value"
	const nameTerm = lookup + "@" + formattedTerm
	const logicalTerm = lookup + "@" + lookupLogicalNameTerm
	const navTerm = lookup + "@" + associatedNavigationTerm
	const prefs = `odata.include-annotations="*"`
	source := base + f.childSet
	row := source + "(" + f.id(1) + ")"
	second := source + "(" + f.id(5) + ")"
	missing := source + "(" + f.id(2) + ")"
	query := "?$select=" + lookup
	parent := base + parentSet + "(" + f.id(4) + ")"
	const lookupKey = "df27e30a-25f0-4cb9-b264-d38aad7e5227"
	assertLookup := func(path, who, target, label string, pref ...string) {
		t.Helper()
		raw := get(path+query, who, 200, pref...)
		doc := decode(raw)
		if doc[lookup] != target {
			t.Fatalf("source GUID mismatch: %s", raw)
		}
		got, ok := doc[nameTerm]
		if (label == "" && ok) || (label != "" && (!ok || got != label)) {
			t.Fatalf("target display mismatch: %s", raw)
		}
		if len(pref) > 0 && (doc[logicalTerm] != "other_owned_read_row" || doc[navTerm] != "parent") {
			t.Fatalf("missing ordinary lookup identity: %s", raw)
		}
		if strings.Contains(raw, "parent-private") {
			t.Fatalf("unprojected target leaked: %s", raw)
		}
	}
	assertCSDL := func(enabled bool) {
		t.Helper()
		var csdl struct {
			Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
		}
		if err := xml.Unmarshal([]byte(get(base+"$metadata", "admin", 200)), &csdl); err != nil {
			t.Fatal(err)
		}
		found, ref := false, false
		for _, typ := range csdl.Types {
			if typ.Name != "owned_read_row" {
				continue
			}
			for _, prop := range typ.Properties {
				if prop.Name == lookup {
					found = prop.Type == "Edm.Guid" && len(prop.Annotations) == 1
				}
			}
			for _, nav := range typ.Navigation {
				if nav.Name == "parent" {
					ref = nav.Constraint != nil && nav.Constraint.Property == lookup && nav.Constraint.ReferencedProperty == "id"
				}
			}
		}
		if found != enabled || ref != enabled {
			t.Fatalf("lookup property/constraint availability: %v %v want %v", found, ref, enabled)
		}
	}
	exec(`INSERT INTO record_data.other_owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_business_unit)
		SELECT $1,'other-parent','parent-private',$2,_ldv_business_unit FROM record_data.other_owned_read_rows WHERE id=$3`, f.id(5), readerID, f.id(4))
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$1`, f.id(5))
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=NULL WHERE id=$1`, f.id(3))
	defer func() {
		exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, lookupKey)
		exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_lookup_title_key`)
		exec(`DELETE FROM custom_record_shares WHERE table_id IN ($1,$2)`, f.parentTable, f.childTable)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity IN ($2,$3)`, f.directRole, f.childSet, parentSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.directRole, f.childSet)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
		exec(`UPDATE catalog_attributes SET allow_owned_lookup_property_read=false,allow_lookup_property_read=false,is_secured=false WHERE id=$1`, f.lookup)
		exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='title'`, f.parentTable)
		exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=false,allow_reference_write=false WHERE id=$1`, f.relationship)
		exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(4), f.id(5))
		exec(`DELETE FROM record_data.other_owned_read_rows WHERE id=$1`, f.id(5))
	}()
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_lookup_title_key UNIQUE(parent_lookup,title)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'owned_lookup_title','OwnedLookupTitle',3)`, lookupKey, f.childTable)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position)
		SELECT $1::uuid,$2::uuid,id,CASE WHEN logical_name='parent_lookup' THEN 1 ELSE 2 END
		FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('parent_lookup','title')`, lookupKey, f.childTable)
	lookupAddress := source + "(" + lookup + "=" + f.id(4) + ",title='own')"
	get(row+"/"+lookup, "admin", 404)
	assertCSDL(false)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=true WHERE id=$1`, f.lookup)
	get(row+"/"+lookup, "admin", 500)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=true WHERE id=$1`, f.relationship)
	get(row+"/"+lookup, "admin", 500)
	assertCSDL(false)
	exec(`UPDATE catalog_attributes SET allow_owned_lookup_property_read=true WHERE id=$1`, f.lookup)
	if _, err := db.Exec(ctx, `UPDATE catalog_attributes SET allow_lookup_property_read=false WHERE id=$1`, f.lookup); err == nil {
		t.Fatal("owned lookup flag without base flag")
	}
	assertCSDL(true)
	assertLookup(row, "reader", f.id(4), "", prefs) // source GUID, not target row
	get(row+"/parent", "reader", 404)
	get(missing+"/"+lookup, "reader", 404)
	assertLookup(lookupAddress, "reader", f.id(4), "", prefs)
	get(lookupAddress+"/parent", "reader", 404)
	get(lookupAddress+"?$expand=parent", "reader", 404)
	if v := get(lookupAddress+"/"+lookup+"/$value", "reader", 200); v != f.id(4) {
		t.Fatalf("lookup key raw %s", v)
	}
	if v := decode(get(source+"(title='own',"+lookup+"="+strings.ToUpper(f.id(4))+")?$select=title", "reader", 200)); v["id"] != f.id(1) || v["title"] != "own" {
		t.Fatalf("reordered lookup key %v", v)
	}
	hiddenAddress := source + "(" + lookup + "=" + f.id(4) + ",title='local')"
	get(hiddenAddress, "reader", 404)
	get(hiddenAddress+"/title/$value", "reader", 404)
	get(hiddenAddress+"?$expand=parent", "reader", 404)
	get(source+"("+lookup+"="+f.id(4)+",title='missing')", "reader", 404)
	get(source+"("+lookup+"='"+f.id(4)+"',title='own')", "admin", 400)
	get(source+"(parent_lookup="+f.id(4)+",title='own')", "admin", 400)
	get(source+"("+lookup+"="+f.id(4)+")", "admin", 400)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.childTable, f.id(2), readerID)
	if v := decode(get(hiddenAddress+"?$select=title,private_note", "reader", 200)); v["id"] != f.id(2) || v["title"] != "local" || v["private_note"] != nil {
		t.Fatalf("shared lookup address %v", v)
	}
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(2))
	get(hiddenAddress, "reader", 404)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_lookup_title_key`)
	get(lookupAddress, "admin", 500)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_lookup_title_key UNIQUE(parent_lookup,title)`)
	get(lookupAddress, "reader", 200)
	assertLookup(second, "reader", f.id(5), "other-parent", prefs)
	assertLookup(row, "admin", f.id(4), "outside", prefs)
	h, raw := request("GET", row+"/"+lookup, "reader", "", 200, nil)
	assertJSONProperty(t, h, raw, "$metadata#"+f.childSet+"("+f.id(1)+")/"+lookup, f.id(4))
	if got := get(source+"(title='own')/"+lookup+"/$value", "reader", 200); got != f.id(4) {
		t.Fatalf("raw lookup %s", got)
	}
	if got := get(source+"/$count?$filter="+url.QueryEscape(lookup+" eq "+f.id(4)), "reader", 200); got != "1" {
		t.Fatalf("scoped lookup count %s", got)
	}
	get(source+"?$orderby="+lookup, "reader", 400)
	// Only the actual projected source fields can get annotations.
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE id=$1`, f.lookup)
	raw = get(row+query, "reader", 200, prefs)
	if strings.Contains(raw, lookup) {
		t.Fatalf("secured lookup leaked: %s", raw)
	}
	get(row+"/"+lookup, "reader", 404)
	get(lookupAddress, "reader", 403)
	get(source+"/$count?$filter="+url.QueryEscape(lookup+" eq "+f.id(4)), "reader", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'parent_lookup','read')`, f.directRole, f.childSet)
	get(lookupAddress, "reader", 400) // secured alternate-key members remain unsupported even with field Read
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE id=$1`, f.lookup)
	assertLookup(row, "reader", f.id(4), "", prefs)
	// A target share alone does not confer target table or field Read.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	assertLookup(lookupAddress, "reader", f.id(4), "outside", prefs)
	if v := decode(get(lookupAddress+"?$select=title&$expand=parent($select=title)", "reader", 200)); v["id"] != f.id(1) || v["parent"].(map[string]any)["title"] != "outside" {
		t.Fatalf("lookup-key expansion %v", v)
	}
	get(lookupAddress+"/parent?$select=title", "reader", 200)
	// An independently readable target cannot authorize an inaccessible
	// alternate-addressed source, even in the direct navigation path.
	get(hiddenAddress+"/parent", "reader", 404)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.childTable, f.id(2), readerID)
	get(hiddenAddress+"/parent", "reader", 200)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.groupRole, f.childSet)
	get(hiddenAddress+"/parent", "reader", 403)
	get(lookupAddress, "reader", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.groupRole, f.childSet)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(2))
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	assertLookup(row, "reader", f.id(4), "", prefs)
	assertLookup(lookupAddress, "reader", f.id(4), "", prefs)
	get(lookupAddress+"/parent", "reader", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.directRole, parentSet)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='title'`, f.parentTable)
	assertLookup(row, "reader", f.id(4), "", prefs)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'title','read')`, f.directRole, parentSet)
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='title'`, f.directRole, parentSet)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='title'`, f.parentTable)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.parentTable)
	assertLookup(row, "reader", f.id(4), "", prefs)
	// Two visible source rows refer to distinct targets in a single
	// grouped label query, of which only one target is readable.
	mixed := decode(get(source+query+"&$orderby=id", "reader", 200, prefs))["value"].([]any)
	if len(mixed) != 2 || mixed[0].(map[string]any)[lookup] != f.id(4) || mixed[0].(map[string]any)[nameTerm] != nil ||
		mixed[1].(map[string]any)[lookup] != f.id(5) || mixed[1].(map[string]any)[nameTerm] != "other-parent" {
		t.Fatalf("mixed target scope: %v", mixed)
	}
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation) VALUES($1,$2,$3,true,'read')`, f.parentTable, f.id(4), testGroup)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.directRole, f.childSet)
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	assertLookup(row, "reader-no-groups", f.id(4), "", prefs)
	// The scope for names is row-by-row within the set-oriented query.
	raw = get(source+query+"&$orderby=id", "reader-no-groups", 200, prefs)
	for _, v := range decode(raw)["value"].([]any) {
		m := v.(map[string]any)
		if m[lookup] == f.id(4) && m[nameTerm] != nil {
			t.Fatalf("denied label leaked: %s", raw)
		}
	}
	media, body := batchBody(t, "GET "+lookupAddress+query+" HTTP/1.1\r\nPrefer: "+prefs+"\r\n\r\n", batchGET(lookupAddress+"/"+lookup+"/$value"), batchGET(hiddenAddress))
	bh, br := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(br)))
	if len(results) != 3 || results[2].status != 404 || results[0].status != 200 || decode(results[0].body)[lookup] != f.id(4) || decode(results[0].body)[nameTerm] != "outside" || results[1].status != 200 || results[1].body != f.id(4) {
		t.Fatalf("lookup batch %+v", results)
	}
	// Malformed target ownership removes only the label, even for admin.
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=NULL WHERE id=$1`, f.id(4))
	assertLookup(row, "admin", f.id(4), "", prefs)
	get(parent, "admin", 404)
	assertLookup(lookupAddress, "admin", f.id(4), "", prefs)
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, adminID, f.id(4))
	// Null and source-denied rows remain distinct.
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=NULL WHERE id=$1`, f.id(1))
	raw = get(row+query, "reader", 200, prefs)
	doc := decode(raw)
	if val, exists := doc[lookup]; !exists || val != nil || doc[nameTerm] != nil || doc[logicalTerm] != nil || doc[navTerm] != nil {
		t.Fatalf("null annotation: %s", raw)
	}
	get(row+"/"+lookup, "reader", 204)
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(4), f.id(1))
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_read_rows_parent_lookup_fkey`)
	get(row+"/"+lookup, "admin", 500)
	get(lookupAddress, "admin", 500)
	assertCSDL(false)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_read_rows_parent_lookup_fkey FOREIGN KEY(parent_lookup) REFERENCES record_data.other_owned_read_rows(id)`)
	// Both mixed ownership orientations. The source grant is independent
	// of target access and mutation gates stay closed.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false WHERE table_id=$1`, f.parentTable)
	get(row+"/"+lookup, "admin", 500)
	assertCSDL(false)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, f.parentTable)
	assertLookup(lookupAddress, "reader", f.id(4), "", prefs)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false,allow_update=true,allow_create=true,allow_delete=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name='rank_code'`, f.childTable)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, f.childTable)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2`, f.directRole, f.childSet)
	assertLookup(row, "reader", f.id(4), "", prefs)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	assertLookup(lookupAddress, "admin", f.id(4), "outside", prefs)
	// Positive control: a real writable scalar and enabled mutation routes,
	// rather than a test that can pass because of an unrelated write gate.
	request("PATCH", row, "admin", `{"rank_code":8}`, 204, http.Header{"If-Match": {"*"}})
	denyKeyMutation := func(method, path, body string, headers http.Header) {
		t.Helper()
		_, raw := request(method, path, "admin", body, 400, headers)
		if !strings.Contains(raw, "Invalid or unsupported alternate key.") {
			t.Fatalf("unexpected key-mutation denial %s", raw)
		}
	}
	denyKeyMutation("PATCH", lookupAddress, `{"rank_code":9}`, http.Header{"If-Match": {"*"}})
	denyKeyMutation("PATCH", lookupAddress, `{"rank_code":9}`, nil)
	denyKeyMutation("PATCH", source+"("+lookup+"="+f.id(5)+",title='new')", `{"rank_code":9}`, http.Header{"If-None-Match": {"*"}})
	denyKeyMutation("DELETE", lookupAddress, "", nil)
	denyKeyMutation("PUT", lookupAddress+"/rank_code", `{"value":9}`, nil)
	if n := decode(get(lookupAddress+"?$select=rank_code", "admin", 200))["rank_code"]; n != float64(8) {
		t.Fatalf("denied mutation changed rank: %v", n)
	}
	media, body = changesetBody(t, "PATCH "+row+" HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n"+`{"rank_code":10}`, changeDelete(lookupAddress))
	bh, br = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, changes := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(br))})
	if ok || len(changes) != 1 || changes[0].status != 400 || !strings.Contains(changes[0].body, "Invalid or unsupported alternate key.") {
		t.Fatalf("owned key mutation changeset %+v", changes)
	}
	if n := decode(get(lookupAddress+"?$select=rank_code", "admin", 200))["rank_code"]; n != float64(8) {
		t.Fatalf("failed changeset changed rank: %v", n)
	}
	request("PATCH", row, "admin", `{"rank_code":7}`, 204, http.Header{"If-Match": {"*"}})
	exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1 AND logical_name='rank_code'`, f.childTable)
	request("PUT", row+"/"+lookup, "admin", `{"value":null}`, 400, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE id=$1`, f.relationship)
	request("PATCH", row, "admin", `{"parent@odata.bind":"other_owned_read_rows(`+f.id(5)+`)"}`, 404, http.Header{"If-Match": {"*"}})
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, f.childTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true,allow_update=false,allow_create=false,allow_delete=false WHERE table_id=$1`, f.childTable)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2`, f.directRole, f.childSet)
	// A genuine single-member lookup key with native uniqueness is also
	// supported; preserve the other fixture edges after the test.
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=NULL WHERE id NOT IN ($1,$2)`, f.id(1), f.id(5))
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_single_lookup_key UNIQUE(parent_lookup)`)
	const singleID = "df27e30a-25f0-4cb9-b264-d38aad7e5228"
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'owned_single_lookup','OwnedSingleLookup',4)`, singleID, f.childTable)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) VALUES($1,$2,$3,1)`, singleID, f.childTable, f.lookup)
	defer func() {
		exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, singleID)
		exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT IF EXISTS owned_single_lookup_key`)
	}()
	single := source + "(" + lookup + "=" + f.id(4) + ")"
	assertLookup(single, "reader", f.id(4), "outside", prefs)
	// A read-only lookup key can address a different collection relation.
	// Its next link must be canonical and cannot change source when the
	// lookup key is later renamed, nor survive a loss of source access.
	const bridgeMetadata = "df27e30a-25f0-4cb9-b264-d38aad7e5229"
	exec(`CREATE TABLE record_data.owned_key_bridge(source_id uuid REFERENCES record_data.owned_read_rows(id),target_id uuid REFERENCES record_data.other_owned_read_rows(id),PRIMARY KEY(source_id,target_id))`)
	exec(`INSERT INTO record_data.owned_key_bridge VALUES($1,$2),($1,$3)`, f.id(1), f.id(4), f.id(5))
	exec(`INSERT INTO catalog_many_to_many_relationships(id,schema_name,entity1_table_id,entity2_table_id,entity1_intersect_attribute,entity2_intersect_attribute,entity1_navigation,entity2_navigation,intersect_entity_name,allow_record_navigation,allow_owned_read)
		VALUES($1,'OwnedKeyBridge',$2,$3,'source_id','target_id','keyParents','keyChildren','owned_key_bridge',true,true)`, bridgeMetadata, f.childTable, f.parentTable)
	defer func() {
		exec(`DELETE FROM catalog_many_to_many_relationships WHERE id=$1`, bridgeMetadata)
		exec(`DROP TABLE record_data.owned_key_bridge`)
	}()
	page := decode(get(single+"/keyParents?$select=title&$orderby=title", "reader", 200, "odata.maxpagesize=1"))
	next := page["@odata.nextLink"].(string)
	if page["value"].([]any)[0].(map[string]any)["title"] != "other-parent" || !strings.HasPrefix(next, row+"/keyParents?") {
		t.Fatalf("lookup-key related page %v", page)
	}
	expansion := decode(get(single+"?$expand="+url.QueryEscape("keyParents($select=title;$orderby=title)"), "reader", 200, "odata.maxpagesize=1"))
	if expansion["keyParents@odata.nextLink"] != next {
		t.Fatalf("lookup-key expanded link %v", expansion)
	}
	// Remove the key value from the addressed row. The old key no
	// longer resolves; the continuation still refers to the same GUID.
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=NULL WHERE id=$1`, f.id(1))
	get(single, "reader", 404)
	if values := decode(get(next, "reader", 200))["value"].([]any); len(values) != 1 || values[0].(map[string]any)["title"] != "outside" {
		t.Fatalf("canonical continuation %v", values)
	}
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, f.id(4), f.id(1))
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, adminID, f.id(1))
	get(single, "reader", 404)
	get(single+"/"+lookup, "reader", 404)
	get(next, "reader", 404)
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, readerID, f.id(1))
	get(single, "reader", 200)
	exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, singleID)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_single_lookup_key`)
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id IN ($2,$1,$3,$4,$5)`, f.id(4), f.id(2), f.id(6), f.id(7), f.id(8))
}
