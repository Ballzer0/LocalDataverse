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
		exec(`DELETE FROM record_data.owned_read_rows WHERE id IN ($1,$2,$3,$4) OR title LIKE 'upsert-alt-%'`, f.id(71), f.id(72), f.id(73), f.id(74))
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
	testOwnedBulkUpsert(t, ctx, db, request, base, f)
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
	request("PATCH", path+"(rank_code=1)", "admin", `{"rank_code":1}`, 400, nil)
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

	// Alternate upsert uses exact native URI values on create and never
	// assigns them on update, even if repeated identically in the body.
	alt := func(title string) string { return path + "(title='" + title + "')" }
	composite := func(title string) string { return path + "(rank_code=8,title='" + title + "')" }
	patchAlt := func(address, who, payload string, code int) string {
		t.Helper()
		h, raw := request("PATCH", address, who, payload, code, nil)
		canonical := h.Get("OData-EntityId")
		if code == 204 {
			if !strings.HasPrefix(canonical, path+"(") || !strings.HasSuffix(canonical, ")") || raw != "" {
				t.Fatalf("noncanonical alternate response %v %q", h, raw)
			}
		} else if canonical != "" {
			t.Fatalf("denied alternate upsert exposed identity %v", h)
		}
		return canonical
	}
	assertAlt := func(address, title, owner string, rank int, generation string) string {
		t.Helper()
		id := strings.TrimSuffix(strings.TrimPrefix(address, path+"("), ")")
		var actualTitle, actualOwner, gen, unit, expectedUnit string
		var actualRank int
		var team *string
		err := db.QueryRow(ctx, `SELECT r.title,r._ldv_owner_id::text,r._ldv_owner_team::text,r.rank_code,i.generation_id::text,r._ldv_business_unit::text,p.business_unit::text
			FROM record_data.owned_read_rows r JOIN ldv_internal.custom_record_identities i ON i.table_id=$2 AND i.record_id=r.id JOIN principals p ON p.id=$3 WHERE r.id=$1`,
			id, f.childTable, owner).Scan(&actualTitle, &actualOwner, &team, &actualRank, &gen, &unit, &expectedUnit)
		if err != nil || actualTitle != title || actualOwner != owner || team != nil || rank != actualRank || gen == "" || (generation != "" && gen != generation) || unit != expectedUnit {
			t.Fatalf("alternate upsert state %q %s %v %d %s %s %s: %v", actualTitle, actualOwner, team, actualRank, gen, unit, expectedUnit, err)
		}
		return gen
	}
	exec(`UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	a := patchAlt(alt("upsert-alt-one"), "reader", `{"rank_code":8}`, 204)
	aGen := assertAlt(a, "upsert-alt-one", readerID, 8, "")
	if got := patchAlt(alt("upsert-alt-one"), "reader", `{"title":"upsert-alt-one","rank_code":9}`, 204); got != a {
		t.Fatalf("wrong alternate identity %s", got)
	}
	assertAlt(a, "upsert-alt-one", readerID, 9, aGen)
	exec(`UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1 AND logical_name='rank_code'`, f.childTable)
	b := patchAlt(composite("upsert-alt-two"), "reader", `{"private_note":"new"}`, 204)
	bGen := assertAlt(b, "upsert-alt-two", readerID, 8, "")
	if got := patchAlt(composite("upsert-alt-two"), "reader", `{"title":"upsert-alt-two","rank_code":8,"private_note":"changed"}`, 204); got != b {
		t.Fatalf("wrong composite identity %s", got)
	}
	assertAlt(b, "upsert-alt-two", readerID, 8, bGen)
	_, raw = request("GET", b+"/private_note/$value", "admin", "", 200, nil)
	if raw != "changed" {
		t.Fatal("composite update not persisted", raw)
	}
	// Both branch authorizations apply before the existing/missing
	// decision. Check alternate paths explicitly, not only GUID upsert.
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, f.directRole, f.childSet)
	patchAlt(composite("upsert-alt-two"), "reader", `{"private_note":"blocked-create"}`, 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','create')`, f.directRole, f.childSet)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patchAlt(composite("upsert-alt-missing"), "reader", `{"private_note":"blocked-write"}`, 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','write')`, f.directRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, f.directRole, f.childSet)
	patchAlt(composite("upsert-alt-two"), "reader", `{"private_note":"bad"}`, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','basic')`, f.directRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patchAlt(composite("upsert-alt-missing"), "reader", `{"private_note":"bad"}`, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, f.directRole, f.childSet)
	request("GET", alt("upsert-alt-missing"), "admin", "", 404, nil)
	// Key fields are Create inputs even on the update branch. A body
	// with no non-key assignment is not an unconditional upsert.
	patchAlt(composite("upsert-alt-two"), "reader", `{"title":"upsert-alt-two","rank_code":7,"private_note":"bad"}`, 400)
	patchAlt(composite("upsert-alt-two"), "reader", `{"title":"upsert-alt-two","rank_code":8}`, 400)
	patchAlt(composite("upsert-alt-two"), "reader", `{"private_note":"bad","id":"`+f.id(74)+`"}`, 400)
	patchAlt(alt("upsert-alt-one"), "admin", `{"title":"different","private_note":"bad"}`, 400)
	exec(`UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	patchAlt(composite("upsert-alt-two"), "reader", `{"private_note":"bad"}`, 400)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,is_secured=true WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	patchAlt(composite("upsert-alt-two"), "reader", `{"private_note":"bad"}`, 403)
	patchAlt(composite("upsert-alt-two"), "admin", `{"private_note":"bad"}`, 400)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_title_key`)
	patchAlt(alt("upsert-alt-one"), "admin", `{"private_note":"bad"}`, 500)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_title_key UNIQUE(title)`)
	// Read and Write scope are independently required even though the
	// caller has both privileges, Create + Read on the proposed row,
	// and the exact key is known. Never disclose an inaccessible GUID.
	patchAlt(alt("upsert-hidden"), "reader", `{"private_note":"bad"}`, 404)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patchAlt(alt("upsert-hidden"), "reader", `{"private_note":"bad"}`, 404)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation)
		SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(72), readerID)
	if got := patchAlt(alt("upsert-hidden"), "reader", `{"private_note":"authorized"}`, 204); got != key(72) {
		t.Fatalf("share address %s", got)
	}
	assertAlt(key(72), "upsert-hidden", adminID, 7, hiddenGen)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patchAlt(alt("upsert-hidden"), "reader", `{"private_note":"bad"}`, 404)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(72))
	// Revocation of row Read cannot be compensated by global Write.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	patchAlt(alt("upsert-hidden"), "reader", `{"private_note":"revoked"}`, 404)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, f.directRole, f.childSet)
	_, raw = request("GET", key(72)+"/private_note/$value", "admin", "", 200, nil)
	if raw != "authorized" {
		t.Fatal("revoked read changed hidden row", raw)
	}
	// Different overlapping native key signals a generic conflict.
	patchAlt(composite("upsert-alt-one"), "reader", `{"private_note":"bad"}`, 409)
	// Lookup alternate members remain read-only even with route grants.
	const altLookupID = "df27e30a-25f0-4cb9-b264-d38aad7e5258"
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_upsert_lookup_key UNIQUE(parent_lookup,title)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'owned_upsert_lookup','OwnedUpsertLookup',3)`, altLookupID, f.childTable)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) SELECT $1,$2,id,CASE WHEN logical_name='parent_lookup' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('parent_lookup','title')`, altLookupID, f.childTable)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=true WHERE id=$1`, f.relationship)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=true,allow_owned_lookup_property_read=true WHERE id=$1`, f.lookup)
	patchAlt(path+"(_parent_lookup_value="+f.id(4)+",title='upsert-alt-lookup')", "admin", `{"private_note":"bad"}`, 400)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=false,allow_owned_lookup_property_read=false WHERE id=$1`, f.lookup)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=false WHERE id=$1`, f.relationship)
	exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, altLookupID)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_upsert_lookup_key`)
	changeAlt := func(address, payload string) string {
		return "PATCH " + address + " HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + payload
	}
	results = batch(false, changeAlt(composite("upsert-alt-two"), `{"private_note":"rolled back"}`), changeAlt(composite("upsert-alt-rollback"), `{"private_note":"new"}`), changeAlt(alt("upsert-hidden"), `{"private_note":"denied"}`))
	if len(results) != 1 || results[0].status != 404 {
		t.Fatalf("owned alternate rollback %+v", results)
	}
	request("GET", alt("upsert-alt-rollback"), "admin", "", 404, nil)
	_, raw = request("GET", b+"/private_note/$value", "admin", "", 200, nil)
	if raw != "changed" {
		t.Fatal("alternate rollback failed", raw)
	}
	results = batch(true, changeAlt(composite("upsert-alt-batch"), `{"private_note":"new"}`), changeAlt(composite("upsert-alt-batch"), `{"private_note":"second"}`))
	if len(results) != 2 || results[0].status != 204 || results[1].status != 204 || results[0].header.Get("OData-EntityId") != results[1].header.Get("OData-EntityId") {
		t.Fatalf("owned alternate batch %+v", results)
	}
	assertAlt(results[0].header.Get("OData-EntityId"), "upsert-alt-batch", readerID, 8, "")
}
