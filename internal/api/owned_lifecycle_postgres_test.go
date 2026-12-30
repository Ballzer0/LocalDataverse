package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedLifecycleReads(t *testing.T, ctx context.Context, db *pgxpool.Pool,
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
		var v map[string]any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	path := base + f.childSet
	row := path + "(" + f.id(4) + ")"
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.childTable, f.id(4), readerID)
	get(row, "reader", 200)
	// A stale legacy share cannot silently opt into the tracked registry.
	stale := "df27e30a-25f0-4cb9-b264-d38aad7e5399"
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, f.childTable, stale, readerID)
	optIn := func() error {
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		for _, q := range []string{
			`LOCK TABLE record_data.owned_read_rows IN ACCESS EXCLUSIVE MODE`,
			`SET CONSTRAINTS owned_share_lifecycle_route DEFERRED`,
			`UPDATE catalog_record_routes SET allow_owned_lifecycle=true WHERE table_id='` + f.childTable + `'`,
			`INSERT INTO ldv_internal.custom_record_identities(table_id,record_id,relation_name,primary_id)
				SELECT '` + f.childTable + `',id,'owned_read_rows','id' FROM record_data.owned_read_rows`,
			`UPDATE custom_record_shares sh SET lifecycle=true,lifecycle_generation=ri.generation_id FROM ldv_internal.custom_record_identities ri
				WHERE sh.table_id='` + f.childTable + `' AND ri.table_id=sh.table_id AND ri.record_id=sh.record_id`,
			`CREATE TRIGGER ldv_owned_identity_row AFTER INSERT OR UPDATE OR DELETE ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION ldv_internal.track_owned_identity()`,
			`CREATE TRIGGER ldv_owned_identity_truncate BEFORE TRUNCATE ON record_data.owned_read_rows FOR EACH STATEMENT EXECUTE FUNCTION ldv_internal.track_owned_identity()`,
			`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_owned_identity_row`,
			`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_owned_identity_truncate`,
		} {
			if _, err = tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}
	if err := optIn(); err == nil {
		t.Fatal("stale legacy share migrated")
	}
	if raw := get(row+"?$select=title", "reader", 200); decode(raw)["title"] != "outside" {
		t.Fatalf("failed upgrade changed legacy row %s", raw)
	}
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, stale)
	if err := optIn(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM ldv_internal.custom_record_identities WHERE table_id=$1`, f.childTable)
		exec(`DROP TRIGGER ldv_owned_identity_row ON record_data.owned_read_rows`)
		exec(`DROP TRIGGER ldv_owned_identity_truncate ON record_data.owned_read_rows`)
		exec(`UPDATE catalog_record_routes SET allow_owned_lifecycle=false WHERE table_id=$1`, f.childTable)
	}()
	// Legacy share survived conversion and continues to require underlying
	// Read and field scope. Both sorted and GUID-only paging use the registry.
	if raw := get(row+"?$select=title,private_note", "reader", 200); decode(raw)["title"] != "outside" || decode(raw)["private_note"] != nil {
		t.Fatalf("tracked source scope %s", raw)
	}
	var generation string
	if err := db.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(4)).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	query := "?$select=title&$filter=" + url.QueryEscape("title eq 'outside' or title eq 'team'")
	var links []string
	for _, order := range []string{"", "&$orderby=title"} {
		page := decode(get(path+query+order, "reader", 200, "odata.maxpagesize=1"))
		if page["value"].([]any)[0].(map[string]any)["title"] != "outside" {
			t.Fatalf("unexpected anchor %v", page)
		}
		next := page["@odata.nextLink"].(string)
		get(next, "reader", 200)
		links = append(links, next)
	}
	exec(`ALTER TABLE record_data.owned_read_rows DISABLE TRIGGER ldv_owned_identity_truncate`)
	get(row, "admin", 500)
	if raw := get(base+"$metadata", "admin", 200); strings.Contains(raw, `EntitySet Name="owned_read_rows"`) {
		t.Fatal("invalid tracked route advertised")
	}
	exec(`ALTER TABLE record_data.owned_read_rows ENABLE ALWAYS TRIGGER ldv_owned_identity_truncate`)
	get(row, "reader", 200)
	request("DELETE", row, "admin", "", 404, nil)
	// Delete and recreate the same GUID through a privileged SQL fixture,
	// not an HTTP write. No inherited share or old continuation survives.
	exec(`DELETE FROM record_data.owned_read_rows WHERE id=$1`, f.id(4))
	exec(`INSERT INTO record_data.owned_read_rows(id,title,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit,rank_code,parent_lookup)
		SELECT id,title,private_note,_ldv_owner_id,_ldv_owner_team,_ldv_business_unit,rank_code,id
		FROM record_data.other_owned_read_rows WHERE id=$1`, f.id(4))
	get(row, "admin", 200)
	get(row, "reader", 404)
	get(path+"(title='outside')", "reader", 404)
	for _, next := range links {
		get(next, "reader", 400)
	}
	if raw := get(path+"/$count?$filter="+url.QueryEscape("title eq 'outside'"), "reader", 200); raw != "0" {
		t.Fatalf("stale share count %s", raw)
	}
	if _, err := db.Exec(ctx, `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, f.childTable, f.id(4), readerID, generation); err == nil {
		t.Fatal("stale-generation share inserted")
	}
	get(row, "reader", 404)
	testOwnedDelete(t, ctx, db, request, base, f)
	testOwnedUpdateEffects(t, ctx, db, request, base, f)
	testOwnedScalarUpdate(t, ctx, db, request, base, f)
	testOwnedScalarCreate(t, ctx, db, request, base, f)
	testOwnedScalarUpsert(t, ctx, db, request, base, f)
	testOwnedVersions(t, ctx, db, request, base, f)
	testRegisteredGroupTeams(t, ctx, db, request, base, f)
}
