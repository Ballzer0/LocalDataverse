package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ballzer0/LocalDataverse/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deliberately separate from the ordinary integration DSN. This is an
// opt-in, serial, synthetic workload against a freshly created database.
// The database is left for operator inspection; the dedicated login is
// removed. Never point it at an existing application database.
func TestPostgresBulkScale100k(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_BULK_SCALE_DSN")
	if dsn == "" {
		t.Skip("set LOCALDATAVERSE_BULK_SCALE_DSN to a new ldv_bulk_* database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" || u.User == nil || !strings.HasPrefix(strings.TrimPrefix(u.Path, "/"), "ldv_bulk_") || u.Query().Has("user") || u.Query().Has("password") {
		t.Fatal("expected a PostgreSQL URL DSN for a new ldv_bulk_* database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var name string
	var empty bool
	if err = db.QueryRow(ctx, `SELECT current_database(),NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname NOT LIKE 'pg_%' AND n.nspname<>'information_schema' AND c.relkind IN ('r','p','v','m','f','S'))`).Scan(&name, &empty); err != nil || !empty || !strings.HasPrefix(name, "ldv_bulk_") {
		t.Fatal("benchmark requires a fresh empty ldv_bulk_* database")
	}
	operator, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Close()
	if err = operator.Migrate(); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const table = "b11c7023-51ab-43dc-a871-000000000001"
	const unit = "b11c7023-51ab-43dc-a871-000000000002"
	const role = "bulk-scale-writer"
	const set = "bulk_scale_rows"
	const logical = "bulk_scale_row"
	const initialVersion = "b11c7023-51ab-43dc-a871-000000000003"
	const rows = 100000
	const chunk = 1000
	exec(`CREATE TABLE record_data.bulk_scale_rows(id uuid PRIMARY KEY,quantity integer NOT NULL,label text NOT NULL,private_note text NOT NULL,_ldv_version uuid NOT NULL)`)
	exec(`INSERT INTO record_data.bulk_scale_rows SELECT ('b11c7023-51ab-43dc-a872-'||lpad(to_hex(i),12,'0'))::uuid,i,'fixture-'||i,'unchanged',$1 FROM generate_series(1,100000) i`, initialVersion)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.bulk_scale_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`ANALYZE record_data.bulk_scale_rows`)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name) VALUES($1,$2,'BulkScaleRow',$3,'id','label','OrganizationOwned',$3)`, table, logical, set)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured,allow_custom_update) VALUES
 (gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true,false,false),
 (gen_random_uuid(),$1,'quantity','Quantity','Integer',false,false,true),
 (gen_random_uuid(),$1,'label','Label','String',false,false,true),
 (gen_random_uuid(),$1,'private_note','PrivateNote','String',false,true,true)`, table)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_update,allow_update_multiple,emit_version) VALUES($1,$2,true,true,true)`, table, set)
	exec(`INSERT INTO business_units(id) VALUES($1)`, unit)
	exec(`INSERT INTO principals(id,business_unit) VALUES($1,$2)`, readerID, unit)
	exec(`INSERT INTO roles(id) VALUES($1)`, role)
	exec(`INSERT INTO group_roles(group_id,role_id,business_unit) VALUES($1,$2,$3)`, testGroup, role, unit)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','global'),($1,$2,'read','global')`, role, set)
	var entropy [32]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		t.Fatal(err)
	}
	runtimeRole := "ldv_scale_" + hex.EncodeToString(entropy[:8])
	password := hex.EncodeToString(entropy[8:])
	ident := pgx.Identifier{runtimeRole}.Sanitize()
	exec("CREATE ROLE " + ident + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '" + password + "'")
	defer func() {
		// The main context may have expired; remove only the fresh role even
		// on failure. Never drop the database or other application objects.
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		for _, q := range []string{"DROP OWNED BY " + ident, "DROP ROLE " + ident} {
			if _, err := db.Exec(cleanup, q); err != nil {
				t.Error("benchmark login cleanup failed")
			}
		}
	}()
	exec("REVOKE TEMPORARY ON DATABASE " + pgx.Identifier{name}.Sanitize() + " FROM PUBLIC")
	if err = operator.GrantRuntime(ctx, runtimeRole); err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(runtimeRole, password)
	runtime, err := store.Open(ctx, u.String())
	if err != nil {
		t.Fatal("restricted runtime connection failed")
	}
	defer runtime.Close()
	if err = runtime.ValidateRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	// Optional database profiler installed by operator after the test
	// (pg_stat_statements must be preloaded before server start). No
	// production code or tests need the extension.
	t.Logf("synthetic benchmark runtime role=%s rows=%d chunk=%d", runtimeRole, rows, chunk)
	srv := httptest.NewServer(New(testVerifier{}, runtime, runtime))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 2 * time.Minute
	id := func(i int) string { return fmt.Sprintf("b11c7023-51ab-43dc-a872-%012x", i) }
	post := func(payload string, want int) time.Duration {
		t.Helper()
		r, e := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+base+set+"/"+updateMultipleAction, strings.NewReader(payload))
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("Authorization", "Bearer reader")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("If-None-Match", "null")
		start := time.Now()
		res, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		raw, e := io.ReadAll(io.LimitReader(res.Body, 8192))
		if e != nil || res.StatusCode != want || want == 204 && len(raw) != 0 {
			t.Fatalf("status %d want %d: %s (%v)", res.StatusCode, want, raw, e)
		}
		return time.Since(start)
	}
	payload := func(start, end, delta int) []string {
		out := make([]string, 0, end-start+1)
		for i := start; i <= end; i++ {
			out = append(out, bulkTarget(logical, "id", id(i), fmt.Sprintf(`"quantity":%d,"label":"fixture-%d"`, i+delta, i)))
		}
		return out
	}
	assertCounts := func(delta int, versioned bool) {
		t.Helper()
		// Derive expected identity and values from every physical row, not
		// the number of successful HTTP statuses or a checksum alone.
		var total, correct, versions int
		err := db.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE quantity=('x'||right(id::text,12))::bit(48)::bigint+$1 AND label='fixture-'||(('x'||right(id::text,12))::bit(48)::bigint)::text AND private_note='unchanged'),
    count(*) FILTER(WHERE _ldv_version<>$2) FROM record_data.bulk_scale_rows`, delta, initialVersion).Scan(&total, &correct, &versions)
		wantVersions := 0
		if versioned {
			wantVersions = rows
		}
		if err != nil || total != rows || correct != rows || versions != wantVersions {
			t.Fatalf("database verification total=%d correct=%d changed_versions=%d want=%d: %v", total, correct, versions, wantVersions, err)
		}
	}
	assertCounts(0, false)
	// First prove late denial and missing identity roll back a full chunk,
	// including private columns and version changes.
	prefix := payload(1, chunk-1, rows)
	denied := append(append([]string(nil), prefix...), bulkTarget(logical, "id", id(chunk), `"private_note":"forbidden"`))
	post(bulkBody(denied...), 403)
	assertCounts(0, false)
	missing := append(append([]string(nil), prefix...), bulkTarget(logical, "id", id(rows+1), `"quantity":2`))
	post(bulkBody(missing...), 404)
	assertCounts(0, false)
	latencies := make([]time.Duration, 0, rows/chunk)
	start := time.Now()
	for i := 1; i <= rows; i += chunk {
		latencies = append(latencies, post(bulkBody(payload(i, i+chunk-1, rows)...), 204))
		if len(latencies)%10 == 0 {
			t.Logf("committed %d/%d rows (%.1f s)", i+chunk-1, rows, time.Since(start).Seconds())
		}
	}
	elapsed := time.Since(start)
	assertCounts(rows, true)
	slices.Sort(latencies)
	t.Logf("bulk scale: records=%d requests=%d elapsed=%s records/s=%.1f p50=%s p95=%s max=%s", rows, len(latencies), elapsed.Round(time.Millisecond), float64(rows)/elapsed.Seconds(), latencies[(len(latencies)-1)/2].Round(time.Millisecond), latencies[(len(latencies)*95+99)/100-1].Round(time.Millisecond), latencies[len(latencies)-1].Round(time.Millisecond))
	// Confirm revocation is observed by the next request, without
	// permitting a successful prefix from a former privilege snapshot.
	versionDigest := func() string {
		t.Helper()
		var digest string
		if err := db.QueryRow(ctx, `SELECT md5(string_agg(id::text||_ldv_version::text,'' ORDER BY id)) FROM record_data.bulk_scale_rows`).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		return digest
	}
	before := versionDigest()
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, set)
	post(bulkBody(payload(1, chunk, 2*rows)...), 403)
	assertCounts(rows, true)
	if versionDigest() != before {
		t.Fatal("revoked request changed record versions")
	}
}
