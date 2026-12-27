package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Resolve an existing row by the canonical GUID alias rather than its
// navigation name or physical FK, preserving physical addressing members.
func testLookupAlternateKeys(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, origin, anchorTable, anchorID, role string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const targetTable = "28596acc-1c8f-441f-b1e6-c902338889d1"
	const sourceTable = "28596acc-1c8f-441f-b1e6-c902338889d2"
	const anchorAttr = "28596acc-1c8f-441f-b1e6-c902338889d3"
	const linkedAttr = "28596acc-1c8f-441f-b1e6-c902338889d4"
	const singleKey = "28596acc-1c8f-441f-b1e6-c902338889d5"
	const mixedKey = "28596acc-1c8f-441f-b1e6-c902338889d6"
	const targetID = "28596acc-1c8f-441f-b1e6-c902338889d7"
	const sourceID = "28596acc-1c8f-441f-b1e6-c902338889d8"
	const missing = "28596acc-1c8f-441f-b1e6-c902338889d9"
	const optionalAttr = "28596acc-1c8f-441f-b1e6-c902338889da"
	const linkedKey = "28596acc-1c8f-441f-b1e6-c902338889db"
	const manyRel = "28596acc-1c8f-441f-b1e6-c902338889dc"
	const selfAttr = "28596acc-1c8f-441f-b1e6-c902338889dd"
	const selfKey = "28596acc-1c8f-441f-b1e6-c902338889de"
	const newAnchor = "28596acc-1c8f-441f-b1e6-c902338889df"
	const batchAnchor = "28596acc-1c8f-441f-b1e6-c902338889e0"
	const dualKey = "28596acc-1c8f-441f-b1e6-c902338889e1"
	defer func() {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity IN ('lookup_key_rows','lookup_key_refs')`, role)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='lookup_key_rows'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation IN ('read','appendto')`, role)
		exec(`DELETE FROM catalog_many_to_many_relationships WHERE id=$1`, manyRel)
		exec(`DROP TABLE IF EXISTS record_data.lookup_key_edges`)
		exec(`DELETE FROM catalog_entity_keys WHERE table_id IN ($1,$2)`, targetTable, sourceTable)
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE referencing_attribute_id IN ($1,$2,$3,$4)`, anchorAttr, linkedAttr, optionalAttr, selfAttr)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id IN ($1,$2,$3,$4)`, anchorAttr, linkedAttr, optionalAttr, selfAttr)
		exec(`DELETE FROM catalog_record_routes WHERE table_id IN ($1,$2)`, targetTable, sourceTable)
		exec(`DELETE FROM catalog_attributes WHERE table_id IN ($1,$2)`, targetTable, sourceTable)
		exec(`DELETE FROM catalog_tables WHERE id IN ($1,$2)`, targetTable, sourceTable)
		exec(`DROP TABLE IF EXISTS record_data.lookup_key_refs,record_data.lookup_key_rows`)
		exec(`DROP FUNCTION IF EXISTS record_data.fixture_lookup_key_rename()`)
		exec(`DROP FUNCTION IF EXISTS record_data.fixture_lookup_key_no_assign()`)
		exec(`DELETE FROM record_data.navigation_parents WHERE id IN ($1,$2)`, newAnchor, batchAnchor)
	}()
	exec(`CREATE TABLE record_data.lookup_key_rows(id uuid PRIMARY KEY,code text NOT NULL,anchor_lookup uuid UNIQUE REFERENCES record_data.navigation_parents(id),UNIQUE(anchor_lookup,code),optional_lookup uuid REFERENCES record_data.navigation_parents(id),note text,_ldv_version uuid NOT NULL DEFAULT gen_random_uuid())`)
	exec(`CREATE TABLE record_data.lookup_key_refs(id uuid PRIMARY KEY,title text NOT NULL,linked_lookup uuid REFERENCES record_data.lookup_key_rows(id))`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.lookup_key_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`INSERT INTO record_data.lookup_key_rows(id,code,anchor_lookup) VALUES($1,'north',$2)`, targetID, anchorID)
	exec(`INSERT INTO record_data.lookup_key_refs VALUES($1,'source',NULL)`, sourceID)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name) VALUES
        ($1,'lookup_key_row','LookupKeyRow','lookup_key_rows','id','code','OrganizationOwned','lookup_key_rows'),
        ($2,'lookup_key_ref','LookupKeyRef','lookup_key_refs','id','title','OrganizationOwned','lookup_key_refs')`, targetTable, sourceTable)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id) VALUES
        (gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true),
        (gen_random_uuid(),$1,'code','Code','String',false),
        (gen_random_uuid(),$1,'note','Note','String',false),
        (gen_random_uuid(),$2,'id','Id','Uniqueidentifier',true),
        (gen_random_uuid(),$2,'title','Title','String',false),
        ($3,$1,'anchor_lookup','AnchorLookup','Lookup',false),
        ($4,$2,'linked_lookup','LinkedLookup','Lookup',false),
        ($5,$1,'optional_lookup','OptionalLookup','Lookup',false)`, targetTable, sourceTable, anchorAttr, linkedAttr, optionalAttr)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=true WHERE id IN ($1,$2,$3)`, anchorAttr, linkedAttr, optionalAttr)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE (table_id=$1 AND logical_name IN ('code','note')) OR (table_id=$2 AND logical_name='title')`, targetTable, sourceTable)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_create,allow_update,allow_delete,emit_version) VALUES
        ($1,'lookup_key_rows',true,true,true,true),($2,'lookup_key_refs',true,true,false,false)`, targetTable, sourceTable)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$3),($2,'Lookup',$4),($5,'Lookup',$3)`, anchorAttr, linkedAttr, anchorTable, targetTable, optionalAttr)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reference_write,allow_reference_create)
        VALUES(gen_random_uuid(),'LookupKeyAnchor',$1,$3,'keyRows','anchorRecord',true,false,false),
              (gen_random_uuid(),'LookupKeyReference',$2,$4,'keyRefs','keyRow',true,true,true),
              (gen_random_uuid(),'LookupKeyOptional',$5,$3,'optionalKeyRows','optionalRecord',true,true,false)`, anchorAttr, linkedAttr, anchorTable, targetTable, optionalAttr)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$3,'anchor_key','AnchorKey',1),($2,$3,'anchor_code','AnchorCode',2)`, singleKey, mixedKey, targetTable)
	exec(`INSERT INTO catalog_entity_key_attributes VALUES($1,$3,$4,1),($2,$3,$4,1)`, singleKey, mixedKey, targetTable, anchorAttr)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,2 FROM catalog_attributes WHERE table_id=$2 AND logical_name='code'`, mixedKey, targetTable)
	rows := base + "lookup_key_rows"
	alias := rows + "(_anchor_lookup_value=" + anchorID + ")"
	composite := rows + "(code='north',_anchor_lookup_value=" + strings.ToUpper(anchorID) + ")"
	absent := rows + "(_anchor_lookup_value=" + missing + ")"
	request("GET", alias, "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_rows','read','global')`, role)
	for _, path := range []string{alias, composite} {
		_, raw := request("GET", path+"?$select=code,_anchor_lookup_value", "reader", "", 200, nil)
		var r map[string]any
		if err := json.Unmarshal([]byte(raw), &r); err != nil || r["id"] != targetID || r["code"] != "north" || r["_anchor_lookup_value"] != anchorID {
			t.Fatalf("lookup key projection: %s", raw)
		}
	}
	h, raw := request("GET", composite+"/_anchor_lookup_value", "reader", "", 200, nil)
	assertJSONProperty(t, h, raw, "$metadata#lookup_key_rows("+targetID+")/_anchor_lookup_value", anchorID)
	_, raw = request("GET", alias+"/code/$value", "reader", "", 200, nil)
	if raw != "north" {
		t.Fatalf("lookup alternate raw property: %s", raw)
	}
	request("GET", absent, "reader", "", 404, nil)
	request("GET", rows+"(_anchor_lookup_value='"+anchorID+"')", "reader", "", 400, nil)
	request("GET", rows+"(anchor_lookup="+anchorID+")", "reader", "", 400, nil)
	request("GET", rows+"(_anchorrecord_value="+anchorID+")", "reader", "", 400, nil)
	request("GET", rows+"(_anchor_lookup_value="+anchorID+",code='wrong')", "reader", "", 404, nil)
	request("GET", rows+"(_anchor_lookup_value="+anchorID+",code='north',id='x')", "reader", "", 400, nil)
	request("GET", alias+"/anchorRecord", "reader", "", 403, nil)
	request("GET", alias+"?$expand=anchorRecord", "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'navigation_parents','read','global')`, role)
	request("GET", alias+"/anchorRecord?$select=title", "reader", "", 200, nil)
	request("GET", alias+"?$expand=anchorRecord($select=title)", "reader", "", 200, nil)
	// An annotated source read must refresh the target display name even
	// if the source version has not changed.
	lookupPref := `odata.include-annotations="` + formattedTerm + `"`
	anchorLabel := "_anchor_lookup_value@" + formattedTerm
	lookupSelect := alias + "?$select=code,_anchor_lookup_value"
	h, raw = request("GET", lookupSelect, "reader", "", 200, nil, lookupPref)
	var display map[string]any
	if err := json.Unmarshal([]byte(raw), &display); err != nil || display[anchorLabel] != "Navigation target" || h.Get("ETag") == "" {
		t.Fatalf("alternate lookup formatted: %s", raw)
	}
	sourceTag := h.Get("ETag")
	exec(`UPDATE record_data.navigation_parents SET title='Renamed anchor' WHERE id=$1`, anchorID)
	h, raw = request("GET", lookupSelect, "reader", "", 200, http.Header{"If-None-Match": {sourceTag}}, lookupPref)
	if err := json.Unmarshal([]byte(raw), &display); err != nil || display[anchorLabel] != "Renamed anchor" || h.Get("ETag") != sourceTag {
		t.Fatalf("renamed lookup formatted: %s", raw)
	}
	exec(`UPDATE record_data.navigation_parents SET title='Navigation target' WHERE id=$1`, anchorID)
	media, readBody := batchBody(t, "GET "+lookupSelect+" HTTP/1.1\r\nPrefer: "+lookupPref+"\r\n\r\n", batchGET(lookupSelect))
	h, readBody = request("POST", base+"$batch", "reader", readBody, 200, http.Header{"Content-Type": {media}})
	parts := readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(readBody)))
	if len(parts) != 2 || parts[0].status != 200 || !strings.Contains(parts[0].body, anchorLabel) || parts[1].status != 200 || strings.Contains(parts[1].body, anchorLabel) {
		t.Fatalf("lookup annotation inner batch: %+v", parts)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='read'`, role)
	h, raw = request("GET", lookupSelect, "reader", "", 200, http.Header{"If-None-Match": {sourceTag}}, lookupPref)
	if strings.Contains(raw, anchorLabel) || strings.Contains(raw, "Navigation target") || h.Get("ETag") != sourceTag {
		t.Fatalf("revoked lookup label on conditional read: %s", raw)
	}

	// Update-only operations require independent Read and Write, and
	// preserve the exact physical key even if a navigation has a different
	// name. The create binding opt-in is still off for both creating paths.
	match := http.Header{"If-Match": []string{"*"}}
	request("PATCH", alias, "reader", `{"note":"denied"}`, 403, match)
	request("DELETE", alias, "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_rows','write','global')`, role)
	request("PATCH", absent, "reader", `{"note":"missing"}`, 404, match)
	h, _ = request("GET", composite, "reader", "", 200, nil)
	oldTag := h.Get("ETag")
	if oldTag == "" {
		t.Fatal("missing version on lookup-key row")
	}
	request("PATCH", composite, "reader", `{"note":"updated"}`, 204, http.Header{"If-Match": []string{oldTag}})
	request("PATCH", alias, "reader", `{"note":"stale"}`, 412, http.Header{"If-Match": []string{oldTag}})
	request("PUT", alias+"/note", "reader", `{"value":"property"}`, 204, nil)
	request("DELETE", alias+"/note", "reader", "", 204, nil)
	request("PATCH", alias, "reader", `{"code":"changed"}`, 204, match)
	request("GET", composite, "reader", "", 404, nil)
	request("PATCH", alias, "reader", `{"code":"north"}`, 204, match)
	request("PATCH", composite, "admin", `{"code":"changed"}`, 400, match)
	request("PUT", composite+"/code", "admin", `{"value":"changed"}`, 400, nil)
	request("DELETE", composite+"/code", "admin", "", 400, nil)
	request("PATCH", alias, "admin", `{"code":"changed"}`, 404, nil)
	request("PATCH", alias, "admin", `{"code":"changed"}`, 404, http.Header{"If-None-Match": []string{"*"}})
	request("PATCH", alias, "admin", `{"_anchor_lookup_value":"`+anchorID+`"}`, 400, match)
	// Enable the navigation write route so these are key-immutability
	// failures, not accidental rejections by the disabled route.
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE referencing_attribute_id=$1`, anchorAttr)
	anchorRef := origin + base + "navigation_parents(" + anchorID + ")"
	request("PATCH", alias, "admin", `{"anchorRecord":null}`, 400, match)
	request("PATCH", alias, "admin", `{"anchorRecord@odata.bind":"`+anchorRef+`"}`, 400, match)
	request("PUT", alias+"/anchorRecord/$ref", "admin", `{"@odata.id":"`+anchorRef+`"}`, 400, nil)
	request("DELETE", alias+"/anchorRecord/$ref", "admin", "", 400, nil)
	// A distinct physical relationship may be edited from the same key
	// address, but existing endpoint authorization must still apply.
	request("PUT", alias+"/optionalRecord/$ref", "reader", `{"@odata.id":"`+anchorRef+`"}`, 403, nil)
	request("PUT", composite+"/optionalRecord/$ref", "admin", `{"@odata.id":"`+anchorRef+`"}`, 204, nil)
	_, raw = request("GET", alias+"/_optional_lookup_value/$value", "reader", "", 200, nil)
	if raw != anchorID {
		t.Fatalf("non-key lookup mutation: %s", raw)
	}
	_, raw = request("GET", composite+"?$select=_anchor_lookup_value,_optional_lookup_value", "admin", "", 200, nil, lookupPref)
	display = map[string]any{}
	if err := json.Unmarshal([]byte(raw), &display); err != nil || display[anchorLabel] != "Navigation target" || display["_optional_lookup_value@"+formattedTerm] != "Navigation target" {
		t.Fatalf("same target grouped display: %s", raw)
	}
	identityPref := `odata.include-annotations="` + associatedNavigationTerm + "," + lookupLogicalNameTerm + `"`
	identitySelect := composite + "?$select=_anchor_lookup_value,_optional_lookup_value"
	_, raw = request("GET", identitySelect, "reader", "", 200, nil, identityPref)
	display = map[string]any{}
	if err := json.Unmarshal([]byte(raw), &display); err != nil || display["_anchor_lookup_value@"+associatedNavigationTerm] != "anchorRecord" || display["_optional_lookup_value@"+associatedNavigationTerm] != "optionalRecord" || display["_anchor_lookup_value@"+lookupLogicalNameTerm] != "navigation_parent" || display[anchorLabel] != nil {
		t.Fatalf("ordinary lookup identities: %s", raw)
	}
	// An ambiguous navigation name cannot become a guessed annotation.
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='anchorRecord' WHERE referencing_attribute_id=$1`, optionalAttr)
	_, raw = request("GET", identitySelect, "reader", "", 200, nil, identityPref)
	if strings.Contains(raw, associatedNavigationTerm) || strings.Contains(raw, lookupLogicalNameTerm) || !strings.Contains(raw, anchorID) {
		t.Fatalf("ambiguous navigation identity: %s", raw)
	}
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='optionalRecord' WHERE referencing_attribute_id=$1`, optionalAttr)

	// A schema-only navigation rename is visible even though the source
	// row token stays unchanged.
	h, _ = request("GET", identitySelect, "reader", "", 200, nil, identityPref)
	identityTag := h.Get("ETag")
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='renamedAnchor' WHERE referencing_attribute_id=$1`, anchorAttr)
	h, raw = request("GET", identitySelect, "reader", "", 200, http.Header{"If-None-Match": {identityTag}}, identityPref)
	if !strings.Contains(raw, "renamedAnchor") || h.Get("ETag") != identityTag {
		t.Fatalf("identity annotation refresh: %s", raw)
	}
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='anchorRecord' WHERE referencing_attribute_id=$1`, anchorAttr)
	identityMedia, identityBody := batchBody(t, "GET "+identitySelect+" HTTP/1.1\r\nPrefer: "+identityPref+"\r\n\r\n", batchGET(identitySelect))
	h, identityBody = request("POST", base+"$batch", "reader", identityBody, 200, http.Header{"Content-Type": {identityMedia}})
	identityParts := readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(identityBody)))
	if len(identityParts) != 2 || identityParts[0].status != 200 || !strings.Contains(identityParts[0].body, associatedNavigationTerm) || strings.Contains(identityParts[0].body, formattedTerm) || identityParts[1].status != 200 || strings.Contains(identityParts[1].body, associatedNavigationTerm) {
		t.Fatalf("identity preference batch isolation: %+v", identityParts)
	}
	request("DELETE", composite+"/optionalRecord/$ref", "admin", "", 204, nil)
	// Even reviewed migration-side triggers cannot silently move the
	// existing composite identity during an update-only request.
	exec(`CREATE FUNCTION record_data.fixture_lookup_key_rename() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.note='rename' THEN NEW.code='renamed'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER fixture_lookup_key_rename BEFORE UPDATE ON record_data.lookup_key_rows
		FOR EACH ROW EXECUTE FUNCTION record_data.fixture_lookup_key_rename()`)
	request("PATCH", composite, "admin", `{"note":"rename"}`, 500, match)
	request("GET", composite, "reader", "", 200, nil)
	request("GET", rows+"(code='renamed',_anchor_lookup_value="+anchorID+")", "reader", "", 404, nil)
	exec(`DROP TRIGGER fixture_lookup_key_rename ON record_data.lookup_key_rows`)

	// The invalid second member rolls back the preceding scalar update.
	patch := func(body string) string {
		return "PATCH " + composite + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + body
	}
	batch := func(success bool, status int, ops ...string) {
		t.Helper()
		media, body := changesetBody(t, ops...)
		h, raw := request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": []string{media}})
		ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
		if ok != success || len(results) == 0 || results[len(results)-1].status != status {
			t.Fatalf("lookup-key changeset: %+v", results)
		}
	}
	batch(false, 400, patch(`{"note":"rolled back"}`), patch(`{"anchorRecord":null}`))
	_, raw = request("GET", alias+"?$select=note", "reader", "", 200, nil)
	var unchanged map[string]any
	if err := json.Unmarshal([]byte(raw), &unchanged); err != nil || unchanged["note"] != nil {
		t.Fatalf("lookup-key changeset did not roll back: %s", raw)
	}
	batch(true, 204, patch(`{"note":"committed"}`))
	_, raw = request("GET", alias+"/note/$value", "reader", "", 200, nil)
	if raw != "committed" {
		t.Fatalf("lookup-key changeset did not commit: %s", raw)
	}
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE id=$1`, anchorAttr)
	request("GET", alias, "reader", "", 403, nil)
	request("GET", alias, "admin", "", 400, nil)
	request("PATCH", alias, "admin", `{"note":"denied"}`, 400, match)
	request("DELETE", alias, "reader", "", 403, nil)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE id=$1`, anchorAttr)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=false WHERE id=$1`, anchorAttr)
	request("GET", alias, "admin", "", 400, nil)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=true WHERE id=$1`, anchorAttr)
	exec(`ALTER TABLE record_data.lookup_key_rows DROP CONSTRAINT lookup_key_rows_anchor_lookup_key`)
	request("GET", alias, "admin", "", 500, nil)
	request("PATCH", alias, "admin", `{"note":"inactive"}`, 500, match)
	request("GET", composite, "reader", "", 200, nil)
	exec(`ALTER TABLE record_data.lookup_key_rows ADD UNIQUE(anchor_lookup)`)
	// Single-valued reference target resolution locates the existing row in
	// the same authorized mutation transaction. The target's own anchor
	// is not expanded, and target Read and Append To are independent grants.
	src := base + "lookup_key_refs(" + sourceID + ")"
	refBody := `{"@odata.id":"` + origin + alias + `"}`
	request("PUT", src+"/keyRow/$ref", "reader", refBody, 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_refs','read','global'),($1,'lookup_key_refs','write','global'),($1,'lookup_key_refs','create','global'),($1,'lookup_key_refs','append','global')`, role)
	request("PUT", src+"/keyRow/$ref", "reader", refBody, 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_rows','appendto','global')`, role)
	request("PUT", src+"/keyRow/$ref", "reader", refBody, 204, nil)
	_, raw = request("GET", src+"/_linked_lookup_value/$value", "reader", "", 200, nil)
	if raw != targetID {
		t.Fatalf("resolved reference: %s", raw)
	}
	request("DELETE", src+"/keyRow/$ref", "reader", "", 204, nil)
	bind := `{"keyRow@odata.bind":"` + strings.TrimPrefix(composite, base) + `"}`
	request("PATCH", src, "reader", bind, 204, match)
	_, raw = request("GET", src+"/_linked_lookup_value/$value", "reader", "", 200, nil)
	if raw != targetID {
		t.Fatalf("resolved binding: %s", raw)
	}
	exec(`INSERT INTO role_grants VALUES($1,'navigation_parents','read','global')`, role)
	_, raw = request("GET", src+"/keyRow?$select=_anchor_lookup_value", "reader", "", 200, nil, lookupPref)
	if !strings.Contains(raw, anchorLabel) || !strings.Contains(raw, "Navigation target") {
		t.Fatalf("lookup label in navigation: %s", raw)
	}
	_, raw = request("GET", src+"?$expand=keyRow($select=_anchor_lookup_value)", "reader", "", 200, nil, lookupPref)
	if !strings.Contains(raw, anchorLabel) || !strings.Contains(raw, "Navigation target") {
		t.Fatalf("lookup label in expanded record: %s", raw)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='read'`, role)
	h, _ = request("POST", base+"lookup_key_refs", "reader", `{"title":"created","keyRow@odata.bind":"`+strings.TrimPrefix(alias, base)+`"}`, 204, nil)
	_, raw = request("GET", h.Get("OData-EntityId")+"/_linked_lookup_value/$value", "reader", "", 200, nil)
	if raw != targetID {
		t.Fatalf("resolved create binding: %s", raw)
	}
	// Reverse collection reference mutation through a lookup-key parent
	// and through a distinct lookup-key child. Disable implicit key rename
	// regardless of whether the child is addressed by body, $id or segment.
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reverse_navigation=true,allow_reverse_reference_write=true WHERE referencing_attribute_id IN ($1,$2,$3)`, anchorAttr, linkedAttr, optionalAttr)
	postRef := func(path, target, who string, status int) {
		request("POST", path+"/$ref", who, `{"@odata.id":"`+origin+target+`"}`, status, nil)
	}
	queryRef := func(path, target string) string {
		return path + "/$ref?$id=" + url.QueryEscape(origin+target)
	}
	anchorPath := base + "navigation_parents(" + anchorID + ")"
	optionalReverse := anchorPath + "/optionalKeyRows"
	postRef(optionalReverse, composite, "reader", 403)
	postRef(optionalReverse, composite, "admin", 204)
	_, raw = request("GET", alias+"/_optional_lookup_value/$value", "reader", "", 200, nil)
	if raw != anchorID {
		t.Fatalf("reverse non-key lookup assignment: %s", raw)
	}
	request("DELETE", queryRef(optionalReverse, composite), "admin", "", 204, nil)
	postRef(anchorPath+"/keyRows", alias, "admin", 400)
	request("DELETE", queryRef(anchorPath+"/keyRows", alias), "admin", "", 400, nil)
	request("DELETE", anchorPath+"/keyRows(_anchor_lookup_value="+anchorID+")/$ref", "admin", "", 400, nil)
	request("GET", alias, "reader", "", 200, nil)

	// A lookup-key parent can also address its children through the
	// normal reverse path. Preserve the parent version.
	exec(`DELETE FROM record_data.lookup_key_refs WHERE id<>$1`, sourceID)
	h, _ = request("GET", alias, "reader", "", 200, nil)
	parentTag := h.Get("ETag")
	request("DELETE", alias+"/keyRefs("+sourceID+")/$ref", "reader", "", 204, nil)
	postRef(composite+"/keyRefs", src, "reader", 204)
	_, raw = request("GET", src+"/_linked_lookup_value/$value", "reader", "", 200, nil)
	if raw != targetID {
		t.Fatalf("reverse lookup-key parent: %s", raw)
	}

	// Now declare a second table's own lookup key. Both directions of
	// a pure N:N association must accept private GUID resolution without
	// changing either endpoint's lookup value.
	exec(`ALTER TABLE record_data.lookup_key_refs ADD UNIQUE(linked_lookup)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'linked_key','LinkedKey',1)`, linkedKey, sourceTable)
	exec(`INSERT INTO catalog_entity_key_attributes VALUES($1,$2,$3,1)`, linkedKey, sourceTable, linkedAttr)
	linkedAlias := base + "lookup_key_refs(_linked_lookup_value=" + targetID + ")"
	request("GET", linkedAlias, "reader", "", 200, nil)
	postRef(alias+"/keyRefs", linkedAlias, "reader", 400)
	request("DELETE", queryRef(alias+"/keyRefs", linkedAlias), "reader", "", 400, nil)
	exec(`CREATE TABLE record_data.lookup_key_edges(left_id uuid NOT NULL REFERENCES record_data.lookup_key_rows(id), right_id uuid NOT NULL REFERENCES record_data.lookup_key_refs(id),UNIQUE(left_id,right_id))`)
	exec(`INSERT INTO catalog_many_to_many_relationships VALUES($1,'LookupKeyMany',$2,$3,'left_id','right_id','manyKeyRefs','manyKeyRows','lookup_key_edges',true,true)`, manyRel, targetTable, sourceTable)
	manyForward, manyReverse := composite+"/manyKeyRefs", linkedAlias+"/manyKeyRows"
	queryCount := func(path, who, want string) {
		t.Helper()
		_, raw := request("GET", path+"/$count", who, "", 200, nil)
		if raw != want {
			t.Fatalf("collection count %s: %s; want %s", path, raw, want)
		}
	}
	postRef(manyForward, linkedAlias, "reader", 403)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_rows','append','global'),($1,'lookup_key_refs','appendto','global')`, role)
	postRef(manyForward, linkedAlias, "reader", 204)
	queryCount(manyForward, "reader", "1")
	queryCount(manyReverse, "reader", "1")
	postRef(manyReverse, alias, "reader", 204)
	queryCount(manyForward, "reader", "1")
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='lookup_key_refs' AND operation='appendto'`, role)
	request("DELETE", queryRef(manyReverse, alias), "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_refs','appendto','global')`, role)
	request("DELETE", manyReverse+"(_anchor_lookup_value="+anchorID+")/$ref", "reader", "", 204, nil)
	queryCount(manyForward, "reader", "0")
	postRef(manyReverse, alias, "reader", 204)
	request("DELETE", queryRef(manyForward, linkedAlias), "reader", "", 204, nil)
	queryCount(manyReverse, "reader", "0")
	postRef(manyForward, base+"lookup_key_refs(_linked_lookup_value="+missing+")", "reader", 404)
	postRef(absent+"/manyKeyRefs", linkedAlias, "reader", 404)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE id=$1`, linkedAttr)
	postRef(manyForward, linkedAlias, "reader", 403)
	postRef(manyForward, linkedAlias, "admin", 400)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE id=$1`, linkedAttr)
	exec(`ALTER TABLE record_data.lookup_key_refs DROP CONSTRAINT lookup_key_refs_linked_lookup_key`)
	postRef(manyForward, linkedAlias, "reader", 500)
	exec(`ALTER TABLE record_data.lookup_key_refs ADD UNIQUE(linked_lookup)`)
	// Atomic collection changesets must not leak an edge when the second
	// operation would rename the child's addressing lookup.
	postLine := func(path, target string) string {
		return "POST " + path + "/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + `{"@odata.id":"` + origin + target + `"}`
	}
	batch(false, 400, postLine(manyForward, linkedAlias), postLine(alias+"/keyRefs", linkedAlias))
	queryCount(manyForward, "reader", "0")
	batch(true, 204, postLine(manyForward, linkedAlias))
	queryCount(manyReverse, "reader", "1")
	batch(true, 204, "DELETE "+manyReverse+"(_anchor_lookup_value="+anchorID+")/$ref HTTP/1.1\r\n\r\n")
	queryCount(manyForward, "reader", "0")
	h, _ = request("GET", alias, "reader", "", 200, nil)
	if h.Get("ETag") != parentTag {
		t.Fatal("collection mutation changed the non-mutated parent identity or version")
	}
	// Self-reverse mutation can otherwise rename the parent's addressing
	// member when source and GUID-addressed child are the same row.
	exec(`ALTER TABLE record_data.lookup_key_refs ADD COLUMN self_lookup uuid UNIQUE REFERENCES record_data.lookup_key_refs(id)`)
	exec(`UPDATE record_data.lookup_key_refs SET self_lookup=id WHERE id=$1`, sourceID)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_lookup_property_read) VALUES($1,$2,'self_lookup','SelfLookup','Lookup',true)`, selfAttr, sourceTable)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, selfAttr, sourceTable)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reference_write,allow_reverse_navigation,allow_reverse_reference_write) VALUES(gen_random_uuid(),'LookupKeySelf',$1,$2,'selfChildren','selfParent',true,true,true,true)`, selfAttr, sourceTable)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'self_key','SelfKey',2)`, selfKey, sourceTable)
	exec(`INSERT INTO catalog_entity_key_attributes VALUES($1,$2,$3,1)`, selfKey, sourceTable, selfAttr)
	selfAlias := base + "lookup_key_refs(_self_lookup_value=" + sourceID + ")"
	postRef(selfAlias+"/selfChildren", src, "admin", 400)
	request("DELETE", selfAlias+"/selfChildren("+sourceID+")/$ref", "admin", "", 400, nil)
	request("GET", selfAlias, "reader", "", 200, nil)
	_, raw = request("GET", selfAlias+"?$select=_self_lookup_value", "reader", "", 200, nil, lookupPref)
	display = map[string]any{}
	if err := json.Unmarshal([]byte(raw), &display); err != nil || display["_self_lookup_value@"+formattedTerm] != "source" {
		t.Fatalf("self lookup formatted label: %s", raw)
	}

	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='lookup_key_rows' AND operation='read'`, role)
	request("PATCH", src, "reader", bind, 403, match)
	request("GET", alias, "reader", "", 403, nil)
	request("PATCH", alias, "reader", `{"note":"denied"}`, 403, match)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_rows','delete','global')`, role)
	request("DELETE", alias, "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_rows','read','global')`, role)
	// Clean up the test's incoming relationships, not the addressed row.
	exec(`DELETE FROM record_data.lookup_key_refs`)
	request("DELETE", absent, "reader", "", 404, nil)
	batch(false, 404, "DELETE "+composite+" HTTP/1.1\r\n\r\n", patch(`{"note":"missing"}`))
	request("GET", alias, "reader", "", 200, nil)
	request("DELETE", composite, "reader", "", 412, http.Header{"If-Match": []string{oldTag}})
	h, _ = request("GET", composite, "reader", "", 200, nil)
	request("DELETE", composite, "reader", "", 204, http.Header{"If-Match": []string{h.Get("ETag")}})
	request("GET", alias, "reader", "", 404, nil)
	request("PATCH", alias, "reader", `{"note":"no insert"}`, 404, match)
	// A conditional create materializes every lookup key member through
	// the normal create-reference gates. No key existence is disclosed
	// until the caller has authorized target access and source privileges.
	create := http.Header{"If-None-Match": []string{"*"}}
	exec(`INSERT INTO record_data.navigation_parents(id,title) VALUES($1,'New anchor'),($2,'Batch anchor')`, newAnchor, batchAnchor)
	newAlias := rows + "(_anchor_lookup_value=" + newAnchor + ")"
	newComposite := rows + "(code='south',_anchor_lookup_value=" + newAnchor + ")"
	request("PATCH", newAlias, "admin", `{"code":"south"}`, 404, create)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_create=true WHERE referencing_attribute_id=$1`, anchorAttr)
	request("PATCH", newAlias, "reader", `{"code":"south"}`, 403, create)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_rows','create','global')`, role)
	request("PATCH", newAlias, "reader", `{"code":"south"}`, 403, create)
	exec(`INSERT INTO role_grants VALUES($1,'navigation_parents','read','global')`, role)
	request("PATCH", newAlias, "reader", `{"code":"south"}`, 403, create)
	exec(`INSERT INTO role_grants VALUES($1,'navigation_parents','appendto','global')`, role)
	for _, g := range [][2]string{{"lookup_key_rows", "read"}, {"lookup_key_rows", "append"}, {"navigation_parents", "read"}, {"navigation_parents", "appendto"}} {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation=$3`, role, g[0], g[1])
		request("PATCH", newAlias, "reader", `{"code":"south"}`, 403, create)
		request("PATCH", absent, "reader", `{"code":"missing"}`, 403, create)
		exec(`INSERT INTO role_grants VALUES($1,$2,$3,'global')`, role, g[0], g[1])
	}
	request("PATCH", absent, "reader", `{"code":"missing"}`, 404, create)
	request("PATCH", newComposite, "reader", `{"code":"wrong"}`, 400, create)
	request("PATCH", newComposite, "reader", `{"_anchor_lookup_value":"`+newAnchor+`"}`, 400, create)
	request("PATCH", newComposite, "reader", `{"anchor_lookup":"`+newAnchor+`"}`, 400, create)
	request("PATCH", newComposite, "reader", `{"anchorRecord@odata.bind":"navigation_parents(`+newAnchor+`)"}`, 400, create)
	request("PATCH", newComposite, "reader", `{"anchorRecord@odata.bind":"navigation_parents(`+anchorID+`)"}`, 400, create)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE id=$1`, anchorAttr)
	request("PATCH", newComposite, "reader", `{}`, 403, create)
	request("PATCH", newComposite, "admin", `{}`, 400, create)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE id=$1`, anchorAttr)
	// A colliding navigation does not let the URL choose an arbitrary FK.
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='anchorRecord' WHERE referencing_attribute_id=$1`, optionalAttr)
	request("PATCH", newComposite, "reader", `{}`, 400, create)
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='optionalRecord' WHERE referencing_attribute_id=$1`, optionalAttr)
	request("GET", newAlias, "reader", "", 404, nil)
	h, _ = request("PATCH", newComposite, "reader", `{"note":"created by composite"}`, 204, create)
	newID := h.Get("OData-EntityId")
	if !strings.HasPrefix(newID, rows+"(") || newID == newComposite {
		t.Fatalf("conditional lookup create identity: %s", newID)
	}
	_, raw = request("GET", newAlias+"?$select=code,_anchor_lookup_value,note", "reader", "", 200, nil)
	var created map[string]any
	if err := json.Unmarshal([]byte(raw), &created); err != nil || created["code"] != "south" || created["_anchor_lookup_value"] != newAnchor || created["note"] != "created by composite" {
		t.Fatalf("conditional lookup create: %s", raw)
	}
	request("PATCH", newComposite, "reader", `{"note":"must not overwrite"}`, 412, create)
	request("PATCH", newAlias, "reader", `{"code":"must not overwrite"}`, 412, create)
	request("PATCH", rows+"(code='different',_anchor_lookup_value="+newAnchor+")", "reader", `{}`, 409, create)
	_, raw = request("GET", newID+"/note/$value", "reader", "", 200, nil)
	if raw != "created by composite" {
		t.Fatalf("conditional retry overwrote row: %s", raw)
	}

	// A single-member lookup key plus normal body fields is also valid
	// without a source Write grant. The earlier row was deleted.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='lookup_key_rows' AND operation='write'`, role)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_create=true WHERE referencing_attribute_id=$1`, optionalAttr)
	request("PATCH", alias, "reader", `{"code":"new north","optionalRecord@odata.bind":"navigation_parents(`+newAnchor+`)"}`, 204, create)
	_, raw = request("GET", alias+"/_optional_lookup_value/$value", "reader", "", 200, nil)
	if raw != newAnchor {
		t.Fatalf("explicit non-key binding: %s", raw)
	}
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_create=false WHERE referencing_attribute_id=$1`, optionalAttr)
	request("GET", alias+"?$select=code", "reader", "", 200, nil)
	exec(`INSERT INTO role_grants VALUES($1,'lookup_key_rows','write','global')`, role)
	// Concurrent single and overlapping composite conditional addresses
	// must not create two rows or return a mutable conflict as success.
	raceAlias := rows + "(_anchor_lookup_value=" + batchAnchor + ")"
	start := make(chan struct{})
	type attempt struct {
		status int
		err    error
	}
	results := make(chan attempt, 2)
	for _, path := range []string{raceAlias, rows + "(code='race',_anchor_lookup_value=" + batchAnchor + ")"} {
		go func(path string) {
			<-start
			req, err := http.NewRequestWithContext(ctx, "PATCH", origin+path, strings.NewReader(`{"code":"race"}`))
			if err != nil {
				results <- attempt{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-None-Match", "*")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- attempt{err: err}
				return
			}
			res.Body.Close()
			results <- attempt{status: res.StatusCode}
		}(path)
	}
	close(start)
	outcomes := map[int]int{}
	for range 2 {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}
		outcomes[got.status]++
	}
	if outcomes[204] != 1 || outcomes[412] != 1 {
		t.Fatalf("concurrent lookup create: %v", outcomes)
	}
	request("DELETE", raceAlias, "reader", "", 204, nil)
	// Multiple lookup members share the reference limits and each requires
	// its own create route. A changeset must not commit a prefix.
	exec(`ALTER TABLE record_data.lookup_key_rows ADD UNIQUE(anchor_lookup,optional_lookup)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'dual_lookup','DualLookup',3)`, dualKey, targetTable)
	exec(`INSERT INTO catalog_entity_key_attributes VALUES($1,$2,$3,1),($1,$2,$4,2)`, dualKey, targetTable, anchorAttr, optionalAttr)
	dualAlias := rows + "(_anchor_lookup_value=" + batchAnchor + ",_optional_lookup_value=" + anchorID + ")"
	request("PATCH", dualAlias, "reader", `{"code":"dual"}`, 404, create)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_create=true WHERE referencing_attribute_id=$1`, optionalAttr)
	line := "PATCH " + dualAlias + " HTTP/1.1\r\nIf-None-Match: *\r\nContent-Type: application/json\r\n\r\n" + `{"code":"dual"}`
	batch(false, 412, line, line)
	request("GET", dualAlias, "reader", "", 404, nil)
	batch(true, 204, line)
	_, raw = request("GET", dualAlias+"?$select=code,_anchor_lookup_value,_optional_lookup_value", "reader", "", 200, nil)
	var dual map[string]any
	if err := json.Unmarshal([]byte(raw), &dual); err != nil || dual["code"] != "dual" || dual["_anchor_lookup_value"] != batchAnchor || dual["_optional_lookup_value"] != anchorID {
		t.Fatalf("multiple implicit lookup bindings: %s", raw)
	}

	// Two GUIDs on the same target route must map to their own names;
	// batching may not conflate the source column or target identity.
	_, raw = request("GET", dualAlias+"?$select=_anchor_lookup_value,_optional_lookup_value", "reader", "", 200, nil, lookupPref)
	display = map[string]any{}
	if err := json.Unmarshal([]byte(raw), &display); err != nil || display[anchorLabel] != "Batch anchor" || display["_optional_lookup_value@"+formattedTerm] != "Navigation target" {
		t.Fatalf("distinct target names in one route: %s", raw)
	}
	_, raw = request("GET", rows+"?$select=_anchor_lookup_value,_optional_lookup_value&$orderby=code", "reader", "", 200, nil, lookupPref)
	var listed struct {
		Value []map[string]any `json:"value"`
	}
	if err := json.Unmarshal([]byte(raw), &listed); err != nil || len(listed.Value) != 3 {
		t.Fatalf("lookup list annotations: %s", raw)
	}
	names := map[string]string{anchorID: "Navigation target", newAnchor: "New anchor", batchAnchor: "Batch anchor"}
	for _, r := range listed.Value {
		for _, field := range []string{"_anchor_lookup_value", "_optional_lookup_value"} {
			if id, ok := r[field].(string); ok && r[field+"@"+formattedTerm] != names[id] {
				t.Fatalf("cross-row lookup display: %s", raw)
			}
		}
	}
	// Unconditional upsert is authorized on both branches before the
	// server checks whether the alias matches an existing row.
	for _, g := range [][2]string{{"lookup_key_rows", "create"}, {"lookup_key_rows", "write"}, {"lookup_key_rows", "read"}, {"lookup_key_rows", "append"}, {"navigation_parents", "read"}, {"navigation_parents", "appendto"}} {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation=$3`, role, g[0], g[1])
		request("PATCH", newAlias, "reader", `{"note":"denied"}`, 403, nil)
		request("PATCH", absent, "reader", `{"code":"missing","note":"denied"}`, 403, nil)
		exec(`INSERT INTO role_grants VALUES($1,$2,$3,'global')`, role, g[0], g[1])
	}
	request("PATCH", absent, "reader", `{"code":"missing"}`, 404, nil)
	request("PATCH", newComposite, "reader", `{"code":"wrong","note":"denied"}`, 400, nil)
	request("PATCH", newComposite, "reader", `{"anchorRecord@odata.bind":"navigation_parents(`+newAnchor+`)","note":"denied"}`, 400, nil)
	request("PATCH", newComposite, "reader", `{"anchorRecord@odata.bind":"navigation_parents(`+anchorID+`)","note":"denied"}`, 400, nil)
	request("PATCH", newComposite, "reader", `{"_anchor_lookup_value":"`+newAnchor+`","note":"denied"}`, 400, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_create=false WHERE referencing_attribute_id=$1`, anchorAttr)
	request("PATCH", newComposite, "reader", `{"note":"disabled create"}`, 404, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_create=true,allow_reference_write=false,allow_reverse_reference_write=false WHERE referencing_attribute_id=$1`, anchorAttr)
	// A URL key is not an UPDATE assignment, even to the same value.
	// The trigger catches any accidental inclusion of the physical FK.
	exec(`CREATE FUNCTION record_data.fixture_lookup_key_no_assign() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'key assigned during update'; END $$`)
	exec(`CREATE TRIGGER fixture_lookup_key_no_assign BEFORE UPDATE OF anchor_lookup ON record_data.lookup_key_rows
		FOR EACH ROW EXECUTE FUNCTION record_data.fixture_lookup_key_no_assign()`)
	h, _ = request("PATCH", newComposite, "reader", `{"code":"south","note":"updated by upsert"}`, 204, nil)
	if h.Get("OData-EntityId") != newID {
		t.Fatalf("lookup upsert renamed identity: %v", h)
	}
	_, raw = request("GET", newID+"/note/$value", "reader", "", 200, nil)
	if raw != "updated by upsert" {
		t.Fatalf("lookup upsert did not update: %s", raw)
	}
	// Non-key explicit bindings require both write and create routes,
	// even on an existing row. The implicit lookup does not require Write.
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_write=false,allow_reverse_reference_write=false WHERE referencing_attribute_id=$1`, optionalAttr)
	nonKeyBind := `{"note":"bound","optionalRecord@odata.bind":"navigation_parents(` + anchorID + `)"}`
	request("PATCH", newComposite, "reader", nonKeyBind, 404, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE referencing_attribute_id=$1`, optionalAttr)
	request("PATCH", newComposite, "reader", nonKeyBind, 204, nil)
	_, raw = request("GET", newID+"/_optional_lookup_value/$value", "reader", "", 200, nil)
	if raw != anchorID {
		t.Fatalf("lookup upsert non-key reference: %s", raw)
	}
	// Multiple implicit members must not be assigned on update.
	exec(`CREATE TRIGGER fixture_lookup_key_no_optional_assign BEFORE UPDATE OF optional_lookup ON record_data.lookup_key_rows FOR EACH ROW EXECUTE FUNCTION record_data.fixture_lookup_key_no_assign()`)
	h, _ = request("GET", dualAlias, "reader", "", 200, nil)
	oldDualTag := h.Get("ETag")
	request("PATCH", dualAlias, "reader", `{"note":"dual update"}`, 204, nil)
	h, _ = request("GET", dualAlias, "reader", "", 200, nil)
	if oldDualTag == h.Get("ETag") {
		t.Fatal("lookup upsert did not refresh version")
	}
	// Create branch from an absent key and a subsequent update in the
	// same changeset. A duplicate bind must roll back an earlier insert.
	request("DELETE", dualAlias, "reader", "", 204, nil)
	upsertLine := func(path, body string) string {
		return "PATCH " + path + " HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + body
	}
	batch(false, 400, upsertLine(dualAlias, `{"code":"dual"}`), upsertLine(dualAlias, `{"optionalRecord@odata.bind":"navigation_parents(`+anchorID+`)"}`))
	request("GET", dualAlias, "reader", "", 404, nil)
	batch(true, 204, upsertLine(dualAlias, `{"code":"dual","note":"inserted"}`), upsertLine(dualAlias, `{"note":"updated in batch"}`))
	_, raw = request("GET", dualAlias+"/note/$value", "reader", "", 200, nil)
	if raw != "updated in batch" {
		t.Fatalf("lookup upsert changeset: %s", raw)
	}
	// Standalone competing upserts of the same absent lookup key return
	// one identity and a complete tuple, not a mixture. Different code
	// values are ordinary mutable fields when the key contains only the FK.
	request("DELETE", alias, "reader", "", 204, nil)
	exec(`DROP TRIGGER fixture_lookup_key_no_optional_assign ON record_data.lookup_key_rows`)
	type upsertAttempt struct {
		status int
		id     string
		err    error
	}
	upsertStart := make(chan struct{})
	upsertResults := make(chan upsertAttempt, 2)
	for _, label := range []string{"first", "second"} {
		go func(label string) {
			<-upsertStart
			body := `{"code":"` + label + `","note":"` + label + `"}`
			req, err := http.NewRequestWithContext(ctx, "PATCH", origin+alias, strings.NewReader(body))
			if err != nil {
				upsertResults <- upsertAttempt{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				upsertResults <- upsertAttempt{err: err}
				return
			}
			res.Body.Close()
			upsertResults <- upsertAttempt{status: res.StatusCode, id: res.Header.Get("OData-EntityId")}
		}(label)
	}
	close(upsertStart)
	first, second := <-upsertResults, <-upsertResults
	if first.err != nil || second.err != nil || first.status != 204 || second.status != 204 || first.id == "" || first.id != second.id {
		t.Fatalf("concurrent lookup upsert: %+v %+v", first, second)
	}
	_, raw = request("GET", alias+"?$select=code,note,_anchor_lookup_value", "reader", "", 200, nil)
	var winner map[string]any
	if err := json.Unmarshal([]byte(raw), &winner); err != nil || winner["code"] != winner["note"] || (winner["code"] != "first" && winner["code"] != "second") || winner["_anchor_lookup_value"] != anchorID {
		t.Fatalf("concurrent lookup upsert mixed tuple: %s", raw)
	}

}
