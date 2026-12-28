package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testOwnedCustomReads(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, groupRole, unit string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const table = "df27e30a-25f0-4cb9-b264-d38aad7e5201"
	const otherTable = "df27e30a-25f0-4cb9-b264-d38aad7e5211"
	const child = "df27e30a-25f0-4cb9-b264-d38aad7e5202"
	const outside = "df27e30a-25f0-4cb9-b264-d38aad7e5203"
	const otherTeam = "df27e30a-25f0-4cb9-b264-d38aad7e5204"
	const orphan = "df27e30a-25f0-4cb9-b264-d38aad7e5205"
	const directRole = "owned-read-fixture"
	const setName = "owned_read_rows"
	id := func(n int) string { return fmt.Sprintf("df27e30a-25f0-4cb9-b264-d38aad7e53%02d", n) }
	exec(`INSERT INTO business_units(id,parent_id) VALUES($1,$2),($3,NULL)`, child, unit, outside)
	exec(`INSERT INTO roles(id) VALUES($1)`, directRole)
	exec(`INSERT INTO principal_roles VALUES($1,$2)`, readerID, directRole)
	exec(`CREATE TABLE record_data.owned_read_rows(id uuid PRIMARY KEY,title text,private_note text,_ldv_owner_id uuid,_ldv_owner_team uuid,_ldv_business_unit uuid NOT NULL)`)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES($1,'owned_read_row','OwnedReadRow','owned_read_rows','id','title','UserOwned','owned_read_rows')`, table)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
		(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true,false),
		(gen_random_uuid(),$1,'title','Title','String',false,false),
		(gen_random_uuid(),$1,'private_note','PrivateNote','String',false,true)`, table)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name) VALUES($1,'owned_read_rows')`, table)
	exec(`CREATE TABLE record_data.other_owned_read_rows(LIKE record_data.owned_read_rows INCLUDING ALL)`)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES($1,'other_owned_read_row','OtherOwnedReadRow','other_owned_read_rows','id','title','UserOwned','other_owned_read_rows')`, otherTable)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured)
		SELECT gen_random_uuid(),$1,logical_name,schema_name,attribute_type,is_primary_id,is_secured FROM catalog_attributes WHERE table_id=$2`, otherTable, table)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_owned_read) VALUES($1,'other_owned_read_rows',true)`, otherTable)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id IN ($1,$2)`, table, otherTable)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='other_owned_read_rows'`, directRole)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, otherTable)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, otherTable)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, otherTable)
		exec(`DROP TABLE record_data.other_owned_read_rows`)
		exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, groupRole, testGroup)
		exec(`DELETE FROM role_field_grants WHERE role_id IN ($1,$2) AND entity=$3`, directRole, groupRole, setName)
		exec(`DELETE FROM role_grants WHERE role_id IN ($1,$2) AND entity=$3`, directRole, groupRole, setName)
		exec(`DELETE FROM principal_roles WHERE principal_id=$1 AND role_id=$2`, readerID, directRole)
		exec(`DELETE FROM roles WHERE id=$1`, directRole)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.owned_read_rows`)
		exec(`DELETE FROM business_units WHERE id IN ($1,$2)`, child, outside)
	}()
	for i, tc := range []struct {
		title       string
		owner, team any
		bu          string
	}{
		{"own", readerID, nil, outside},
		{"local", adminID, nil, unit},
		{"child", adminID, nil, child},
		{"outside", adminID, nil, outside},
		{"team", nil, testGroup, outside},
		{"unrelated-team", nil, otherTeam, outside},
		{"double-owner", readerID, testGroup, unit},
		{"missing-owner", nil, nil, unit},
		{"orphan-unit", readerID, nil, orphan},
		{"orphan-user", orphan, nil, unit},
	} {
		exec(`INSERT INTO record_data.owned_read_rows VALUES($1,$2,'private',$3,$4,$5)`, id(i+1), tc.title, tc.owner, tc.team, tc.bu)
	}
	path := base + setName
	get := func(p, who string, status int, prefs ...string) (http.Header, string) {
		t.Helper()
		return request("GET", p, who, "", status, nil, prefs...)
	}
	decode := func(raw string) map[string]any {
		t.Helper()
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	key := func(n int) string { return path + "(" + id(n) + ")" }
	_, _ = get(path, "admin", 404)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, table)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_create=true WHERE table_id=$1`, table); err == nil {
		t.Fatal("owned mutation opt-in not yet allowed")
	}

	_, _ = get(path, "reader", 403)
	assertTitles := func(who string, want ...string) {
		t.Helper()
		_, raw := get(path+"?$select=title,private_note&$orderby=title&$count=true", who, 200)
		data := decode(raw)
		var titles []string
		for _, v := range data["value"].([]any) {
			row := v.(map[string]any)
			titles = append(titles, row["title"].(string))
			if who == "reader" {
				if _, ok := row["private_note"]; ok {
					t.Fatal("field grant bypass")
				}
			}
			if strings.Contains(fmt.Sprint(row), "_ldv_") {
				t.Fatal("private ownership projected")
			}
		}
		slices.Sort(want)
		if !slices.Equal(titles, want) || data["@odata.count"] != float64(len(want)) {
			t.Fatalf("scope %s: %v want %v", who, data, want)
		}
	}
	assertTitles("admin", "own", "local", "child", "outside", "team", "unrelated-team")
	for _, n := range []int{7, 8, 9, 10} {
		_, _ = get(key(n), "admin", 404)
	}
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, directRole, setName)
	assertTitles("reader", "own", "team")
	_, _ = get(key(1), "reader", 200)
	_, _ = get(key(2), "reader", 404)
	_, raw := get(path+"/$count?$filter="+url.QueryEscape("title eq 'local' or title eq 'own'"), "reader", 200)
	if raw != "1" {
		t.Fatalf("filter count crossed scope: %s", raw)
	}
	_, _ = get(path+"?$filter="+url.QueryEscape("private_note eq 'private'"), "reader", 403)
	_, _ = get(path+"?$orderby=private_note", "reader", 403)
	_, _ = get(path+"?$select=_ldv_owner_id", "admin", 400)
	_, _ = get(path+"?$filter="+url.QueryEscape("_ldv_owner_id eq null"), "admin", 400)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'private_note','read')`, directRole, setName)
	_, raw = get(key(1)+"?$select=private_note", "reader", 200)
	if decode(raw)["private_note"] != "private" {
		t.Fatal("authorized field not returned")
	}
	_, _ = get(key(2)+"?$select=private_note", "reader", 404)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2`, directRole, setName)
	// Anchor must remain in the currently authorized set.
	_, raw = get(path+"?$select=title&$orderby=title&$count=true", "reader", 200, "odata.maxpagesize=1")
	page := decode(raw)
	next := page["@odata.nextLink"].(string)
	_, raw = get(next, "reader", 200)
	if len(decode(raw)["value"].([]any)) != 1 {
		t.Fatalf("owned continuation: %s", raw)
	}
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, adminID, id(1))
	_, _ = get(next, "reader", 400)
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, readerID, id(1))
	_, raw = get(path+"?$select=title", "reader", 200, "odata.maxpagesize=1")
	keyNext := decode(raw)["@odata.nextLink"].(string)
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, adminID, id(1))
	_, _ = get(keyNext, "reader", 400)
	exec(`UPDATE record_data.owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, readerID, id(1))
	// Independent batch requests cannot escape the same authorized row set.
	media, body := batchBody(t, batchGET(key(1)), batchGET(key(2)))
	bh, br := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(br)))
	if len(results) != 2 || results[0].status != 200 || results[1].status != 404 {
		t.Fatalf("batch owned scope: %+v", results)
	}
	// Assigned BU is the grant's BU, not an assumed caller-wide BU.
	exec(`UPDATE role_grants SET depth='local' WHERE role_id=$1 AND entity=$2`, directRole, setName)
	assertTitles("reader", "own", "team", "local")
	exec(`UPDATE role_grants SET depth='deep' WHERE role_id=$1 AND entity=$2`, directRole, setName)
	assertTitles("reader", "own", "team", "local", "child")
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2`, directRole, setName)
	assertTitles("reader", "own", "team", "local", "child", "outside", "unrelated-team")
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, directRole, setName)
	// Migration/operator supplied read shares can widen a valid underlying
	// privilege, but not substitute for one, escape the table or reveal a
	// secured field. The shared physical ID also exists in another table.
	exec(`INSERT INTO record_data.other_owned_read_rows SELECT * FROM record_data.owned_read_rows WHERE id=$1`, id(4))
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation) VALUES
		($1,$2,$3,false,'read'),($1,$4,$5,true,'read'),
		($1,$6,$3,false,'read'),($1,$7,$5,false,'read'),
		($1,$7,$3,true,'read'),($1,$7,$8,true,'read')`,
		table, id(4), readerID, id(6), testGroup, id(7), id(3), otherTeam)
	if _, err := db.Exec(ctx, `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation) VALUES($1,$2,$3,false,'write')`, table, id(2), readerID); err == nil {
		t.Fatal("unsupported share operation accepted")
	}
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_owned_read=false WHERE table_id=$1`, table); err == nil {
		t.Fatal("route with live shares could be disabled")
	}
	if _, err := db.Exec(ctx, `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation) VALUES($1,$2,$3,false,'read')`, table, id(4), readerID); err == nil {
		t.Fatal("duplicate read share accepted")
	}
	_, _ = get(path, "reader", 403)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic'),($1,'other_owned_read_rows','read','basic')`, directRole, setName)
	assertTitles("reader", "own", "team", "outside", "unrelated-team")
	_, raw = get(key(4)+"?$select=title,private_note", "reader", 200)
	sharedRow := decode(raw)
	_, disclosed := sharedRow["private_note"]
	if sharedRow["title"] != "outside" || disclosed {
		t.Fatalf("share did not respect field security: %s", raw)
	}
	_, _ = get(key(4), "reader-no-groups", 200)
	_, _ = get(key(6), "reader-no-groups", 404)
	exec(`UPDATE principals SET active=false WHERE id=$1`, readerID)
	_, _ = get(key(4), "reader", 403)
	exec(`UPDATE principals SET active=true WHERE id=$1`, readerID)
	_, _ = get(base+"other_owned_read_rows("+id(4)+")", "reader", 404)
	// Shares cannot be seeded for routes without the owned-read opt-in.
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false WHERE table_id=$1`, otherTable)
	if _, err := db.Exec(ctx, `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation) VALUES($1,$2,$3,false,'read')`, otherTable, id(4), readerID); err == nil {
		t.Fatal("share accepted for disabled route")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, otherTable)
	_, _ = get(key(3), "reader", 404)
	_, _ = get(key(7), "reader", 404)
	_, raw = get(path+"/$count?$filter="+url.QueryEscape("title eq 'outside' or title eq 'local'"), "reader", 200)
	if raw != "1" {
		t.Fatalf("shared count: %s", raw)
	}
	// Both orderings must reject a continuation whose share-only anchor is revoked.
	for _, query := range []string{"?$filter=" + url.QueryEscape("title eq 'outside' or title eq 'team'"), "?$filter=" + url.QueryEscape("title eq 'outside' or title eq 'team'") + "&$orderby=title"} {
		_, raw = get(path+query, "reader", 200, "odata.maxpagesize=1")
		page := decode(raw)
		if page["value"].([]any)[0].(map[string]any)["title"] != "outside" {
			t.Fatalf("unexpected share anchor: %s", raw)
		}
		next := page["@odata.nextLink"].(string)
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3`, table, id(4), readerID)
		_, _ = get(next, "reader", 400)
		_, _ = get(key(4), "reader", 404)
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation) VALUES($1,$2,$3,false,'read')`, table, id(4), readerID)
	}
	media, body = batchBody(t, batchGET(key(4)), batchGET(key(3)))
	bh, br = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results = readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(br)))
	if len(results) != 2 || results[0].status != 200 || results[1].status != 404 {
		t.Fatalf("batch share scope: %+v", results)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, directRole, setName)
	// Team ownership is scoped to the actual granting team. With direct-basic
	// inheritance off, the group must not grant caller-owned rows.
	exec(`UPDATE group_roles SET direct_basic=false WHERE role_id=$1 AND group_id=$2`, groupRole, testGroup)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, groupRole, setName)
	assertTitles("reader", "team")
	exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, groupRole, testGroup)
	assertTitles("reader", "own", "team", "outside", "unrelated-team")
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, table)
	assertTitles("reader", "own", "team")
	_, raw = get(base+"$metadata", "reader", 200)
	if !strings.Contains(raw, `EntitySet Name="owned_read_rows"`) || strings.Contains(raw, "_ldv_owner_id") {
		t.Fatalf("owned route CSDL missing or leaked ownership")
	}
	_, _ = get(key(1)+"/title", "admin", 404)
	_, _ = get(path+"(title='own')", "admin", 404)
	_, _ = get(key(1)+"?$expand=parent", "admin", 404)
	request("PATCH", key(1), "admin", `{"title":"no"}`, 404, nil)
	request("POST", path, "admin", `{"title":"no"}`, 404, nil)
	request("DELETE", key(1), "admin", "", 404, nil)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, groupRole, setName)
	_, _ = get(path, "reader", 403)
	// Malformed registered physical facts fail closed, including service model.
	exec(`ALTER TABLE record_data.owned_read_rows ALTER COLUMN _ldv_owner_team TYPE text USING _ldv_owner_team::text`)
	_, _ = get(path, "admin", 500)
	_, raw = get(base+"$metadata", "admin", 200)
	if strings.Contains(raw, `EntitySet Name="owned_read_rows"`) {
		t.Fatal("broken owned route advertised")
	}
}
