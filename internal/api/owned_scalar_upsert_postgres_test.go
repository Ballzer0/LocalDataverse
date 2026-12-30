package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedScalarUpsert(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := base + f.childSet
	key := func(n int) string { return path + "(" + f.id(n) + ")" }
	patch := func(n int, who, body string, status int, headers http.Header) {
		t.Helper()
		h, raw := request("PATCH", key(n), who, body, status, headers)
		if status == 204 {
			if h.Get("OData-EntityId") != key(n) || raw != "" {
				t.Fatalf("noncanonical upsert response %v %q", h, raw)
			}
		} else if h.Get("OData-EntityId") != "" {
			t.Fatalf("failed upsert returned identity %v", h)
		}
	}
	check := func(n int, title, owner string, rank int) string {
		t.Helper()
		var actualTitle, actualOwner, generation string
		var actualRank int
		var team *string
		err := db.QueryRow(ctx, `SELECT r.title,r._ldv_owner_id::text,r._ldv_owner_team::text,r.rank_code,i.generation_id::text
			FROM record_data.owned_read_rows r JOIN ldv_internal.custom_record_identities i ON i.table_id=$2 AND i.record_id=r.id
			WHERE r.id=$1`, f.id(n), f.childTable).Scan(&actualTitle, &actualOwner, &team, &actualRank, &generation)
		if err != nil || actualTitle != title || actualOwner != owner || team != nil || actualRank != rank || generation == "" {
			t.Fatalf("upsert state %q %s %v %d %s: %v", actualTitle, actualOwner, team, actualRank, generation, err)
		}
		return generation
	}
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation IN ('create','write')`, f.directRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation IN ('create','write')`, f.directRole, f.childSet)
		exec(`UPDATE catalog_record_routes SET allow_owned_create=false,allow_owned_update=false WHERE table_id=$1`, f.childTable)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM record_data.owned_read_rows WHERE id IN ($1,$2,$3,$4)`, f.id(71), f.id(72), f.id(73), f.id(74))
	}()
	body := `{"title":"upsert-own","rank_code":8}`
	patch(71, "admin", body, 404, nil)
	exec(`UPDATE catalog_record_routes SET allow_owned_create=true WHERE table_id=$1`, f.childTable)
	patch(71, "admin", body, 404, nil)
	exec(`UPDATE catalog_record_routes SET allow_owned_update=true WHERE table_id=$1`, f.childTable)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('title','private_note','rank_code')`, f.childTable)
	patch(71, "reader", body, 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','basic')`, f.directRole, f.childSet)
	patch(71, "reader", body, 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.directRole, f.childSet)
	patch(71, "reader", body, 204, nil)
	gen := check(71, "upsert-own", readerID, 8)
	patch(71, "reader", `{"rank_code":9}`, 204, http.Header{"If-None-Match": {"null"}})
	if check(71, "upsert-own", readerID, 9) != gen {
		t.Fatal("upsert update replaced incarnation")
	}
	patch(72, "admin", `{"title":"upsert-hidden"}`, 204, nil)
	hiddenGen := check(72, "upsert-hidden", adminID, 7)
	request("GET", key(72), "reader", "", 404, nil)
	patch(72, "reader", `{"title":"upsert-overwrite"}`, 404, nil)
	if check(72, "upsert-hidden", adminID, 7) != hiddenGen {
		t.Fatal("denied upsert replaced hidden incarnation")
	}
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(72), readerID)
	request("GET", key(72), "reader", "", 200, nil)
	patch(72, "reader", `{"title":"upsert-overwrite"}`, 404, nil)
	// GUID Write is not row Read. A global Write grant may update a
	// hidden row without obtaining its owner or changing its incarnation.
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(72))
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	request("GET", key(72), "reader", "", 404, nil)
	patch(72, "reader", `{"rank_code":8}`, 204, nil)
	if check(72, "upsert-hidden", adminID, 8) != hiddenGen {
		t.Fatal("upsert changed another user's incarnation")
	}
	request("GET", key(72), "reader", "", 404, nil)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, f.directRole, f.childSet)
	patch(72, "reader", `{"rank_code":9}`, 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','basic')`, f.directRole, f.childSet)
	exec(`UPDATE group_roles SET direct_basic=false WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	patch(72, "reader", `{"rank_code":9}`, 403, nil) // Read privilege exists but cannot cover proposed caller-owned row.
	exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	patch(72, "reader", `{"rank_code":7}`, 204, nil)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	check(72, "upsert-hidden", adminID, 7)
	// Field Create and Write are independent even if the actual branch
	// would not need one of them. Neither grant implies Read.
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','write')`, f.directRole, f.childSet)
	patch(71, "reader", `{"private_note":"blocked-create"}`, 403, nil)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','create')`, f.directRole, f.childSet)
	patch(73, "reader", `{"title":"upsert-new","private_note":"blocked-write"}`, 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','write')`, f.directRole, f.childSet)
	patch(71, "reader", `{"private_note":"allowed"}`, 204, nil)
	_, raw := request("GET", key(71)+"?$select=title,private_note", "reader", "", 200, nil)
	if strings.Contains(raw, "private_note") || strings.Contains(raw, "allowed") {
		t.Fatal("both write grants exposed field", raw)
	}
	// Missing Read blocks both branches; no change to an existing row.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
	patch(71, "reader", `{"rank_code":10}`, 403, nil)
	patch(73, "reader", `{"title":"upsert-new"}`, 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.groupRole, f.childSet)
	patch(73, "reader", `{"title":"upsert-hidden"}`, 409, nil)
	patch(73, "admin", `{"id":"`+f.id(74)+`","title":"upsert-spoof"}`, 400, nil)
	patch(73, "admin", `{"_ldv_owner_id":"`+readerID+`"}`, 400, nil)
	patch(73, "admin", `{"parent":null}`, 400, nil)
	request("PATCH", path+"(title='unsupported')", "admin", `{"rank_code":1}`, 400, nil)
	check(71, "upsert-own", readerID, 9)
	check(72, "upsert-hidden", adminID, 7)
	request("GET", key(73), "admin", "", 404, nil)
	change := func(n int, body string) string {
		return "PATCH " + key(n) + " HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + body
	}
	batch := func(want bool, ops ...string) []changesetResult {
		t.Helper()
		media, payload := changesetBody(t, ops...)
		h, raw := request("POST", base+"$batch", "reader", payload, 200, http.Header{"Content-Type": {media}})
		ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
		if ok != want {
			t.Fatalf("batch outcome %+v", results)
		}
		return results
	}
	results := batch(false, change(71, `{"rank_code":10}`), change(73, `{"title":"upsert-rollback"}`), change(72, `{"rank_code":11}`))
	if len(results) != 1 || results[0].status != 404 {
		t.Fatalf("expected scoped denial %+v", results)
	}
	check(71, "upsert-own", readerID, 9)
	request("GET", key(73), "admin", "", 404, nil)
	results = batch(true, change(73, `{"title":"upsert-batch"}`), change(73, `{"rank_code":11}`), change(71, `{"rank_code":12}`))
	if len(results) != 3 {
		t.Fatalf("batch successes %+v", results)
	}
	for i, r := range results {
		if r.status != 204 || r.header.Get("OData-EntityId") != key([]int{73, 73, 71}[i]) {
			t.Fatalf("batch identity %+v", r)
		}
	}
	check(73, "upsert-batch", readerID, 11)
	if check(71, "upsert-own", readerID, 12) != gen {
		t.Fatal("batch changed generation")
	}
}
