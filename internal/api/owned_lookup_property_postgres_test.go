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
	get(lookupAddress, "admin", 400)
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
	get(source+"/$count?$filter="+url.QueryEscape(lookup+" eq "+f.id(4)), "reader", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'parent_lookup','read')`, f.directRole, f.childSet)
	assertLookup(row, "reader", f.id(4), "", prefs)
	// A target share alone does not confer target table or field Read.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	assertLookup(row, "reader", f.id(4), "", prefs)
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
	media, body := batchBody(t, "GET "+row+query+" HTTP/1.1\r\nPrefer: "+prefs+"\r\n\r\n", batchGET(row+"/"+lookup+"/$value"))
	bh, br := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(br)))
	if len(results) != 2 || results[0].status != 200 || decode(results[0].body)[lookup] != f.id(4) || decode(results[0].body)[nameTerm] != "outside" || results[1].status != 200 || results[1].body != f.id(4) {
		t.Fatalf("lookup batch %+v", results)
	}
	// Malformed target ownership removes only the label, even for admin.
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=NULL WHERE id=$1`, f.id(4))
	assertLookup(row, "admin", f.id(4), "", prefs)
	get(parent, "admin", 404)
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
	assertCSDL(false)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_read_rows_parent_lookup_fkey FOREIGN KEY(parent_lookup) REFERENCES record_data.other_owned_read_rows(id)`)
	// Both mixed ownership orientations. The source grant is independent
	// of target access and the alternate-key/mutation gates stay closed.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false WHERE table_id=$1`, f.parentTable)
	get(row+"/"+lookup, "admin", 500)
	assertCSDL(false)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, f.parentTable)
	assertLookup(row, "reader", f.id(4), "", prefs)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, f.parentTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, f.parentTable)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2`, f.directRole, parentSet)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false,allow_update=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, f.childTable)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2`, f.directRole, f.childSet)
	assertLookup(row, "reader", f.id(4), "", prefs)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.parentTable, f.id(4), readerID)
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	get(lookupAddress, "admin", 400)
	request("PATCH", lookupAddress, "admin", `{"title":"changed"}`, 400, http.Header{"If-Match": {"*"}})
	request("PUT", row+"/"+lookup, "admin", `{"value":null}`, 400, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE id=$1`, f.relationship)
	request("PATCH", row, "admin", `{"parent@odata.bind":"other_owned_read_rows(`+f.id(5)+`)"}`, 404, http.Header{"If-Match": {"*"}})
	assertLookup(row, "reader", f.id(4), "outside", prefs)
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, f.childTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true,allow_update=false WHERE table_id=$1`, f.childTable)
}
