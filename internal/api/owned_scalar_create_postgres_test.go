package api

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedScalarCreate(t *testing.T, ctx context.Context, db *pgxpool.Pool,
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
	body := func(n int, title string) string { return `{"id":"` + f.id(n) + `","title":"` + title + `"}` }
	post := func(who, payload string, code int) (http.Header, string) {
		t.Helper()
		return request("POST", path, who, payload, code, nil)
	}
	absent := http.Header{"If-None-Match": {"*"}}
	alt := func(title string) string { return path + "(title='" + title + "')" }
	composite := func(title string, rank int) string {
		return path + fmt.Sprintf("(rank_code=%d,title='%s')", rank, title)
	}
	conditionalAlt := func(address, who, payload string, code int) http.Header {
		t.Helper()
		h, raw := request("PATCH", address, who, payload, code, absent)
		if code != 204 && h.Get("OData-EntityId") != "" {
			t.Fatalf("denied conditional create exposed identity %v %s", h, raw)
		}
		return h
	}
	createdID := func(h http.Header) string {
		t.Helper()
		address := h.Get("OData-EntityId")
		if !strings.HasPrefix(address, path+"(") || !strings.HasSuffix(address, ")") {
			t.Fatalf("canonical create identity %v", h)
		}
		return strings.TrimSuffix(strings.TrimPrefix(address, path+"("), ")")
	}
	conditional := func(n int, who, payload string, code int) {
		t.Helper()
		request("PATCH", key(n), who, payload, code, absent)
	}
	capability := func(want bool) {
		t.Helper()
		_, raw := request("GET", base+"$metadata", "admin", "", 200, nil)
		var doc struct {
			Sets []csdlRecordSet `xml:"DataServices>Schema>EntityContainer>EntitySet"`
		}
		if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatal(err)
		}
		for _, s := range doc.Sets {
			if s.Name == f.childSet {
				if strings.Contains(s.Restrictions, `Property="Insertable" Bool="true"`) != want {
					t.Fatalf("create capability %s", s.Restrictions)
				}
				return
			}
		}
		t.Fatal("owned set absent")
	}
	check := func(id, caller, title string, ranks ...int) {
		t.Helper()
		wantRank := 7
		if len(ranks) > 0 {
			wantRank = ranks[0]
		}
		var owner, unit, expectedUnit, actualTitle, generation string
		var team, lookup *string
		var rank int
		err := db.QueryRow(ctx, `SELECT r._ldv_owner_id::text,r._ldv_business_unit::text,p.business_unit::text,r.title,r._ldv_owner_team::text,r.parent_lookup::text,r.rank_code,i.generation_id::text
			FROM record_data.owned_read_rows r JOIN principals p ON p.id=$2 JOIN ldv_internal.custom_record_identities i ON i.record_id=r.id AND i.table_id=$3 WHERE r.id=$1`, id, caller, f.childTable).Scan(&owner, &unit, &expectedUnit, &actualTitle, &team, &lookup, &rank, &generation)
		if err != nil || owner != caller || unit != expectedUnit || actualTitle != title || team != nil || lookup != nil || rank != wantRank || generation == "" {
			t.Fatalf("created ownership %s %s %s %q %v %v %d %s: %v", owner, unit, expectedUnit, actualTitle, team, lookup, rank, generation, err)
		}
	}
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, f.directRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id IN ($1,$2) AND entity=$3 AND operation='create'`, f.directRole, f.groupRole, f.childSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.directRole, f.childSet)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
		exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
		exec(`UPDATE catalog_record_routes SET allow_owned_create=false WHERE table_id=$1`, f.childTable)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1`, f.childTable)
		exec(`DELETE FROM record_data.owned_read_rows WHERE title LIKE 'create-%'`)
	}()
	post("admin", body(61, "create-own"), 404)
	conditionalAlt(alt("create-alternate"), "admin", `{}`, 404)
	capability(false)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_owned_create=true WHERE table_id=$1`, f.parentTable); err == nil {
		t.Fatal("owned create without lifecycle accepted")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_create=true WHERE table_id=$1`, f.childTable)
	capability(true)
	post("admin", body(61, "create-own"), 400) // field opt-in is independent
	conditionalAlt(alt("create-alternate"), "admin", `{}`, 400)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name IN ('title','private_note','rank_code')`, f.childTable)
	post("reader", body(61, "create-own"), 403)
	conditionalAlt(alt("create-alternate"), "reader", `{}`, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','basic')`, f.directRole, f.childSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
	post("reader", body(61, "create-own"), 403)
	conditionalAlt(alt("create-alternate"), "reader", `{}`, 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, f.groupRole, f.childSet)
	h, raw := post("reader", body(61, "create-own"), 204)
	if raw != "" || h.Get("OData-EntityId") != key(61) {
		t.Fatalf("create response %v %q", h, raw)
	}
	check(f.id(61), readerID, "create-own")
	testOwnedCreateMultiple(t, ctx, db, request, base, f)
	request("GET", key(61), "reader", "", 200, nil)
	post("reader", body(61, "create-duplicate"), 409)
	conditional(61, "reader", `{"title":"create-duplicate"}`, 412)
	check(f.id(61), readerID, "create-own")
	conditional(62, "reader", `{"title":"create-conditional"}`, 204)
	check(f.id(62), readerID, "create-conditional")
	h, raw = post("admin", `{"title":"create-generated"}`, 204)
	generated := h.Get("OData-EntityId")
	if !strings.HasPrefix(generated, path+"(") || !strings.HasSuffix(generated, ")") || raw != "" {
		t.Fatalf("generated ID response %v %q", h, raw)
	}
	check(strings.TrimSuffix(strings.TrimPrefix(generated, path+"("), ")"), adminID, "create-generated")
	request("GET", generated, "reader", "", 404, nil)
	// Single/composite URL members become typed create fields; no
	// update privilege or existing-row read is needed for insertion.
	h = conditionalAlt(alt("create-alternate"), "reader", `{}`, 204)
	created := createdID(h)
	check(created, readerID, "create-alternate")
	request("GET", alt("create-alternate"), "reader", "", 200, nil)
	conditionalAlt(alt("create-alternate"), "reader", `{"rank_code":9}`, 412)
	check(created, readerID, "create-alternate")
	h = conditionalAlt(composite("create-composite", 8), "reader", `{"rank_code":8}`, 204)
	compositeID := createdID(h)
	check(compositeID, readerID, "create-composite", 8)
	request("GET", composite("create-composite", 8), "reader", "", 200, nil)
	conditionalAlt(composite("create-composite", 8), "reader", `{}`, 412)
	conditionalAlt(composite("create-composite", 9), "reader", `{}`, 409) // overlapping title uniqueness, different address
	check(compositeID, readerID, "create-composite", 8)
	// The native uniqueness conflict may signal existence, but never
	// returns the hidden row's GUID or changes ownership or its fields.
	conditionalAlt(alt("create-generated"), "reader", `{"rank_code":99}`, 412)
	check(strings.TrimSuffix(strings.TrimPrefix(generated, path+"("), ")"), adminID, "create-generated")
	conditionalAlt(composite("create-mismatch", 8), "reader", `{"rank_code":7}`, 400)
	conditionalAlt(alt("create-mismatch"), "reader", `{"title":"create-other"}`, 400)
	conditionalAlt(alt("create-mismatch"), "admin", body(63, "create-mismatch"), 400)
	conditionalAlt(path+"(rank_code=7)", "admin", `{}`, 400)
	exec(`UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	conditionalAlt(alt("create-alternate"), "admin", `{}`, 400)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,is_secured=true WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	conditionalAlt(alt("create-mismatch"), "reader", `{}`, 403)
	conditionalAlt(alt("create-mismatch"), "admin", `{}`, 400)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='title'`, f.childTable)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_title_key`)
	conditionalAlt(alt("create-mismatch"), "admin", `{}`, 500)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_title_key UNIQUE(title)`)
	// Create authorization never implies field Read.
	post("reader", `{"title":"create-secured","private_note":"private input"}`, 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','create')`, f.directRole, f.childSet)
	h, _ = post("reader", `{"title":"create-secured","private_note":"private input"}`, 204)
	_, raw = request("GET", h.Get("OData-EntityId")+"?$select=title,private_note", "reader", "", 200, nil)
	if strings.Contains(raw, "private_note") || strings.Contains(raw, "private input") {
		t.Fatalf("create implied read %s", raw)
	}
	_, raw = request("GET", h.Get("OData-EntityId")+"/private_note/$value", "admin", "", 200, nil)
	if raw != "private input" {
		t.Fatalf("secured create failed %s", raw)
	}
	// Ownership spoofing, binds, typed mismatch, URL/body key collision,
	// lookup alternate create and unconditional PATCH are unsupported.
	for _, payload := range []string{`{"title":"create-spoof","_ldv_owner_id":"` + adminID + `"}`, `{"title":"create-spoof","ownerid":"` + adminID + `"}`, `{"title":"create-spoof","parent@odata.bind":"/other_owned_read_rows(` + f.id(4) + `)"}`, `{"title":"create-spoof","parent":null}`, `{"title":"create-spoof","rank_code":"7"}`} {
		post("admin", payload, 400)
	}
	conditional(63, "admin", body(63, "create-spoof"), 400)
	conditionalAlt(alt("create-spoof"), "admin", `{"parent@odata.bind":"/other_owned_read_rows(`+f.id(4)+`)"}`, 400)
	// A physical lookup key remains available for scoped reads only.
	const lookupKey = "df27e30a-25f0-4cb9-b264-d38aad7e5257"
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_create_lookup_key UNIQUE(parent_lookup,title)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'owned_create_lookup','OwnedCreateLookup',3)`, lookupKey, f.childTable)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) SELECT $1,$2,id,CASE WHEN logical_name='parent_lookup' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('parent_lookup','title')`, lookupKey, f.childTable)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=true WHERE id=$1`, f.relationship)
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=true,allow_owned_lookup_property_read=true WHERE id=$1`, f.lookup)
	conditionalAlt(path+"(_parent_lookup_value="+f.id(4)+",title='create-lookup')", "admin", `{}`, 400)
	exec(`UPDATE catalog_attributes SET allow_owned_lookup_property_read=false,allow_lookup_property_read=false WHERE id=$1`, f.lookup)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=false WHERE id=$1`, f.relationship)
	exec(`DELETE FROM catalog_entity_keys WHERE id=$1`, lookupKey)
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_create_lookup_key`)
	request("PATCH", key(63), "admin", `{"title":"create-upsert"}`, 404, nil)
	request("GET", key(63), "admin", "", 404, nil)
	// A final field denial rolls back the previous create and identity.
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, f.directRole, f.childSet)
	changeAlt := func(address, payload string) string {
		return "PATCH " + address + " HTTP/1.1\r\nIf-None-Match: *\r\nContent-Type: application/json\r\n\r\n" + payload
	}
	media, payload := changesetBody(t, changePost(path, body(63, "create-rollback")), changeAlt(alt("create-rollback-alt"), `{}`), changePost(path, `{"title":"create-denied","private_note":"forbidden"}`))
	h, raw = request("POST", base+"$batch", "reader", payload, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 403 {
		t.Fatalf("owned create rollback %+v", results)
	}
	request("GET", key(63), "admin", "", 404, nil)
	request("GET", alt("create-rollback-alt"), "admin", "", 404, nil)
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, f.childTable, f.id(63)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rolled back identity %d %v", count, err)
	}
	// Team-only Basic create cannot establish caller ownership. Local
	// create can, but Read must independently cover the proposed row.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, f.directRole, f.childSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','basic')`, f.groupRole, f.childSet)
	exec(`UPDATE group_roles SET direct_basic=false WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	post("reader", body(63, "create-group"), 403)
	conditionalAlt(alt("create-group"), "reader", `{}`, 403)
	post("reader-no-groups", body(63, "create-group"), 403)
	exec(`UPDATE role_grants SET depth='local' WHERE role_id=$1 AND entity=$2 AND operation='create'`, f.groupRole, f.childSet)
	post("reader", body(63, "create-group"), 403)
	exec(`UPDATE role_grants SET depth='local' WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
	post("reader", body(63, "create-group"), 204)
	check(f.id(63), readerID, "create-group")
	exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, f.groupRole, testGroup)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='read'`, f.groupRole, f.childSet)
	// No default may silently create a relationship for an omitted FK.
	exec(`ALTER TABLE record_data.owned_read_rows ALTER COLUMN parent_lookup SET DEFAULT '` + f.id(4) + `'::uuid`)
	capability(false)
	post("admin", body(64, "create-fk-default"), 500)
	exec(`ALTER TABLE record_data.owned_read_rows ALTER COLUMN parent_lookup DROP DEFAULT`)
	exec(`CREATE FUNCTION record_data.owned_create_extra() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW;END$$`)
	exec(`CREATE TRIGGER owned_create_extra BEFORE INSERT ON record_data.owned_read_rows FOR EACH ROW EXECUTE FUNCTION record_data.owned_create_extra()`)
	capability(false)
	post("admin", body(64, "create-trigger"), 500)
	exec(`DROP TRIGGER owned_create_extra ON record_data.owned_read_rows`)
	exec(`DROP FUNCTION record_data.owned_create_extra()`)
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN owned_generated integer GENERATED ALWAYS AS (rank_code+1) STORED`)
	capability(false)
	post("admin", body(64, "create-generated-column"), 500)
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN owned_generated`)
	capability(true)
	// Successful changeset includes both forms and preserves server owner.
	media, payload = changesetBody(t, changePost(path, body(64, "create-batch")), changeAlt(key(65), `{"title":"create-batch-conditional"}`), changeAlt(composite("create-batch-alt", 9), `{}`))
	h, raw = request("POST", base+"$batch", "reader", payload, 200, http.Header{"Content-Type": {media}})
	ok, results = readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if !ok || len(results) != 3 || results[0].status != 204 || results[1].status != 204 || results[2].status != 204 {
		t.Fatalf("owned create commit %+v", results)
	}
	check(f.id(64), readerID, "create-batch")
	check(f.id(65), readerID, "create-batch-conditional")
	check(createdID(results[2].header), readerID, "create-batch-alt", 9)
}
