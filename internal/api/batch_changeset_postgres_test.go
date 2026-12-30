package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testPostgresReferenceChangesets(t *testing.T, ctx context.Context, srv *httptest.Server, db *pgxpool.Pool, role, sourceTable, firstPath, firstBody, secondPath, secondBody, firstRemove, secondRemove, missingBody string, count func(int)) {
	t.Helper()
	exec := func(token string, ops ...string) (bool, []changesetResult) {
		t.Helper()
		media, body := changesetBody(t, ops...)
		req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+apiPath+"$batch", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", media)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return readChangesetResults(t, res)
	}
	expect := func(token string, success bool, status int, id string, ops ...string) {
		t.Helper()
		ok, results := exec(token, ops...)
		if ok != success {
			t.Fatalf("unexpected changeset response: %+v", results)
		}
		if success {
			if len(results) != len(ops) {
				t.Fatalf("unexpected success count: %+v", results)
			}
			for i, r := range results {
				if r.status != 204 || r.body != "" || r.id != fmt.Sprint(i+1) {
					t.Fatalf("unexpected success: %+v", results)
				}
			}
		} else if len(results) != 1 || results[0].status != status || results[0].id != id {
			t.Fatalf("unexpected failed changeset: %+v", results)
		}
	}
	first, second := changePost(firstPath, firstBody), changePost(secondPath, secondBody)
	removeFirst, removeSecond := changeDelete(firstRemove), changeDelete(secondRemove)
	count(3)
	// First edge is fully authorized but second target is absent. The
	// first insertion must be rolled back; not merely absent from response.
	expect("reader", false, 404, "2", first, changePost(firstPath, missingBody))
	count(3)
	expect("reader", true, 204, "", first, second)
	count(5)
	expect("reader", false, 404, "2", removeFirst, removeFirst)
	count(5)
	expect("reader", true, 204, "", removeFirst, removeSecond)
	count(3)
	// Distinct target types, same source. Only the second target's Read
	// grant is revoked; the first operation remains independently valid.
	const tableID = "c872237d-249a-43d4-9e05-bd80e3cda504"
	const relationshipID = "c872237d-249a-43d4-9e05-bd80e3cda505"
	const targetID = "c872237d-249a-43d4-9e05-bd80e3cda506"
	const deleteID = "c872237d-249a-43d4-9e05-bd80e3cda507"
	const lookupID = "c872237d-249a-43d4-9e05-bd80e3cda508"
	const lookupRelationship = "c872237d-249a-43d4-9e05-bd80e3cda509"
	const deleteKeyID = "c872237d-249a-43d4-9e05-bd80e3cda510"
	sql := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		for _, q := range []string{
			"DELETE FROM catalog_many_to_many_relationships WHERE id='" + relationshipID + "'",
			"DROP TABLE IF EXISTS record_data.batch_edges",
			"DELETE FROM catalog_one_to_many_relationships WHERE id='" + lookupRelationship + "'",
			"DELETE FROM catalog_lookup_targets WHERE attribute_id='" + lookupID + "'",
			"DELETE FROM role_grants WHERE entity='batch_targets'",
			"DELETE FROM catalog_entity_keys WHERE id='" + deleteKeyID + "'",
			"DELETE FROM catalog_record_routes WHERE table_id='" + tableID + "'",
			"DELETE FROM catalog_attributes WHERE table_id='" + tableID + "'",
			"DELETE FROM catalog_tables WHERE id='" + tableID + "'",
			"DROP TABLE IF EXISTS record_data.batch_targets",
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Error(err)
			}
		}
	}()
	sql("CREATE TABLE record_data.batch_targets(id uuid PRIMARY KEY,title text NOT NULL, note text, private text, parent_lookup uuid REFERENCES record_data.navigation_parents(id), _ldv_version uuid NOT NULL DEFAULT gen_random_uuid())")
	sql("CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.batch_targets FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()")
	sql("INSERT INTO record_data.batch_targets(id,title,private) VALUES ($1,'Batch target','Protected'),($2,'Delete target',NULL)", targetID, deleteID)
	sql(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES ($1,'batch_target','BatchTarget','batch_targets','id','title','OrganizationOwned','batch_targets')`, tableID)
	sql(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id)
		SELECT gen_random_uuid(),$1,col,col,kind,col='id' FROM (VALUES ('id','Uniqueidentifier'),('title','String'),('note','String')) v(col,kind)`, tableID)
	sql("INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured,allow_custom_update) VALUES (gen_random_uuid(),$1,'private','Private','String',true,true)", tableID)
	sql("UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('title','note')", tableID)
	sql("ALTER TABLE record_data.batch_targets ADD UNIQUE(title)")
	sql("INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES ($1,$2,'batch_title_key','BatchTitleKey',1)", deleteKeyID, tableID)
	sql("INSERT INTO catalog_entity_key_attributes SELECT $1,$2,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'", deleteKeyID, tableID)
	sql("INSERT INTO catalog_record_routes(table_id,relation_name,allow_update,allow_delete,emit_version) VALUES ($1,'batch_targets',true,true,true)", tableID)
	sql("INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES ($1,$2,'parent_lookup','ParentLookup','Lookup')", lookupID, tableID)
	sql("INSERT INTO catalog_lookup_targets SELECT $1,'Lookup',id FROM catalog_tables WHERE entity_set_name='navigation_parents'", lookupID)
	sql(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reference_write)
		SELECT $1,'BatchTarget_Parent',$2,id,'batchChildren','batchParent',true,true FROM catalog_tables WHERE entity_set_name='navigation_parents'`, lookupRelationship, lookupID)
	sql(`CREATE TABLE record_data.batch_edges(source_id uuid NOT NULL REFERENCES record_data.fixture_records(id),
		target_id uuid NOT NULL REFERENCES record_data.batch_targets(id), UNIQUE(source_id,target_id))`)
	sql(`INSERT INTO catalog_many_to_many_relationships VALUES ($1,'Fixture_BatchMany',$2,$3,'source_id','target_id','batchTargets','batchSources','batch_edges',true,true)`, relationshipID, sourceTable, tableID)
	sql(`INSERT INTO role_grants VALUES ($1,'batch_targets','read','global'),($1,'batch_targets','write','global'),($1,'batch_targets','append','global'),($1,'batch_targets','delete','global')`, role)
	source := strings.TrimSuffix(firstPath, "/manyParents/$ref")
	thirdPath := source + "/batchTargets/$ref"
	thirdBody := "{\"@odata.id\":\"" + srv.URL + apiPath + "batch_targets(" + targetID + ")\"}"
	third := changePost(thirdPath, thirdBody)
	removeThird := changeDelete(source + "/batchTargets(" + targetID + ")/$ref")
	countThird := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM record_data.batch_edges").Scan(&n); err != nil || n != want {
			t.Fatalf("second target edge count %d want %d: %v", n, want, err)
		}
	}
	expect("reader", true, 204, "", first, third)
	count(4)
	countThird(1)
	expect("reader", true, 204, "", removeFirst, removeThird)
	count(3)
	countThird(0)
	// Mixed mutation types must share the same transaction, including
	// ETag rotation and secured field checks. The fixture uses its own
	// target records so the original N:N endpoints remain unchanged.
	targetPath := apiPath + "batch_targets(" + targetID + ")"
	deletePath := apiPath + "batch_targets(" + deleteID + ")"
	readRecord := func(path string, want int) (string, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer admin")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("read %s: %d %s %v", path, res.StatusCode, raw, err)
		}
		return res.Header.Get("ETag"), string(raw)
	}
	patchOp := func(path, etag, body string) string {
		return "PATCH " + path + " HTTP/1.1\r\nIf-Match: " + etag + "\r\nContent-Type: application/json\r\n\r\n" + body
	}
	oldTag, oldBody := readRecord(targetPath, 200)
	if oldTag == "" {
		t.Fatal("missing versioned fixture ETag")
	}
	changeTitle := patchOp(targetPath, oldTag, `{"title":"Batch updated"}`)
	deniedPatch := patchOp(targetPath, "*", `{"private":"Denied"}`)
	expect("reader", false, 403, "3", first, changeTitle, deniedPatch)
	count(3)
	if tag, body := readRecord(targetPath, 200); tag != oldTag || body != oldBody {
		t.Fatal("denied field did not roll back patch and ETag")
	}
	expect("reader", false, 412, "2", changeTitle, changeTitle)
	if tag, body := readRecord(targetPath, 200); tag != oldTag || body != oldBody {
		t.Fatal("stale ETag did not roll back earlier patch")
	}
	// Bind and clear a single-valued reference in the same transaction as
	// scalar and collection mutations.
	putRef := "PUT " + targetPath + "/batchParent/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + firstBody
	expect("reader", false, 403, "3", first, putRef, deniedPatch)
	count(3)
	if tag, body := readRecord(targetPath, 200); tag != oldTag || body != oldBody {
		t.Fatal("denied field did not roll back single reference")
	}
	ok, patchResults := exec("reader", changeTitle, putRef, first)
	if !ok || len(patchResults) != 3 || patchResults[0].status != 204 || patchResults[0].header.Get("OData-EntityId") != targetPath || patchResults[1].header.Get("OData-EntityId") != "" {
		t.Fatalf("mutation response mismatch: %+v", patchResults)
	}
	count(4)
	tag, body := readRecord(targetPath, 200)
	if tag == oldTag || !strings.Contains(body, "Batch updated") {
		t.Fatal("patch did not commit")
	}
	_, parent := readRecord(targetPath+"/batchParent", 200)
	var parentID string
	if err := db.QueryRow(ctx, "SELECT parent_lookup::text FROM record_data.batch_targets WHERE id=$1", targetID).Scan(&parentID); err != nil || !strings.Contains(firstBody, parentID) || !strings.Contains(parent, parentID) {
		t.Fatal("single reference did not commit")
	}
	expect("reader", true, 204, "", changeDelete(targetPath+"/batchParent/$ref"), removeFirst)
	count(3)
	readRecord(targetPath+"/batchParent", 204)
	// Alternate-key PATCH resolves the canonical GUID inside the same
	// transaction, including keys changed by an earlier member.
	altPath := apiPath + "batch_targets(title='Batch%20updated')"
	altTag, altBody := readRecord(targetPath, 200)
	altPatch := patchOp(altPath, altTag, `{"note":"Alternate updated"}`)
	expect("reader", false, 403, "2", altPatch, deniedPatch)
	if version, body := readRecord(targetPath, 200); version != altTag || body != altBody {
		t.Fatal("alternate-key update escaped rollback")
	}
	expect("reader", false, 412, "2", altPatch, altPatch)
	expect("reader", false, 400, "2", altPatch, patchOp(altPath, "*", `{"title":"Rename forbidden"}`))
	expect("reader", false, 404, "2", altPatch, patchOp(apiPath+"batch_targets(title='Absent')", "*", `{"note":"No insert"}`))
	if version, body := readRecord(targetPath, 200); version != altTag || body != altBody {
		t.Fatal("failed alternate-key update changed record")
	}
	// Read permission is independently required for key resolution.
	sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='batch_targets' AND operation='read'", role)
	expect("reader", false, 403, "2", first, altPatch)
	count(3)
	sql("INSERT INTO role_grants VALUES ($1,'batch_targets','read','global')", role)
	// The first member renames the key through the GUID URL. The second
	// must resolve the new key against the group's uncommitted state.
	newAlt := apiPath + "batch_targets(title='Renamed%20in%20batch')"
	ok, patchResults = exec("reader", patchOp(targetPath, altTag, `{"title":"Renamed in batch"}`),
		patchOp(newAlt, "*", `{"note":"Resolved in transaction"}`),
		patchOp(apiPath+"batch_targets(title='Delete%20target')", "*", `{"note":"Second canonical identity"}`))
	if !ok || len(patchResults) != 3 || patchResults[0].header.Get("OData-EntityId") != targetPath ||
		patchResults[1].header.Get("OData-EntityId") != targetPath || patchResults[2].header.Get("OData-EntityId") != deletePath {
		t.Fatalf("canonical alternate-key responses: %+v", patchResults)
	}
	readRecord(altPath, 404)
	newTag, newBody := readRecord(newAlt, 200)
	if newTag == altTag || !strings.Contains(newBody, "Resolved in transaction") {
		t.Fatal("alternate-key PATCH was not committed")
	}
	// Independent mutation and subsequent GET observe the same canonical ID.
	media, requestBody := mixedBatchBody(t,
		mixedTestGroup{operations: []string{patchOp(newAlt, newTag, `{"note":"Independent update"}`)}},
		mixedTestGroup{operations: []string{batchGET(targetPath)}})
	req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+apiPath+"$batch", strings.NewReader(requestBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", media)
	req.Header.Set("Authorization", "Bearer reader")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mixed := readMixedResults(t, resp)
	resp.Body.Close()
	if len(mixed) != 2 || mixed[0].results[0].status != 204 ||
		mixed[0].results[0].header.Get("OData-EntityId") != targetPath ||
		mixed[1].results[0].status != 200 || !strings.Contains(mixed[1].results[0].body, "Independent update") {
		t.Fatalf("independent alternate-key PATCH: %+v", mixed)
	}
	// Create-only operations have their own migration opt-ins and grants.
	// A failed group must leave neither new rows nor related edge changes.
	postPath := apiPath + "batch_targets"
	const createID = "c872237d-249a-43d4-9e05-bd80e3cda511"
	const conditionalID = "c872237d-249a-43d4-9e05-bd80e3cda512"
	createPath := postPath + "(" + createID + ")"
	conditionalPath := postPath + "(" + conditionalID + ")"
	conditionalCreate := func(path, body string) string {
		return "PATCH " + path + " HTTP/1.1\r\nIf-None-Match: *\r\nContent-Type: application/json\r\n\r\n" + body
	}
	postExplicit := changePost(postPath, fmt.Sprintf(`{"id":%q,"title":"Explicit create"}`, createID))
	postGenerated := changePost(postPath, `{"title":"Generated create","note":"POST body"}`)
	byID := conditionalCreate(conditionalPath, `{"title":"Conditional GUID"}`)
	byAlias := conditionalCreate(postPath+"(title='Conditional%20alias')", `{"note":"Alias body"}`)
	rowCount := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM record_data.batch_targets").Scan(&n); err != nil || n != want {
			t.Fatalf("batch target rows: %d want %d: %v", n, want, err)
		}
	}
	rowCount(2)
	expect("admin", false, 404, "1", postExplicit)
	sql("UPDATE catalog_record_routes SET allow_create=true WHERE table_id=$1", tableID)
	sql("UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name IN ('title','note','private')", tableID)
	sql("UPDATE catalog_one_to_many_relationships SET allow_reference_create=true WHERE id=$1", lookupRelationship)
	expect("reader", false, 403, "2", first, postExplicit)
	count(3)
	sql("INSERT INTO role_grants VALUES ($1,'batch_targets','create','global')", role)
	testPCFScaleBatch(t, ctx, srv, db, role, source, thirdPath, firstPath, firstBody)
	rowCount(2)
	count(3)
	countThird(0)
	expect("reader", false, 403, "2", postExplicit, changePost(postPath, `{"title":"Denied create","private":"Secret"}`))
	expect("reader", false, 409, "2", postExplicit, postExplicit)
	expect("reader", false, 412, "2", byID, byID)
	expect("reader", false, 412, "2", byAlias, byAlias)
	expect("reader", false, 400, "2", postExplicit, conditionalCreate(postPath+"(title='Different')", `{"title":"Mismatch"}`))
	expect("reader", false, 404, "2", postExplicit, patchOp(postPath+"(title='Absent')", "*", `{"note":"No row"}`))
	rowCount(2)
	readRecord(createPath, 404)
	// Write and Create grants are independent. A plain POST with a
	// caller-supplied GUID does not require global Write or Read.
	sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='batch_targets' AND operation IN ('write','read')", role)
	expect("reader", false, 403, "2", postExplicit, byAlias)
	rowCount(2)
	expect("reader", true, 204, "", postExplicit)
	readRecord(createPath, 200)
	sql("INSERT INTO role_grants VALUES ($1,'batch_targets','write','global'),($1,'batch_targets','read','global')", role)
	// The group can subsequently patch or associate records created by
	// an earlier member when using a known GUID or declared alternate key.
	// firstBody names the actual parent; decode its known JSON envelope.
	var parentRef struct {
		ID string `json:"@odata.id"`
	}
	if err := json.Unmarshal([]byte(firstBody), &parentRef); err != nil {
		t.Fatal(err)
	}
	bindCreate := changePost(postPath, fmt.Sprintf(`{"title":"Bound create","batchParent@odata.bind":%q}`, parentRef.ID))
	ok, created := exec("reader", postGenerated, byID, byAlias, bindCreate,
		patchOp(conditionalPath, "*", `{"note":"Patched in batch"}`),
		patchOp(postPath+"(title='Conditional%20alias')", "*", `{"note":"Alias patched"}`))
	if !ok || len(created) != 6 || created[1].header.Get("OData-EntityId") != conditionalPath ||
		created[4].header.Get("OData-EntityId") != conditionalPath ||
		created[2].header.Get("OData-EntityId") != created[5].header.Get("OData-EntityId") {
		t.Fatalf("unexpected create results: %+v", created)
	}
	for _, i := range []int{0, 2, 3} {
		path := created[i].header.Get("OData-EntityId")
		if !strings.HasPrefix(path, postPath+"(") || !guid.MatchString(strings.TrimSuffix(strings.TrimPrefix(path, postPath+"("), ")")) {
			t.Fatalf("invalid generated entity identity: %s", path)
		}
		if tag, _ := readRecord(path, 200); tag == "" {
			t.Fatal("created row missing ETag")
		}
	}
	if _, body := readRecord(conditionalPath, 200); !strings.Contains(body, "Patched in batch") {
		t.Fatal("GUID-created row was not patched")
	}
	if _, body := readRecord(created[2].header.Get("OData-EntityId"), 200); !strings.Contains(body, "Alias patched") {
		t.Fatal("alias-created row was not patched")
	}
	readRecord(created[3].header.Get("OData-EntityId")+"/batchParent", 200)
	rowCount(7)
	expect("reader", false, 412, "1", byID)
	expect("reader", false, 412, "1", byAlias)
	expect("reader", false, 409, "1", postExplicit)
	rowCount(7)
	// Independent creates are committed before the next group, even if
	// a later atomic group fails. A subsequent read sees the new row.
	media, requestBody = mixedBatchBody(t,
		mixedTestGroup{operations: []string{changePost(postPath, `{"title":"Independent create"}`)}},
		mixedTestGroup{atomic: true, operations: []string{changePost(postPath, `{"title":"Discarded create"}`), byID}},
		mixedTestGroup{operations: []string{batchGET(postPath + "(title='Independent%20create')")}})
	req, err = http.NewRequestWithContext(ctx, "POST", srv.URL+apiPath+"$batch", strings.NewReader(requestBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", media)
	req.Header.Set("Authorization", "Bearer reader")
	req.Header.Set("Prefer", "odata.continue-on-error")
	resp, err = srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mixed = readMixedResults(t, resp)
	resp.Body.Close()
	if len(mixed) != 3 || mixed[0].results[0].status != 204 || mixed[1].results[0].status != 412 ||
		mixed[2].results[0].status != 200 || !strings.Contains(mixed[2].results[0].body, "Independent create") {
		t.Fatalf("independent create boundary: %+v", mixed)
	}
	readRecord(mixed[0].results[0].header.Get("OData-EntityId"), 200)
	readRecord(postPath+"(title='Discarded%20create')", 404)
	rowCount(8)
	// Unconditional upserts require both Create and Write before checking
	// existence, even when the actual branch would only need one grant.
	const upsertID = "c872237d-249a-43d4-9e05-bd80e3cda513"
	upsertPath := postPath + "(" + upsertID + ")"
	upsertAlias := postPath + "(title='Upsert%20alias')"
	upsert := func(path, body string, cacheBypass bool) string {
		header := ""
		if cacheBypass {
			header = "If-None-Match: null\r\n"
		}
		return "PATCH " + path + " HTTP/1.1\r\n" + header + "Content-Type: application/json\r\n\r\n" + body
	}
	guidInsert := upsert(upsertPath, `{"title":"Upsert GUID","note":"First"}`, false)
	aliasInsert := upsert(upsertAlias, fmt.Sprintf(`{"note":"First alias","batchParent@odata.bind":%q}`, parentRef.ID), true)
	existingUpdate := upsert(conditionalPath, `{"note":"Changed by upsert"}`, true)
	existingVersion, existingBody := readRecord(conditionalPath, 200)
	for _, operation := range []string{"create", "write"} {
		sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='batch_targets' AND operation=$2", role, operation)
		expect("reader", false, 403, "2", first, guidInsert)
		expect("reader", false, 403, "2", first, existingUpdate)
		count(3)
		rowCount(8)
		if version, body := readRecord(conditionalPath, 200); version != existingVersion || body != existingBody {
			t.Fatal("denied upsert changed existing record")
		}
		sql("INSERT INTO role_grants VALUES ($1,'batch_targets',$2,'global')", role, operation)
	}
	sql("UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1 AND logical_name='note'", tableID)
	expect("reader", false, 400, "1", existingUpdate)
	sql("UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='note'", tableID)
	sql("UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1 AND logical_name='note'", tableID)
	expect("reader", false, 400, "1", guidInsert)
	sql("UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='note'", tableID)
	// Alternate-key resolution has its independent Read gate and URL
	// key members cannot be changed by inconsistent payload values.
	sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='batch_targets' AND operation='read'", role)
	expect("reader", false, 403, "1", aliasInsert)
	sql("INSERT INTO role_grants VALUES ($1,'batch_targets','read','global')", role)
	expect("reader", false, 400, "2", guidInsert, upsert(upsertAlias, `{"title":"Mismatch","note":"Invalid"}`, false))
	expect("reader", false, 403, "2", guidInsert, upsert(conditionalPath, `{"private":"Denied"}`, false))
	expect("reader", false, 412, "3", guidInsert, existingUpdate, byID)
	rowCount(8)
	readRecord(upsertPath, 404)
	if version, body := readRecord(conditionalPath, 200); version != existingVersion || body != existingBody {
		t.Fatal("upsert update or version escaped rollback")
	}
	// Both branches execute in order against the group's uncommitted rows.
	ok, upserted := exec("reader", guidInsert, aliasInsert, existingUpdate,
		upsert(upsertPath, `{"note":"Second GUID"}`, true),
		upsert(upsertAlias, `{"note":"Second alias"}`, false))
	if !ok || len(upserted) != 5 || upserted[0].header.Get("OData-EntityId") != upsertPath ||
		upserted[3].header.Get("OData-EntityId") != upsertPath ||
		upserted[2].header.Get("OData-EntityId") != conditionalPath ||
		upserted[1].header.Get("OData-EntityId") != upserted[4].header.Get("OData-EntityId") {
		t.Fatalf("upsert response identities: %+v", upserted)
	}
	aliasCanonical := upserted[1].header.Get("OData-EntityId")
	if version, body := readRecord(conditionalPath, 200); version == existingVersion || !strings.Contains(body, "Changed by upsert") {
		t.Fatal("existing upsert did not update ETag and body")
	}
	if _, body := readRecord(upsertPath, 200); !strings.Contains(body, "Second GUID") {
		t.Fatal("GUID upsert failed")
	}
	if _, body := readRecord(aliasCanonical, 200); !strings.Contains(body, "Second alias") {
		t.Fatal("alternate-key upsert failed")
	}
	readRecord(aliasCanonical+"/batchParent", 200)
	rowCount(10)
	// Independent upsert returns the same GUID and a later GET sees it.
	media, requestBody = mixedBatchBody(t,
		mixedTestGroup{operations: []string{upsert(upsertAlias, `{"note":"Independent upsert"}`, true)}},
		mixedTestGroup{operations: []string{batchGET(upsertAlias)}})
	req, err = http.NewRequestWithContext(ctx, "POST", srv.URL+apiPath+"$batch", strings.NewReader(requestBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", media)
	req.Header.Set("Authorization", "Bearer reader")
	resp, err = srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mixed = readMixedResults(t, resp)
	resp.Body.Close()
	if len(mixed) != 2 || mixed[0].results[0].status != 204 ||
		mixed[0].results[0].header.Get("OData-EntityId") != aliasCanonical ||
		mixed[1].results[0].status != 200 || !strings.Contains(mixed[1].results[0].body, "Independent upsert") {
		t.Fatalf("independent upsert: %+v", mixed)
	}
	rowCount(10)
	// Two concurrent changesets contend for one absent alternate key.
	// Each creates a distinct companion before the upsert, so a retry
	// must restart the entire transaction without a duplicated prefix.
	type concurrentResponse struct {
		resp *http.Response
		err  error
	}
	startRace := make(chan struct{})
	completions := make(chan concurrentResponse, 2)
	raceAlias := postPath + "(title='Contended%20upsert')"
	for i := 0; i < 2; i++ {
		media, body := changesetBody(t,
			changePost(postPath, fmt.Sprintf(`{"title":"Companion %d"}`, i)),
			upsert(raceAlias, fmt.Sprintf(`{"note":"Group %d"}`, i), false))
		req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+apiPath+"$batch", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", media)
		req.Header.Set("Authorization", "Bearer reader")
		go func(req *http.Request) {
			<-startRace
			resp, err := srv.Client().Do(req)
			completions <- concurrentResponse{resp, err}
		}(req)
	}
	close(startRace)
	// Collect both responses before asserting, so no writer remains active
	// during fixture cleanup if one fails.
	responses := []concurrentResponse{<-completions, <-completions}
	raceCanonical := ""
	for _, outcome := range responses {
		if outcome.resp != nil {
			defer outcome.resp.Body.Close()
		}
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		ok, group := readChangesetResults(t, outcome.resp)
		if !ok || len(group) != 2 || group[0].status != 204 || group[1].status != 204 {
			t.Fatalf("contending upsert group: %+v", group)
		}
		identity := group[1].header.Get("OData-EntityId")
		if identity == "" || (raceCanonical != "" && identity != raceCanonical) {
			t.Fatalf("contended upserts resolved different identities: %s %s", identity, raceCanonical)
		}
		raceCanonical = identity
		readRecord(group[0].header.Get("OData-EntityId"), 200)
	}
	rowCount(13)
	readRecord(raceCanonical, 200)
	// Content-ID binding targets use the generated identity of an earlier
	// create, not a client-supplied GUID or a post-commit alias lookup.
	parentSet := apiPath + "navigation_parents"
	sql("UPDATE catalog_record_routes SET allow_create=true WHERE relation_name='navigation_parents'")
	sql("UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=(SELECT id FROM catalog_tables WHERE entity_set_name='navigation_parents') AND logical_name='title'")
	sql("INSERT INTO role_grants VALUES ($1,'navigation_parents','create','global')", role)
	createParent := changePost(parentSet, `{"title":"Content-ID parent"}`)
	createChild := changePost(postPath, `{"title":"Content-ID child","batchParent@odata.bind":"$1"}`)
	bindExisting := patchOp(targetPath, "*", `{"batchParent@odata.bind":"$1"}`)
	putPrior := "PUT " + targetPath + "/batchParent/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + `{"@odata.id":"$1"}`
	linkPrior := changePost(thirdPath, `{"@odata.id":"$2"}`)
	parentCount := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM record_data.navigation_parents WHERE title='Content-ID parent'").Scan(&n); err != nil || n != want {
			t.Fatalf("Content-ID parent count %d want %d: %v", n, want, err)
		}
	}
	beforeTag, beforeBody := readRecord(targetPath, 200)
	for _, grant := range []string{"read", "appendto"} {
		sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation=$2", role, grant)
		expect("reader", false, 403, "2", createParent, createChild)
		parentCount(0)
		rowCount(13)
		sql("INSERT INTO role_grants VALUES ($1,'navigation_parents',$2,'global')", role, grant)
	}
	// A real created record of the wrong entity type is not a valid
	// lookup target; deny and roll back the entire group.
	expect("reader", false, 400, "2", changePost(postPath, `{"title":"Wrong target type"}`), bindExisting)
	expect("reader", false, 403, "5", createParent, createChild, bindExisting, linkPrior, deniedPatch)
	parentCount(0)
	rowCount(13)
	countThird(0)
	if tag, body := readRecord(targetPath, 200); tag != beforeTag || body != beforeBody {
		t.Fatal("Content-ID group rollback changed existing record")
	}
	ok, contentResults := exec("reader", createParent, createChild, bindExisting, putPrior, linkPrior,
		upsert(targetPath, `{"batchParent@odata.bind":"$1","note":"$1"}`, true))
	if !ok || len(contentResults) != 6 {
		t.Fatalf("Content-ID group failed: %+v", contentResults)
	}
	newParentPath := contentResults[0].header.Get("OData-EntityId")
	newChildPath := contentResults[1].header.Get("OData-EntityId")
	if !strings.HasPrefix(newParentPath, parentSet+"(") || !strings.HasPrefix(newChildPath, postPath+"(") ||
		contentResults[2].header.Get("OData-EntityId") != targetPath ||
		contentResults[3].header.Get("OData-EntityId") != "" || contentResults[4].header.Get("OData-EntityId") != "" ||
		contentResults[5].header.Get("OData-EntityId") != targetPath {
		t.Fatalf("Content-ID group identities: %+v", contentResults)
	}
	parentGUID := strings.TrimSuffix(strings.TrimPrefix(newParentPath, parentSet+"("), ")")
	childGUID := strings.TrimSuffix(strings.TrimPrefix(newChildPath, postPath+"("), ")")
	for _, path := range []string{newChildPath, targetPath} {
		_, body := readRecord(path+"/batchParent", 200)
		if !strings.Contains(body, parentGUID) {
			t.Fatalf("Content-ID lookup did not resolve generated ID: %s", body)
		}
	}
	if _, body := readRecord(targetPath, 200); !strings.Contains(body, `"note":"$1"`) {
		t.Fatal("scalar content-ID-like string was incorrectly substituted")
	}
	countThird(1)
	parentCount(1)
	rowCount(14)
	// Request-target Content-ID paths resolve both endpoints in the same
	// transaction. The created child has no caller-supplied key.
	createSourceParent := changePost(parentSet, `{"title":"Content-ID URI parent"}`)
	createSourceChild := changePost(postPath, `{"title":"Content-ID URI child"}`)
	patchSource := patchOp("$2", "*", `{"note":"URI patch","batchParent@odata.bind":"$1"}`)
	putSource := "PUT $2/batchParent/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + `{"@odata.id":"$1"}`
	linkSource := changePost("$2/batchSources/$ref", fmt.Sprintf(`{"@odata.id":%q}`, srv.URL+source))
	sourceUpsert := upsert("$2", `{"note":"URI upsert","batchParent@odata.bind":"$1"}`, false)
	sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='batch_targets' AND operation='write'", role)
	expect("reader", false, 403, "3", createSourceParent, createSourceChild, patchSource)
	rowCount(14)
	sql("INSERT INTO role_grants VALUES ($1,'batch_targets','write','global')", role)
	// N:N Append To is directional and remains required for a
	// deferred source. The first four members are all authorized.
	expect("reader", false, 403, "5", createSourceParent, createSourceChild, patchSource, putSource, linkSource)
	sql("INSERT INTO role_grants VALUES ($1,'batch_targets','appendto','global')", role)
	expect("reader", false, 403, "6", createSourceParent, createSourceChild, patchSource, putSource, linkSource, deniedPatch)
	rowCount(14)
	countThird(1)
	ok, uriResults := exec("reader", createSourceParent, createSourceChild, patchSource, putSource, linkSource,
		changeDelete("$2/batchParent/$ref"), sourceUpsert)
	if !ok || len(uriResults) != 7 || uriResults[2].header.Get("OData-EntityId") != uriResults[1].header.Get("OData-EntityId") ||
		uriResults[6].header.Get("OData-EntityId") != uriResults[1].header.Get("OData-EntityId") ||
		uriResults[3].header.Get("OData-EntityId") != "" || uriResults[4].header.Get("OData-EntityId") != "" || uriResults[5].header.Get("OData-EntityId") != "" {
		t.Fatalf("Content-ID URI response: %+v", uriResults)
	}
	uriParentPath := uriResults[0].header.Get("OData-EntityId")
	uriChildPath := uriResults[1].header.Get("OData-EntityId")
	uriParentGUID := strings.TrimSuffix(strings.TrimPrefix(uriParentPath, parentSet+"("), ")")
	uriChildGUID := strings.TrimSuffix(strings.TrimPrefix(uriChildPath, postPath+"("), ")")
	if _, body := readRecord(uriChildPath, 200); !strings.Contains(body, "URI upsert") {
		t.Fatal("deferred PATCH/upsert did not update created source")
	}
	if _, body := readRecord(uriChildPath+"/batchParent", 200); !strings.Contains(body, uriParentGUID) {
		t.Fatal("deferred source lookup did not resolve")
	}
	countThird(2)
	rowCount(15)
	// Delete and clear on deferred addresses are ordinary mutations. A
	// later missing-row failure must roll back the newly inserted row.
	disposable := changePost(postPath, `{"title":"Content-ID disposable"}`)
	sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='batch_targets' AND operation='delete'", role)
	expect("reader", false, 403, "2", disposable, changeDelete("$1"))
	sql("INSERT INTO role_grants VALUES ($1,'batch_targets','delete','global')", role)
	expect("reader", false, 404, "3", disposable, changeDelete("$1"), patchOp("$1", "*", `{"note":"missing"}`))
	ok, deleteResults := exec("reader", disposable, changeDelete("$1"))
	if !ok || len(deleteResults) != 2 {
		t.Fatalf("deferred source delete: %+v", deleteResults)
	}
	readRecord(deleteResults[0].header.Get("OData-EntityId"), 404)
	expect("reader", true, 204, "", changeDelete(source+"/batchTargets("+uriChildGUID+")/$ref"), changeDelete(uriChildPath))
	sql("DELETE FROM record_data.navigation_parents WHERE id=$1", uriParentGUID)
	rowCount(14)
	countThird(1)
	// Clean temporary rows and restore the surrounding navigation fixture.
	expect("reader", true, 204, "", changeDelete(source+"/batchTargets("+childGUID+")/$ref"),
		changeDelete(targetPath+"/batchParent/$ref"), changeDelete(newChildPath))
	sql("DELETE FROM record_data.navigation_parents WHERE id=$1", parentGUID)
	sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='create'", role)
	sql("UPDATE catalog_record_routes SET allow_create=false WHERE relation_name='navigation_parents'")
	sql("UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=(SELECT id FROM catalog_tables WHERE entity_set_name='navigation_parents') AND logical_name='title'")
	rowCount(13)
	countThird(0)
	parentCount(0)
	// Structural property PUT and DELETE use update-only authorization,
	// the normal weak row version, and never reinterpret null as a lookup.
	propertyRequest := func(token, method, path, body, version string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if version != "" {
			req.Header.Set("If-Match", version)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || (want == 204 && (len(raw) != 0 || res.Header.Get("OData-EntityId") != "")) {
			t.Fatalf("property %s %s: %d %s %v", method, path, res.StatusCode, raw, err)
		}
	}
	propertyVersion, propertyBody := readRecord(targetPath, 200)
	propertyRequest("reader", "PUT", targetPath+"/private", `{"value":"Denied"}`, propertyVersion, 403)
	propertyRequest("reader", "DELETE", targetPath+"/private", "", "", 403)
	propertyRequest("reader", "DELETE", targetPath+"/title", "", "", 400)
	propertyRequest("admin", "PUT", targetPath+"/id", `{"value":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}`, "", 400)
	propertyRequest("admin", "PUT", targetPath+"/note", `{"value":true}`, "", 400)
	propertyRequest("admin", "DELETE", targetPath+"/unknown", "", "", 400)
	propertyRequest("admin", "DELETE", targetPath+"/parent_lookup", "", "", 400)
	if version, body := readRecord(targetPath, 200); version != propertyVersion || body != propertyBody {
		t.Fatal("denied property operations changed row or version")
	}
	propertyRequest("reader", "PUT", targetPath+"/note", `{"value":"Standalone property"}`, propertyVersion, 204)
	if _, body := readRecord(targetPath+"/note", 200); !strings.Contains(body, `"value":"Standalone property"`) || strings.Contains(body, `"id":`) {
		t.Fatalf("JSON property round trip: %s", body)
	}
	if _, body := readRecord(targetPath+"/note/$value", 200); body != "Standalone property" {
		t.Fatalf("raw property round trip: %q", body)
	}

	propertyRequest("reader", "DELETE", targetPath+"/note", "", propertyVersion, 412)
	currentPropertyVersion, propertyBody := readRecord(targetPath, 200)
	if currentPropertyVersion == propertyVersion || !strings.Contains(propertyBody, "Standalone property") {
		t.Fatal("property update did not rotate version")
	}
	propertyAlias := postPath + "(title='Renamed%20in%20batch')"
	propertyRequest("reader", "PUT", propertyAlias+"/title", `{"value":"Rename forbidden"}`, "", 400)
	propertyRequest("reader", "DELETE", propertyAlias+"/note", "", currentPropertyVersion, 204)
	if _, body := readRecord(propertyAlias+"/note", 204); body != "" {
		t.Fatalf("cleared JSON property: %s", body)
	}
	if _, body := readRecord(propertyAlias+"/note/$value", 204); body != "" {
		t.Fatalf("cleared raw property: %s", body)
	}

	if _, body := readRecord(targetPath, 200); !strings.Contains(body, `"note":null`) {
		t.Fatal("property clear did not persist null")
	}
	propertyRequest("reader", "PUT", postPath+"(title='Nonexistent')/note", `{"value":"No insert"}`, "", 404)
	propertyRequest("admin", "PUT", targetPath+"/private", `{"value":"Administrator property"}`, "", 204)
	// A lowercase navigation name is syntactically a property segment,
	// but its deletion is not permitted as a structural write.
	sql("UPDATE catalog_one_to_many_relationships SET referencing_navigation='batchparent' WHERE id=$1", lookupRelationship)
	lowerRef := "PUT " + targetPath + "/batchparent/$ref HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + firstBody
	expect("reader", true, 204, "", lowerRef)
	propertyRequest("reader", "DELETE", targetPath+"/batchparent", "", "", 400)
	readRecord(targetPath+"/batchparent", 200)
	expect("reader", true, 204, "", changeDelete(targetPath+"/batchparent/$ref"))
	sql("UPDATE catalog_one_to_many_relationships SET referencing_navigation='batchParent' WHERE id=$1", lookupRelationship)
	propertyPut := func(path, body, version string) string {
		header := ""
		if version != "" {
			header = "If-Match: " + version + "\r\n"
		}
		return "PUT " + path + " HTTP/1.1\r\n" + header + "Content-Type: application/json\r\n\r\n" + body
	}
	propTag, propBody := readRecord(targetPath, 200)
	expect("reader", false, 403, "2", propertyPut(targetPath+"/note", `{"value":"Rollback"}`, propTag), changeDelete(targetPath+"/private"))
	expect("reader", false, 412, "2", propertyPut(targetPath+"/note", `{"value":"Rollback"}`, propTag), propertyPut(targetPath+"/note", `{"value":"Stale"}`, propTag))
	if version, body := readRecord(targetPath, 200); version != propTag || body != propBody {
		t.Fatal("failed property changeset did not rollback")
	}
	// Dataverse documents property PUT on a Content-ID-created record.
	propertyCreate := changePost(postPath, `{"title":"Property dependency","note":"Before"}`)
	ok, propertyResults := exec("reader", propertyCreate, propertyPut("$1/note", `{"value":"After"}`, "*"),
		propertyPut(propertyAlias+"/note", `{"value":"Alias property"}`, "*"))
	if !ok || len(propertyResults) != 3 || propertyResults[1].header.Get("OData-EntityId") != "" ||
		propertyResults[2].header.Get("OData-EntityId") != "" {
		t.Fatalf("property changeset: %+v", propertyResults)
	}
	propertyCreatedPath := propertyResults[0].header.Get("OData-EntityId")
	if _, body := readRecord(propertyCreatedPath, 200); !strings.Contains(body, "After") {
		t.Fatal("deferred property source did not update")
	}
	if _, body := readRecord(propertyAlias, 200); !strings.Contains(body, "Alias property") {
		t.Fatal("alternate property source did not update")
	}
	expect("reader", true, 204, "", changeDelete(propertyCreatedPath+"/note"))
	if _, body := readRecord(propertyCreatedPath, 200); !strings.Contains(body, `"note":null`) {
		t.Fatal("batch property DELETE did not clear field")
	}
	expect("reader", true, 204, "", changeDelete(propertyCreatedPath))
	rowCount(13)
	// Delete must roll back when a later write to the deleted row fails.
	deleteTag, deleteBody := readRecord(deletePath, 200)
	sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='batch_targets' AND operation='delete'", role)
	expect("reader", false, 403, "2", patchOp(deletePath, "*", `{"title":"Unauthorized delete"}`), changeDelete(deletePath))
	if tag, body := readRecord(deletePath, 200); tag != deleteTag || body != deleteBody {
		t.Fatal("delete grant denial did not roll back preceding patch")
	}
	sql("INSERT INTO role_grants VALUES ($1,'batch_targets','delete','global')", role)
	deleteOp := "DELETE " + deletePath + " HTTP/1.1\r\nIf-Match: " + deleteTag + "\r\n\r\n"
	expect("reader", false, 404, "2", deleteOp, patchOp(deletePath, "*", `{"title":"No row"}`))
	if tag, body := readRecord(deletePath, 200); tag != deleteTag || body != deleteBody {
		t.Fatal("delete was not rolled back")
	}
	expect("reader", true, 204, "", "DELETE "+apiPath+"batch_targets(title='Delete%20target') HTTP/1.1\r\nIf-Match: "+deleteTag+"\r\n\r\n")
	readRecord(deletePath, 404)
	sql("DELETE FROM role_grants WHERE role_id=$1 AND entity='batch_targets' AND operation='read'", role)
	expect("reader", false, 403, "2", first, third)
	count(3)
	countThird(0)
	standalone := func(method, path, body string, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer reader")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("standalone %s got %d want %d", path, res.StatusCode, status)
		}
	}
	standalone("POST", firstPath, firstBody, 204)
	standalone("POST", thirdPath, thirdBody, 403)
	count(4)
	countThird(0)
	standalone("DELETE", firstRemove, "", 204)
	count(3)
	// Mixed batches execute in wire order, but each independent write or
	// changeset has its own transaction. The failed group rolls back its
	// tentative removal, not the prior independent association.
	runMixed := func(preference string, want int, groups ...mixedTestGroup) []mixedTestResult {
		t.Helper()
		media, body := mixedBatchBody(t, groups...)
		req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+apiPath+"$batch", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", media)
		req.Header.Set("Authorization", "Bearer reader")
		if preference != "" {
			req.Header.Set("Prefer", preference)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if want != 200 {
			if res.StatusCode != want {
				t.Fatalf("mixed request status %d want %d", res.StatusCode, want)
			}
			return nil
		}
		return readMixedResults(t, res)
	}
	independent := func(op string) mixedTestGroup { return mixedTestGroup{operations: []string{op}} }
	atomic := func(ops ...string) mixedTestGroup { return mixedTestGroup{atomic: true, operations: ops} }
	ordered := []mixedTestGroup{
		independent(first), atomic(removeFirst, third),
		independent(batchGET(strings.TrimSuffix(firstPath, "/$ref") + "/$count")), independent(removeFirst),
	}
	results := runMixed("", 200, ordered...)
	if len(results) != 2 || results[0].results[0].status != 204 || results[1].atomic ||
		results[1].results[0].status != 403 || results[1].results[0].id != "2" {
		t.Fatalf("unexpected stop-on-error: %+v", results)
	}
	count(4)
	countThird(0)
	standalone("DELETE", firstRemove, "", 204)
	results = runMixed("odata.continue-on-error", 200, ordered...)
	if len(results) != 4 || results[0].results[0].status != 204 || results[1].results[0].status != 403 ||
		results[2].results[0].status != 200 || strings.TrimSpace(results[2].results[0].body) != "1" || results[3].results[0].status != 204 {
		t.Fatalf("unexpected continue-on-error: %+v", results)
	}
	count(3)
	countThird(0)
	results = runMixed("", 200, atomic(first, second), independent(batchGET(strings.TrimSuffix(firstPath, "/$ref")+"/$count")), atomic(removeFirst, removeSecond))
	if len(results) != 3 || !results[0].atomic || len(results[0].results) != 2 || !results[2].atomic || len(results[2].results) != 2 ||
		results[1].results[0].status != 200 || strings.TrimSpace(results[1].results[0].body) != "2" {
		t.Fatalf("mixed success: %+v", results)
	}
	count(3)
	// Structural preflight and maximum possible response reservation
	// happen before the first association, even if continue-on-error set.
	runMixed("odata.continue-on-error", 400, independent(first), independent(strings.Replace(first, "Content-Type:", "Authorization: Bearer admin\r\nContent-Type:", 1)))
	count(3)
	groups := []mixedTestGroup{independent(first)}
	for range 4 {
		groups = append(groups, independent(batchGET("WhoAmI")))
	}
	runMixed("odata.continue-on-error", 413, groups...)
	count(3)

	// The two directions independently require AppendTo on their source.
	if _, err := db.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='appendto'`, role); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'navigation_parents','appendto','global')`, role); err != nil {
			t.Error(err)
		}
	}()
	expect("reader", false, 403, "2", first, second)
	count(3)
	// The locally assigned system administrator can perform both in the
	// same transaction even though the reader's grant is revoked.
	expect("admin", true, 204, "", first, second)
	count(5)
	expect("admin", true, 204, "", removeFirst, removeSecond)
	count(3)
}
