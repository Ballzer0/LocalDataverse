package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Ballzer0/LocalDataverse/internal/store"
)

// This uses a real PostgreSQL database and the actual HTTP/policy path. Only the
// Identity Provider boundary is synthetic; the cryptographic verifier has its own tests.
func TestPostgresHTTPBoundary(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not set")
	}
	ctx := context.Background()
	db, e := store.Open(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(db.Close)
	// Fixtures use their own connection; HTTP code has no raw database handle.
	fixtures, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(fixtures.Close)
	if e = db.Migrate(); e != nil {
		t.Fatal(e)
	}
	const unit = "33333333-3333-4333-8333-333333333333"
	const role = "http-test-reader"
	statements := []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO business_units(id) VALUES ($1)", []any{unit}},
		{"INSERT INTO principals(id,business_unit) VALUES ($1,$3),($2,$3)", []any{adminID, readerID, unit}},
		{"INSERT INTO roles(id) VALUES ($1)", []any{role}},
		{"INSERT INTO principal_roles VALUES ($1,'systemadministrator')", []any{adminID}},
		{"INSERT INTO group_roles(group_id,role_id,business_unit) VALUES ($1,$2,$3)", []any{testGroup, role, unit}},
		{"INSERT INTO role_grants VALUES ($1,'accounts','read','global')", []any{role}},
	}
	t.Cleanup(func() {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM accounts WHERE owner_id=$1", []any{adminID}},
			{"DELETE FROM principal_roles WHERE principal_id=$1", []any{adminID}},
			{"DELETE FROM group_roles WHERE group_id=$1", []any{testGroup}},
			{"DELETE FROM role_grants WHERE role_id=$1", []any{role}},
			{"DELETE FROM roles WHERE id=$1", []any{role}},
			{"DELETE FROM principals WHERE id IN ($1,$2)", []any{adminID, readerID}},
			{"DELETE FROM business_units WHERE id=$1", []any{unit}},
		} {
			if _, e := fixtures.Exec(ctx, q.sql, q.args...); e != nil {
				t.Error(e)
			}
		}
	})
	for _, q := range statements {
		if _, e := fixtures.Exec(ctx, q.sql, q.args...); e != nil {
			t.Fatal(e)
		}
	}
	srv := httptest.NewServer(New(testVerifier{}, db))
	defer srv.Close()
	request := func(method, path, token, body string, want int) (http.Header, string) {
		t.Helper()
		req, e := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, e := srv.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		out := new(strings.Builder)
		if _, e = io.Copy(out, res.Body); e != nil {
			t.Fatal(e)
		}
		if res.StatusCode != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, res.StatusCode, want, out)
		}
		return res.Header, out.String()
	}
	headers, _ := request("POST", apiPath+"accounts", "admin", `{"name":"integration-http","secret":"integration-confidential"}`, 204)
	path := headers.Get("OData-EntityId")
	if !strings.HasPrefix(path, apiPath+"accounts(") {
		t.Fatalf("bad entity location %q", path)
	}
	_, visible := request("GET", path+"?$select=name,secret", "reader", "", 200)
	if !strings.Contains(visible, "integration-http") || strings.Contains(visible, "integration-confidential") {
		t.Fatal("incorrect group or secured field handling")
	}
	request("PATCH", path, "reader", `{"name":"denied"}`, 403)
	request("DELETE", path, "reader", "", 403)
	request("PATCH", path, "admin", `{"name":"changed","secret":null}`, 204)
	_, updated := request("GET", path, "admin", "", 200)
	if !strings.Contains(updated, "changed") || strings.Contains(updated, "integration-confidential") {
		t.Fatal("authorized update not applied")
	}
	if _, e = fixtures.Exec(ctx, "DELETE FROM group_roles WHERE group_id=$1", testGroup); e != nil {
		t.Fatal(e)
	}
	request("GET", path, "reader", "", 403)
	request("GET", path, "unknown", "", 403)
	request("DELETE", path, "admin", "", 204)
}
