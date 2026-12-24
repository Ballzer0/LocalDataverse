package api

import (
	"context"
	"fmt"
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
			"DELETE FROM role_grants WHERE entity='batch_targets'",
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
	sql("CREATE TABLE record_data.batch_targets(id uuid PRIMARY KEY,title text NOT NULL)")
	sql("INSERT INTO record_data.batch_targets VALUES ($1,'Batch target')", targetID)
	sql(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES ($1,'batch_target','BatchTarget','batch_targets','id','title','OrganizationOwned','batch_targets')`, tableID)
	sql(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id)
		SELECT gen_random_uuid(),$1,col,col,kind,col='id' FROM (VALUES ('id','Uniqueidentifier'),('title','String')) v(col,kind)`, tableID)
	sql("INSERT INTO catalog_record_routes(table_id,relation_name) VALUES ($1,'batch_targets')", tableID)
	sql(`CREATE TABLE record_data.batch_edges(source_id uuid NOT NULL REFERENCES record_data.fixture_records(id),
		target_id uuid NOT NULL REFERENCES record_data.batch_targets(id), UNIQUE(source_id,target_id))`)
	sql(`INSERT INTO catalog_many_to_many_relationships VALUES ($1,'Fixture_BatchMany',$2,$3,'source_id','target_id','batchTargets','batchSources','batch_edges',true,true)`, relationshipID, sourceTable, tableID)
	sql(`INSERT INTO role_grants VALUES ($1,'batch_targets','read','global'),($1,'batch_targets','write','global'),($1,'batch_targets','append','global')`, role)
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
