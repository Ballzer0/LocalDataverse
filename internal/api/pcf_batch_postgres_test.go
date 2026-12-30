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

// Exercise an application-scale transaction over the real HTTP and
// PostgreSQL path. The caller's fixture provides two distinct enabled
// N:N relationships from a source and an independently writable target.
func testPCFScaleBatch(t *testing.T, ctx context.Context, srv *httptest.Server, db *pgxpool.Pool, role, source, collection, finalPath, finalBody string) {
	t.Helper()
	const anchorID = "c872237d-249a-43d4-9e05-bd80e3cda599"
	const prefix = "PCF batch "
	targetSet := apiPath + "batch_targets"
	anchor := targetSet + "(" + anchorID + ")"
	key := func(path string) string {
		t.Helper()
		i := strings.LastIndex(path, "(")
		if i < 0 || !strings.HasSuffix(path, ")") || !guid.MatchString(path[i+1:len(path)-1]) {
			t.Fatalf("bad fixture record identity %q", path)
		}
		return path[i+1 : len(path)-1]
	}
	sourceID := key(source)
	var ref struct {
		ID string `json:"@odata.id"`
	}
	if err := json.Unmarshal([]byte(finalBody), &ref); err != nil {
		t.Fatal(err)
	}
	parentID := key(ref.ID)
	sql := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Check cleanup won't remove any pre-existing edge or record.
	var exists bool
	if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM record_data.fixture_intersect WHERE child_id=$1 AND parent_id=$2)
		OR EXISTS(SELECT 1 FROM record_data.batch_targets WHERE id=$3 OR title LIKE $4)`, sourceID, parentID, anchorID, prefix+"%").Scan(&exists); err != nil || exists {
		t.Fatalf("PCF fixture not isolated: %v %v", exists, err)
	}
	defer func() {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO role_grants VALUES($1,'navigation_parents','read','global') ON CONFLICT DO NOTHING`, []any{role}},
			{`DELETE FROM record_data.fixture_intersect WHERE child_id=$1 AND parent_id=$2`, []any{sourceID, parentID}},
			{`DELETE FROM record_data.batch_edges e USING record_data.batch_targets r WHERE e.target_id=r.id AND r.title LIKE $1`, []any{prefix + "%"}},
			{`DELETE FROM record_data.batch_targets WHERE id=$1 OR title LIKE $2`, []any{anchorID, prefix + "%"}},
		} {
			if _, err := db.Exec(ctx, q.sql, q.args...); err != nil {
				t.Error(err)
			}
		}
	}()
	sql(`INSERT INTO record_data.batch_targets(id,title,note) VALUES($1,$2,'original')`, anchorID, prefix+"anchor")
	type state struct{ records, edges, finalEdges, source, parent, unrelatedRecords, unrelatedEdges, anchorVersion string }
	snapshot := func() state {
		t.Helper()
		var s state
		err := db.QueryRow(ctx, `SELECT
			COALESCE((SELECT jsonb_agg(to_jsonb(r) ORDER BY id)::text FROM record_data.batch_targets r),'[]'),
			COALESCE((SELECT jsonb_agg(to_jsonb(e) ORDER BY source_id,target_id)::text FROM record_data.batch_edges e),'[]'),
			COALESCE((SELECT jsonb_agg(to_jsonb(e) ORDER BY child_id,parent_id)::text FROM record_data.fixture_intersect e),'[]'),
			(SELECT to_jsonb(r)::text FROM record_data.fixture_records r WHERE id=$1),
			(SELECT to_jsonb(r)::text FROM record_data.navigation_parents r WHERE id=$2),
			COALESCE((SELECT jsonb_agg(to_jsonb(r) ORDER BY id)::text FROM record_data.batch_targets r WHERE title NOT LIKE $3),'[]'),
			COALESCE((SELECT jsonb_agg(to_jsonb(e) ORDER BY child_id,parent_id)::text FROM record_data.fixture_intersect e WHERE NOT (child_id=$1 AND parent_id=$2)),'[]'),
			(SELECT _ldv_version::text FROM record_data.batch_targets WHERE id=$4)`, sourceID, parentID, prefix+"%", anchorID).Scan(&s.records, &s.edges, &s.finalEdges, &s.source, &s.parent, &s.unrelatedRecords, &s.unrelatedEdges, &s.anchorVersion)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	send := func(media, body, prefer string, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+apiPath+"$batch", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer reader")
		req.Header.Set("Content-Type", media)
		if prefer != "" {
			req.Header.Set("Prefer", prefer)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			t.Fatalf("PCF batch HTTP %d want %d: %s", resp.StatusCode, want, raw)
		}
		return resp
	}
	patch := func(path, note string) string {
		return "PATCH " + path + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + fmt.Sprintf(`{"note":%q}`, note)
	}
	// 32 generated rows, each updated through its own earlier Content-ID
	// and associated through a private N:N bridge. Three updates also
	// modify a pre-existing versioned row, whose version must roll back.
	// Capture the API's actual opaque version for the first update.
	// Replaying exactly that condition after failure independently
	// demonstrates the original anchor version was preserved.
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+anchor, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer reader")
	initialResponse, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	initialTag := initialResponse.Header.Get("ETag")
	initialResponse.Body.Close()
	if initialResponse.StatusCode != 200 || initialTag == "" {
		t.Fatalf("missing initial anchor ETag: %d %q", initialResponse.StatusCode, initialTag)
	}
	ops := []string{strings.Replace(patch(anchor, "first"), "If-Match: *", "If-Match: "+initialTag, 1)}
	for i := 0; i < 32; i++ {
		id := len(ops) + 1
		ops = append(ops,
			changePost(targetSet, fmt.Sprintf(`{"title":%q,"note":"created"}`, fmt.Sprintf("%s%02d", prefix, i))),
			patch(fmt.Sprintf("$%d", id), fmt.Sprintf("patched-%02d", i)),
			changePost(collection, fmt.Sprintf(`{"@odata.id":"$%d"}`, id)))
	}
	ops = append(ops, patch(anchor, "second"), patch(anchor, "third"), changePost(finalPath, finalBody))
	if len(ops) != 100 {
		t.Fatal("expected exactly 100 operations")
	}
	media, body := changesetBody(t, ops...)
	original := snapshot()
	// Only the final target's Read privilege is withdrawn. All prefix
	// mutations must be rolled back, including every existing version.
	sql(`DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='read'`, role)
	resp := send(media, body, "odata.continue-on-error", 200)
	ok, results := readChangesetResults(t, resp)
	resp.Body.Close()
	if ok || len(results) != 1 || results[0].id != "100" || results[0].status != 403 || results[0].header.Get("OData-EntityId") != "" {
		t.Fatalf("PCF final association denial: %+v", results)
	}
	if got := snapshot(); got != original {
		t.Fatal("failed 100-member changeset changed row data, versions or edge state")
	}
	// Restore exactly the revoked grant and replay the identical bytes.
	sql(`INSERT INTO role_grants VALUES($1,'navigation_parents','read','global')`, role)
	resp = send(media, body, "", 200)
	ok, results = readChangesetResults(t, resp)
	resp.Body.Close()
	if !ok || len(results) != len(ops) {
		t.Fatalf("PCF success count %d success=%v", len(results), ok)
	}
	for i, r := range results {
		if r.id != fmt.Sprint(i+1) || r.status != 204 || r.body != "" {
			t.Fatalf("PCF response part %d: %+v", i+1, r)
		}
	}
	identities := map[string]bool{}
	for i := 0; i < 32; i++ {
		offset := 1 + 3*i
		canonical := results[offset].header.Get("OData-EntityId")
		if !strings.HasPrefix(canonical, targetSet+"(") || identities[canonical] ||
			results[offset+1].header.Get("OData-EntityId") != canonical || results[offset+2].header.Get("OData-EntityId") != "" {
			t.Fatalf("PCF identity mismatch at %d: %+v", i, results[offset:offset+3])
		}
		identities[canonical] = true
		var title, note, version string
		var edges int
		err := db.QueryRow(ctx, `SELECT r.title,r.note,r._ldv_version::text,(SELECT count(*) FROM record_data.batch_edges e WHERE e.target_id=r.id AND e.source_id=$2)
			FROM record_data.batch_targets r WHERE id=$1`, key(canonical), sourceID).Scan(&title, &note, &version, &edges)
		if err != nil || title != fmt.Sprintf("%s%02d", prefix, i) || note != fmt.Sprintf("patched-%02d", i) || !guid.MatchString(version) || edges != 1 {
			t.Fatalf("PCF persisted row %d: %s %s %s edges=%d %v", i, title, note, version, edges, err)
		}
	}
	for _, i := range []int{0, 97, 98} {
		if results[i].header.Get("OData-EntityId") != anchor {
			t.Fatalf("wrong anchor identity at %d", i)
		}
	}
	if results[99].header.Get("OData-EntityId") != "" {
		t.Fatal("final edge emitted record identity")
	}
	var countRows, countLinks, countFinal int
	if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM record_data.batch_targets WHERE title LIKE $1),
		(SELECT count(*) FROM record_data.batch_edges),
		(SELECT count(*) FROM record_data.fixture_intersect WHERE child_id=$2 AND parent_id=$3)`, prefix+"%", sourceID, parentID).Scan(&countRows, &countLinks, &countFinal); err != nil || countRows != 33 || countLinks != 32 || countFinal != 1 {
		t.Fatalf("PCF state: %d rows %d links %d final: %v", countRows, countLinks, countFinal, err)
	}
	after := snapshot()
	if after.source != original.source || after.parent != original.parent ||
		after.unrelatedRecords != original.unrelatedRecords || after.unrelatedEdges != original.unrelatedEdges {
		t.Fatal("association modified unrelated records, edges, endpoint data or version")
	}
	anchorState := func() (string, string) {
		t.Helper()
		var note, version string
		if err := db.QueryRow(ctx, `SELECT note,_ldv_version::text FROM record_data.batch_targets WHERE id=$1`, anchorID).Scan(&note, &version); err != nil {
			t.Fatal(err)
		}
		return note, version
	}
	note, version := anchorState()
	if note != "third" || version == original.anchorVersion || !guid.MatchString(version) {
		t.Fatal("anchor did not persist ordered updates and new version")
	}
	// The response budget, not the actual tiny body sizes, controls
	// mixed-envelope admission. Three independent reads fit alongside
	// a write, and a fourth rejects before even the first mutation.
	group := func(op string) mixedTestGroup { return mixedTestGroup{operations: []string{op}} }
	tinyRead := group(batchGET(anchor + "/note/$value"))
	groups := []mixedTestGroup{group(patch(anchor, "mixed-success")), tinyRead, tinyRead, tinyRead}
	media, body = mixedBatchBody(t, groups...)
	resp = send(media, body, "", 200)
	mixed := readMixedResults(t, resp)
	resp.Body.Close()
	if len(mixed) != 4 || len(mixed[0].results) != 1 || mixed[0].results[0].status != 204 || mixed[0].results[0].header.Get("OData-EntityId") != anchor {
		t.Fatalf("three-read mixed response: %+v", mixed)
	}
	for i, g := range mixed[1:] {
		if g.atomic || len(g.results) != 1 || g.results[0].status != 200 || g.results[0].body != "mixed-success" {
			t.Fatalf("mixed read %d: %+v", i, g)
		}
	}
	note, version = anchorState()
	if note != "mixed-success" || version == after.anchorVersion || !guid.MatchString(version) {
		t.Fatal("three-read write or version change not committed")
	}
	groups[0] = group(patch(anchor, "must-not-execute"))
	groups = append(groups, tinyRead)
	media, body = mixedBatchBody(t, groups...)
	resp = send(media, body, "odata.continue-on-error", 413)
	resp.Body.Close()
	if got, token := anchorState(); got != note || token != version {
		t.Fatal("4-read mixed preflight committed a write")
	}
	// The same four tiny reads succeed without any mutation; read-only
	// batches retain dynamic bounds and need no precommit reservation.
	media, body = mixedBatchBody(t, groups[1:]...)
	resp = send(media, body, "", 200)
	mixed = readMixedResults(t, resp)
	resp.Body.Close()
	if len(mixed) != 4 {
		t.Fatalf("read-only comparison count %d", len(mixed))
	}
	for i, g := range mixed {
		if g.atomic || len(g.results) != 1 || g.results[0].status != 200 || g.results[0].body != "mixed-success" {
			t.Fatalf("read-only comparison %d: %+v", i, g)
		}
	}
}
