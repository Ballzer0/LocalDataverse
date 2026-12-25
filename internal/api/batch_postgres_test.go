package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Use the existing migration-managed custom record and its scoped reader
// grants. Exercise the real HTTP wire rather than a mock record backend.
func testPostgresReadBatch(t *testing.T, ctx context.Context, srv *httptest.Server, fixtures *pgxpool.Pool,
	recordPath, collectionPath, etag, role string) {
	t.Helper()
	execute := func(token string, operations ...string) []batchResult {
		t.Helper()
		media, body := batchBody(t, operations...)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+apiPath+"$batch", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", media)
		req.Header.Set("Prefer", "odata.continue-on-error")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return readBatchResults(t, resp.StatusCode, resp.Header, resp.Body)
	}
	ops := []string{
		batchGET("EntityDefinitions(LogicalName='testcatalogroute')?$select=LogicalName"),
		batchGET(srv.URL + recordPath + "?$select=title,private"),
		"GET " + recordPath + "?$select=title HTTP/1.1\r\nIf-None-Match: " + etag + "\r\n\r\n",
		batchGET(collectionPath + "/$count?$filter=" + url.QueryEscape("private eq 'hidden'")),
		batchGET("WhoAmI"),
		"GET " + collectionPath + "?$select=title HTTP/1.1\r\nPrefer: odata.maxpagesize=1\r\n\r\n",
	}
	res := execute("reader", ops...)
	if len(res) != len(ops) || res[0].status != 200 || !strings.Contains(res[0].body, "testcatalogroute") ||
		res[1].status != 200 || strings.Contains(res[1].body, "\"private\":") || res[1].header.Get("ETag") != etag ||
		res[2].status != 304 || res[2].body != "" || res[2].header.Get("ETag") != etag ||
		res[3].status != 403 || res[4].status != 200 || !strings.Contains(res[4].body, readerID) ||
		res[5].status != 200 || res[5].header.Get("Preference-Applied") != "odata.maxpagesize=1" {
		t.Fatalf("unexpected PostgreSQL batch result: %+v", res)
	}
	admin := execute("admin", ops...)
	if len(admin) != len(ops) || admin[1].status != 200 || !strings.Contains(admin[1].body, "\"private\":") || admin[3].status != 200 {
		t.Fatalf("administrator batch did not follow normal grants: %+v", admin)
	}

	rawOps := []string{batchGET(recordPath + "/id/$value"), batchGET(recordPath + "/private/$value"), batchGET("WhoAmI")}
	raw := execute("reader", rawOps...)
	if len(raw) != 3 || raw[0].status != 200 || !strings.HasPrefix(raw[0].header.Get("Content-Type"), "text/plain") ||
		!guid.MatchString(raw[0].body) || raw[1].status != 404 || raw[2].status != 200 {
		t.Fatalf("raw property batch: %+v", raw)
	}
	raw = execute("admin", rawOps...)
	if len(raw) != 3 || raw[1].status != 204 || raw[1].body != "" {
		t.Fatalf("administrator raw batch: %+v", raw)
	}
	jsonOps := []string{batchGET(recordPath + "/id"), batchGET(recordPath + "/private"), batchGET("WhoAmI")}
	values := execute("reader", jsonOps...)
	if len(values) != 3 || values[0].status != 200 || !strings.Contains(values[0].body, `"value":"`) || values[1].status != 404 || values[2].status != 200 {
		t.Fatalf("JSON property batch: %+v", values)
	}
	values = execute("admin", jsonOps...)
	if len(values) != 3 || values[1].status != 204 || values[1].body != "" {
		t.Fatalf("administrator JSON property batch: %+v", values)
	}
	if _, err := fixtures.Exec(ctx, "DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'", role); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := fixtures.Exec(ctx, "INSERT INTO role_grants VALUES ($1,'fixture_records','read','global')", role); err != nil {
			t.Error(err)
		}
	}()
	raw = execute("reader", rawOps...)
	if len(raw) != 3 || raw[0].status != 403 || raw[1].status != 403 || raw[2].status != 200 {
		t.Fatalf("revoked raw batch: %+v", raw)
	}
	values = execute("reader", jsonOps...)
	if len(values) != 3 || values[0].status != 403 || values[1].status != 403 || values[2].status != 200 {
		t.Fatalf("revoked JSON property batch: %+v", values)
	}
	res = execute("reader", ops...)
	if len(res) != len(ops) || res[0].status != 200 || res[1].status != 403 || res[2].status != 403 ||
		res[3].status != 403 || res[4].status != 200 || res[5].status != 403 {
		t.Fatalf("revoked grant not respected in batch: %+v", res)
	}
}
