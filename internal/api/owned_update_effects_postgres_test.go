package api

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Native FK effects bypass the API's per-row authorization. Even a caller
// with a global grant on the root must not mutate a protected descendant.
func testOwnedUpdateEffects(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base string, f ownedReverseFixture) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const rootID = "df27e30a-25f0-4cb9-b264-d38aad7e5252"
	const rootSet = "owned_update_roots"
	const id = "df27e30a-25f0-4cb9-b264-d38aad7e5253"
	const missing = "df27e30a-25f0-4cb9-b264-d38aad7e5254"
	root := base + rootSet
	row := root + "(" + id + ")"
	fresh := root + "(" + missing + ")"
	star := http.Header{"If-Match": {"*"}}
	exec(`CREATE TABLE record_data.owned_update_roots(id uuid PRIMARY KEY,title text UNIQUE)`)
	exec(`CREATE TABLE record_data.owned_update_middle(code text PRIMARY KEY REFERENCES record_data.owned_update_roots(title) ON UPDATE CASCADE)`)
	exec(`INSERT INTO record_data.owned_update_roots VALUES($1,'root')`, id)
	exec(`INSERT INTO record_data.owned_update_middle VALUES('root')`)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES($1,'owned_update_root','OwnedUpdateRoot',$2,'id','title','OrganizationOwned',$2)`, rootID, rootSet)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,allow_custom_update,allow_custom_create) VALUES
		(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true,false,false),
		(gen_random_uuid(),$1,'title','Title','String',false,true,true)`, rootID)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_update,allow_create) VALUES($1,$2,true,true)`, rootID, rootSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','global'),($1,$2,'write','global')`, f.directRole, rootSet)
	defer func() {
		exec(`DROP VIEW IF EXISTS record_data.owned_update_alias`)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN IF EXISTS effect_link`)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, f.directRole, rootSet)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, rootID)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, rootID)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, rootID)
		exec(`DROP TABLE record_data.owned_update_middle,record_data.owned_update_roots`)
	}()
	capability := func(want bool) {
		t.Helper()
		_, raw := request("GET", base+"$metadata", "admin", "", 200, nil)
		var doc struct {
			Sets []csdlRecordSet `xml:"DataServices>Schema>EntityContainer>EntitySet"`
		}
		if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatal(err)
		}
		for _, set := range doc.Sets {
			if set.Name == rootSet {
				if strings.Contains(set.Restrictions, `Property="Updatable" Bool="true"`) != want {
					t.Fatalf("update capability %s: %s", rootSet, set.Restrictions)
				}
				return
			}
		}
		t.Fatal("root read set not advertised")
	}
	check := func(want string) {
		t.Helper()
		var title, link string
		err := db.QueryRow(ctx, `SELECT r.title,c.effect_link FROM record_data.owned_update_roots r,record_data.owned_read_rows c WHERE r.id=$1 AND c.id=$2`, id, f.id(4)).Scan(&title, &link)
		if err != nil || title != want || link != want {
			t.Fatalf("unexpected root/protected values %q %q %v", title, link, err)
		}
	}
	// Without the downstream effect normal writes remain legal.
	capability(true)
	request("PATCH", row, "reader", `{"title":"before"}`, 204, star)
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN effect_link text REFERENCES record_data.owned_update_middle(code) ON UPDATE CASCADE`)
	exec(`UPDATE record_data.owned_read_rows SET effect_link='before' WHERE id=$1`, f.id(4))
	check("before")
	capability(false)
	// This root has no direct FK to the owned row; the intermediate
	// cascades the update. Both direct and upsert writes fail closed.
	for _, who := range []string{"reader", "admin"} {
		request("PATCH", row, who, `{"title":"forbidden"}`, 500, star)
		request("PUT", row+"/title", who, `{"value":"forbidden"}`, 500, nil)
		request("DELETE", row+"/title", who, "", 500, nil)
		check("before")
	}
	request("PATCH", row, "admin", `{"title":"forbidden"}`, 500, nil)
	request("PATCH", fresh, "admin", `{"title":"not-created"}`, 500, nil)
	request("GET", fresh, "admin", "", 404, nil)
	// Independent create-only operations remain enabled. A later
	// prohibited update in the same changeset rolls that insert back.
	patch := "PATCH " + row + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + `{"title":"forbidden"}`
	media, body := changesetBody(t, changePost(root, `{"id":"`+missing+`","title":"rollback"}`), patch)
	h, raw := request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, results := readChangesetResults(t, &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(results) != 1 || results[0].status != 500 {
		t.Fatalf("unsafe update changeset %+v", results)
	}
	request("GET", fresh, "admin", "", 404, nil)
	check("before")
	request("PATCH", fresh, "admin", `{"title":"create-only"}`, 204, http.Header{"If-None-Match": {"*"}})
	// A NO ACTION FK does not perform an indirect mutation; native
	// referential checks remain in effect instead of a blanket FK ban.
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_read_rows_effect_link_fkey`)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_read_rows_effect_link_fkey FOREIGN KEY(effect_link) REFERENCES record_data.owned_update_middle(code)`)
	capability(true)
	request("PATCH", fresh, "admin", `{"title":"safe-update"}`, 204, star)
	// RESTRICT cannot cascade, whereas SET NULL/DEFAULT also change data.
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_read_rows_effect_link_fkey`)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_read_rows_effect_link_fkey FOREIGN KEY(effect_link) REFERENCES record_data.owned_update_middle(code) ON UPDATE SET NULL`)
	capability(false)
	request("PATCH", row, "admin", `{"title":"forbidden"}`, 500, star)
	check("before")
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_read_rows_effect_link_fkey`)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_read_rows_effect_link_fkey FOREIGN KEY(effect_link) REFERENCES record_data.owned_update_middle(code) ON UPDATE SET DEFAULT`)
	capability(false)
	request("PATCH", row, "admin", `{"title":"forbidden"}`, 500, star)
	check("before")
	exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN effect_link`)
	// With the protected path removed, direct, upsert and property
	// mutations work once more; the unregistered middle may still cascade.
	capability(true)
	request("PATCH", row, "admin", `{"title":"safe"}`, 204, nil)
	request("PUT", row+"/title", "admin", `{"value":"safe-property"}`, 204, nil)
	// PostgreSQL UPDATE on an inheritance parent also reaches its
	// children. A native FK isn't necessary for this effect.
	exec(`ALTER TABLE record_data.owned_read_rows INHERIT record_data.owned_update_roots`)
	assertUnadvertised := func() {
		t.Helper()
		_, raw := request("GET", base+"$metadata", "admin", "", 200, nil)
		if strings.Contains(raw, `EntitySet Name="`+rootSet+`"`) {
			t.Fatal("invalid physical root advertised")
		}
	}
	assertUnadvertised()
	inherited := root + "(" + f.id(4) + ")"
	request("GET", inherited, "reader", "", 500, nil)
	request("GET", root+"?$count=true", "reader", "", 500, nil)
	request("GET", inherited+"/title/$value", "reader", "", 500, nil)
	request("GET", base+f.childSet+"("+f.id(4)+")", "admin", "", 500, nil)
	request("PATCH", inherited, "admin", `{"title":"forbidden-inherited"}`, 500, star)
	var inheritedTitle string
	if err := db.QueryRow(ctx, `SELECT title FROM ONLY record_data.owned_read_rows WHERE id=$1`, f.id(4)).Scan(&inheritedTitle); err != nil || inheritedTitle != "outside" {
		t.Fatalf("inheritance affected an owned row %q %v", inheritedTitle, err)
	}
	exec(`ALTER TABLE record_data.owned_read_rows NO INHERIT record_data.owned_update_roots`)
	capability(true)
	request("GET", inherited, "reader", "", 404, nil)
	// A view of the protected table is not an independent native route.
	// The requester's global privileges on the alias cannot expose it.
	exec(`CREATE VIEW record_data.owned_update_alias AS SELECT id,title FROM record_data.owned_read_rows`)
	exec(`UPDATE catalog_record_routes SET relation_name='owned_update_alias' WHERE table_id=$1`, rootID)
	assertUnadvertised()
	request("GET", inherited, "reader", "", 500, nil)
	request("GET", root+"/$count", "reader", "", 500, nil)
	request("GET", inherited+"/title", "reader", "", 500, nil)
	request("PATCH", inherited, "admin", `{"title":"forbidden-view"}`, 500, star)
	media, body = batchBody(t, batchGET(inherited), batchGET(base+"WhoAmI"))
	h, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}}, "odata.continue-on-error")
	reads := readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(raw)))
	if len(reads) != 2 || reads[0].status != 500 || reads[1].status != 200 || strings.Contains(reads[0].body, "outside") {
		t.Fatalf("physical alias batch %+v", reads)
	}
	exec(`UPDATE catalog_record_routes SET relation_name=$2 WHERE table_id=$1`, rootID, rootSet)
	exec(`DROP VIEW record_data.owned_update_alias`)
	// A UUID column with a unique index is not the registered primary key.
	exec(`ALTER TABLE record_data.owned_update_roots DROP CONSTRAINT owned_update_roots_pkey, ADD UNIQUE(id)`)
	assertUnadvertised()
	request("GET", row, "reader", "", 500, nil)
	request("PATCH", row, "admin", `{"title":"forbidden-key"}`, 500, star)
	exec(`ALTER TABLE record_data.owned_update_roots ADD PRIMARY KEY(id)`)
	capability(true)
	request("GET", row, "reader", "", 200, nil)
	// Rewrite rules can forward a mutation to another relation even
	// without a foreign key. They invalidate otherwise ordinary routes.
	exec(`CREATE RULE owned_update_rewrite AS ON UPDATE TO record_data.owned_update_roots DO INSTEAD NOTHING`)
	assertUnadvertised()
	request("GET", row, "reader", "", 500, nil)
	request("PATCH", row, "admin", `{"title":"forbidden-rule"}`, 500, star)
	exec(`DROP RULE owned_update_rewrite ON record_data.owned_update_roots`)
	capability(true)
	// Built-in Account updates must not cascade into a protected table.
	exec(`ALTER TABLE accounts ADD CONSTRAINT owned_effect_account_key UNIQUE(id,name)`)
	exec(`INSERT INTO accounts(id,owner_id,business_unit,name) SELECT $1,$2,_ldv_business_unit,'effect-account' FROM record_data.owned_read_rows WHERE id=$3`, id, adminID, f.id(4))
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN effect_account uuid, ADD COLUMN effect_name text,
		ADD CONSTRAINT owned_effect_account_fk FOREIGN KEY(effect_account,effect_name) REFERENCES accounts(id,name) ON UPDATE CASCADE`)
	defer func() {
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN effect_account, DROP COLUMN effect_name`)
		exec(`DELETE FROM accounts WHERE id=$1`, id)
		exec(`ALTER TABLE accounts DROP CONSTRAINT owned_effect_account_key`)
	}()
	exec(`UPDATE record_data.owned_read_rows SET effect_account=$1,effect_name='effect-account' WHERE id=$2`, id, f.id(4))
	account := base + "accounts(" + id + ")"
	request("PATCH", account, "admin", `{"name":"forbidden"}`, 500, nil)
	var name, linked string
	if err := db.QueryRow(ctx, `SELECT a.name,c.effect_name FROM accounts a,record_data.owned_read_rows c WHERE a.id=$1 AND c.id=$2`, id, f.id(4)).Scan(&name, &linked); err != nil || name != "effect-account" || linked != name {
		t.Fatalf("account effect %q %q %v", name, linked, err)
	}
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_effect_account_fk`)
	request("PATCH", account, "admin", `{"name":"safe-account"}`, 204, nil)
	// Built-in Accounts is not a custom route; use ONLY to avoid
	// accidentally reading or mutating an unregistered inherited row.
	exec(`CREATE TABLE record_data.account_inherited_test () INHERITS (public.accounts)`)
	defer exec(`DROP TABLE record_data.account_inherited_test`)
	exec(`INSERT INTO record_data.account_inherited_test(id,owner_id,business_unit,name,secret)
		SELECT $1,owner_id,business_unit,'inherited account secret','inherited private secret' FROM ONLY accounts WHERE id=$2`, missing, id)
	inheritedAccount := base + "accounts(" + missing + ")"
	request("GET", inheritedAccount, "admin", "", 404, nil)
	request("PATCH", inheritedAccount, "admin", `{"name":"forbidden"}`, 404, nil)
	request("DELETE", inheritedAccount, "admin", "", 404, nil)
	_, raw = request("GET", base+"accounts", "admin", "", 200, nil)
	if strings.Contains(raw, "inherited account secret") || strings.Contains(raw, "inherited private secret") {
		t.Fatal("inherited account leaked through collection")
	}
	request("GET", account, "admin", "", 200, nil)
}
