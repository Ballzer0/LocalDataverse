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
	defer func() {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity IN ('lookup_key_rows','lookup_key_refs')`, role)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='lookup_key_rows'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='read'`, role)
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
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='read'`, role)
	// Update-only operations require independent Read and Write, and
	// preserve the exact physical key even if a navigation has a different
	// name. Create-only and unconditional upsert remain unsupported.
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
	request("PATCH", alias, "admin", `{"code":"changed"}`, 400, nil)
	request("PATCH", alias, "admin", `{"code":"changed"}`, 400, http.Header{"If-None-Match": []string{"*"}})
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
}
