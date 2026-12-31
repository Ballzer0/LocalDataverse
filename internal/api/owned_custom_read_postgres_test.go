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
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, groupRole, unit, origin string) {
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
	const titleKey = "df27e30a-25f0-4cb9-b264-d38aad7e5221"
	const compositeKey = "df27e30a-25f0-4cb9-b264-d38aad7e5222"
	const directRole = "owned-read-fixture"
	const setName = "owned_read_rows"
	id := func(n int) string { return fmt.Sprintf("df27e30a-25f0-4cb9-b264-d38aad7e53%02d", n) }
	exec(`INSERT INTO business_units(id,parent_id) VALUES($1,$2),($3,NULL)`, child, unit, outside)
	exec(`INSERT INTO roles(id) VALUES($1)`, directRole)
	exec(`INSERT INTO principal_roles VALUES($1,$2)`, readerID, directRole)
	exec(`CREATE TABLE record_data.owned_read_rows(id uuid PRIMARY KEY,title text,private_note text,_ldv_owner_id uuid,_ldv_owner_team uuid,_ldv_business_unit uuid NOT NULL,rank_code integer DEFAULT 7, CONSTRAINT owned_title_key UNIQUE(title), CONSTRAINT owned_composite_key UNIQUE(title,rank_code))`)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES($1,'owned_read_row','OwnedReadRow','owned_read_rows','id','title','UserOwned','owned_read_rows')`, table)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
		(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true,false),
		(gen_random_uuid(),$1,'title','Title','String',false,false),
		(gen_random_uuid(),$1,'private_note','PrivateNote','String',false,true),
		(gen_random_uuid(),$1,'rank_code','RankCode','Integer',false,false)`, table)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES
		($1,$3,'owned_title','OwnedTitle',1),($2,$3,'owned_composite','OwnedComposite',2)`, titleKey, compositeKey, table)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position)
		SELECT $1::uuid,$3::uuid,id,1 FROM catalog_attributes WHERE table_id=$3 AND logical_name='title'
		UNION ALL SELECT $2::uuid,$3::uuid,id,CASE WHEN logical_name='title' THEN 1 ELSE 2 END
		FROM catalog_attributes WHERE table_id=$3 AND logical_name IN ('title','rank_code')`, titleKey, compositeKey, table)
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
		exec(`DELETE FROM catalog_entity_keys WHERE table_id=$1`, table)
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
	alt := func(title string) string { return path + "(title='" + title + "')" }
	composite := func(title string) string { return path + "(rank_code=7,title='" + title + "')" }
	_, _ = get(path, "admin", 404)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, table)
	if _, err := db.Exec(ctx, `UPDATE catalog_record_routes SET allow_create=true WHERE table_id=$1`, table); err == nil {
		t.Fatal("owned mutation opt-in not yet allowed")
	}

	_, _ = get(path, "reader", 403)
	_, _ = get(alt("own"), "reader", 403)
	_, _ = get(key(1)+"/title", "reader", 403)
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
	for _, address := range []string{alt("own"), composite("own")} {
		h, body := get(address+"?$select=title,private_note", "reader", 200)
		row := decode(body)
		if row["id"] != id(1) || row["title"] != "own" || h.Get("ETag") != "" {
			t.Fatalf("owned alternate row: %s", body)
		}
		if _, present := row["private_note"]; present {
			t.Fatal("alternate-key field grant bypass")
		}
	}
	for _, address := range []string{key(1), alt("own"), composite("own")} {
		h, body := get(address+"/title", "reader", 200)
		assertJSONProperty(t, h, body, "$metadata#owned_read_rows("+id(1)+")/title", "own")
		h, body = get(address+"/title/$value", "reader", 200)
		if body != "own" || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
			t.Fatalf("raw owned property: %v %s", h, body)
		}
		_, _ = get(address+"/private_note", "reader", 404)
		_, _ = get(address+"/private_note/$value", "reader", 404)
		_, _ = get(address+"/title?$select=title", "reader", 400)
		_, _ = get(address+"/title/$count", "reader", 400)
		_, _ = get(address+"/_ldv_owner_id_value/$value", "admin", 404)
	}
	for _, address := range []string{alt("local"), composite("local"), alt("absent"), key(2)} {
		_, _ = get(address, "reader", 404)
		_, _ = get(address+"/title", "reader", 404)
		_, _ = get(address+"/title/$value", "reader", 404)
	}
	_, _ = get(path+"(rank_code=7)", "reader", 400)
	_, _ = get(path+"(rank_code='7',title='own')", "reader", 400)
	_, _ = get(path+"(private_note='private')", "reader", 403)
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
	h, raw := get(alt("own")+"/private_note", "reader", 200)
	assertJSONProperty(t, h, raw, "$metadata#owned_read_rows("+id(1)+")/private_note", "private")
	_, _ = get(path+"(private_note='private')", "reader", 400)
	exec(`UPDATE record_data.owned_read_rows SET private_note=NULL WHERE id=$1`, id(1))
	_, _ = get(alt("own")+"/private_note", "reader", 204)
	_, _ = get(alt("own")+"/private_note/$value", "reader", 204)
	exec(`UPDATE record_data.owned_read_rows SET private_note='' WHERE id=$1`, id(1))
	h, raw = get(composite("own")+"/private_note", "reader", 200)
	assertJSONProperty(t, h, raw, "$metadata#owned_read_rows("+id(1)+")/private_note", "")
	_, raw = get(composite("own")+"/private_note/$value", "reader", 200)
	if raw != "" {
		t.Fatal("empty property changed")
	}
	exec(`UPDATE record_data.owned_read_rows SET private_note='private' WHERE id=$1`, id(1))
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2`, directRole, setName)
	_, _ = get(alt("own")+"/private_note", "reader", 404)
	_, _ = get(composite("own")+"/private_note/$value", "reader", 404)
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
	_, _ = get(alt("local"), "reader", 200)
	_, _ = get(composite("child")+"/title", "reader", 404)
	exec(`UPDATE role_grants SET depth='deep' WHERE role_id=$1 AND entity=$2`, directRole, setName)
	assertTitles("reader", "own", "team", "local", "child")
	_, _ = get(composite("child")+"/title", "reader", 200)
	_, _ = get(alt("outside")+"/title/$value", "reader", 404)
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
	for _, address := range []string{alt("outside"), composite("outside"), alt("unrelated-team")} {
		_, _ = get(address, "reader", 200)
		_, _ = get(address+"/title", "reader", 200)
		_, _ = get(address+"/title/$value", "reader", 200)
	}
	_, _ = get(alt("unrelated-team"), "reader-no-groups", 404)
	_, _ = get(alt("unrelated-team")+"/title/$value", "reader-no-groups", 404)
	_, _ = get(alt("double-owner"), "admin", 404)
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
		_, _ = get(alt("outside"), "reader", 404)
		_, _ = get(composite("outside")+"/title", "reader", 404)
		_, _ = get(alt("outside")+"/title/$value", "reader", 404)
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation) VALUES($1,$2,$3,false,'read')`, table, id(4), readerID)
	}
	media, body = batchBody(t, batchGET(alt("outside")), batchGET(composite("outside")+"/title/$value"), batchGET(composite("child")+"/title"))
	bh, br = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results = readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(br)))
	if len(results) != 3 || results[0].status != 200 || results[1].status != 200 || results[1].body != "outside" || results[2].status != 404 {
		t.Fatalf("batch share scope: %+v", results)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, directRole, setName)
	// Team ownership is scoped to the actual granting team. With direct-basic
	// inheritance off, the group must not grant caller-owned rows.
	exec(`UPDATE group_roles SET direct_basic=false WHERE role_id=$1 AND group_id=$2`, groupRole, testGroup)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, groupRole, setName)
	assertTitles("reader", "team")
	_, _ = get(alt("team"), "reader", 200)
	_, _ = get(alt("outside"), "reader", 404)
	_, _ = get(composite("unrelated-team")+"/title", "reader", 404)
	exec(`UPDATE group_roles SET direct_basic=true WHERE role_id=$1 AND group_id=$2`, groupRole, testGroup)
	assertTitles("reader", "own", "team", "outside", "unrelated-team")
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, table)
	assertTitles("reader", "own", "team")
	_, raw = get(base+"$metadata", "reader", 200)
	if !strings.Contains(raw, `EntitySet Name="owned_read_rows"`) || strings.Contains(raw, "_ldv_owner_id") {
		t.Fatalf("owned route CSDL missing or leaked ownership")
	}
	_, _ = get(key(1)+"/title", "admin", 200)
	_, _ = get(alt("own"), "admin", 200)
	// The physical key must still be active. This does not disable valid GUID reads.
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_title_key`)
	_, _ = get(alt("own"), "admin", 500)
	_, _ = get(key(1), "admin", 200)
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_title_key UNIQUE(title)`)
	// A real forward mapping from the owned source to an organization-owned
	// target remains unavailable even for local admin, rather than becoming
	// reachable through the structural member loader.
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false WHERE table_id=$1`, otherTable)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, otherTable)
	exec(`ALTER TABLE record_data.owned_read_rows ADD COLUMN parent_lookup uuid REFERENCES record_data.other_owned_read_rows(id)`)
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, id(4), id(1))
	const lookupID = "df27e30a-25f0-4cb9-b264-d38aad7e5223"
	const relationshipID = "df27e30a-25f0-4cb9-b264-d38aad7e5224"
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES($1,$2,'parent_lookup','ParentLookup','Lookup')`, lookupID, table)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, lookupID, otherTable)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reverse_navigation)
		VALUES($1,'OwnedFixtureParent',$2,$3,'ownedChildren','parent',true,true)`, relationshipID, lookupID, otherTable)
	defer func() {
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE id=$1`, relationshipID)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1`, lookupID)
		exec(`ALTER TABLE record_data.owned_read_rows DROP COLUMN parent_lookup`)
	}()
	_, _ = get(base+"other_owned_read_rows("+id(4)+")", "admin", 200)
	_, _ = get(key(1)+"/parent", "admin", 404)
	_, _ = get(alt("own")+"/parent", "admin", 404)
	_, _ = get(base+"other_owned_read_rows("+id(4)+")/ownedChildren", "admin", 404)
	_, _ = get(key(1)+"/parent", "reader", 404)
	_, _ = get(key(1)+"/parent/$value", "admin", 404)
	_, raw = get(base+"$metadata", "admin", 200)
	if strings.Contains(raw, `NavigationPropertyBinding Path="parent" Target="other_owned_read_rows"`) || strings.Contains(raw, `NavigationPropertyBinding Path="ownedChildren" Target="owned_read_rows"`) {
		t.Fatal("owned navigation advertised")
	}
	_, _ = get(key(1)+"?$expand=parent", "admin", 404)
	// Independent opt-in must not enable the reverse collection or any
	// mutation. Require an actual native UUID FK and source/target grants.
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=true WHERE id=$1`, relationshipID)
	if _, err := db.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_record_navigation=false WHERE id=$1`, relationshipID); err == nil {
		t.Fatal("owned navigation without forward opt-in accepted")
	}
	targetPath := base + "other_owned_read_rows(" + id(4) + ")"
	_, _ = get(key(1)+"/parent", "reader", 403) // a Basic grant on an organization-owned target is insufficient
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='other_owned_read_rows'`, directRole)
	_, _ = get(key(1)+"/parent", "reader", 403)
	_, _ = get(key(5)+"/parent", "reader", 403) // null still requires the target table privilege
	exec(`INSERT INTO role_grants VALUES($1,'other_owned_read_rows','read','basic')`, directRole)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='other_owned_read_rows'`, directRole)
	for _, address := range []string{key(1), alt("own"), composite("own")} {
		_, raw = get(address+"/parent?$select=title,private_note", "reader", 200)
		row := decode(raw)
		if row["id"] != id(4) || row["title"] != "outside" {
			t.Fatalf("wrong related row: %s", raw)
		}
		if _, present := row["private_note"]; present {
			t.Fatal("related private field disclosed")
		}
		_, raw = get(address+"?$select=title&$expand=parent($select=title,private_note)", "reader", 200)
		parent := decode(raw)["parent"].(map[string]any)
		if parent["id"] != id(4) || parent["title"] != "outside" {
			t.Fatalf("wrong expansion: %s", raw)
		}
		if _, present := parent["private_note"]; present {
			t.Fatal("expanded private field disclosed")
		}
	}
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$2`, id(4), id(7))
	_, _ = get(key(7)+"/parent", "admin", 404)  // invalid ownership cannot be bypassed by the administrator
	_, _ = get(key(2)+"/parent", "reader", 404) // denied source with null lookup
	_, _ = get(alt("local")+"?$expand=parent", "reader", 404)
	_, _ = get(key(5)+"/parent", "reader", 204) // authorized null
	_, raw = get(key(5)+"?$expand=parent", "reader", 200)
	if value, present := decode(raw)["parent"]; !present || value != nil {
		t.Fatalf("authorized null expansion: %s", raw)
	}
	_, _ = get(targetPath+"/ownedChildren", "admin", 404)
	_, _ = get(targetPath+"?$expand=ownedChildren", "admin", 404)
	_, _ = get(key(1)+"/parent?$top=1", "reader", 400)
	_, _ = get(key(1)+"/parent/$value", "admin", 404)
	// A secured lookup has an independent grant, even when both rows
	// and their destination fields are readable.
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE id=$1`, lookupID)
	_, _ = get(alt("own")+"/parent", "reader", 403)
	_, _ = get(key(1)+"?$expand=parent", "reader", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,$2,'parent_lookup','read')`, directRole, setName)
	_, _ = get(key(1)+"/parent", "reader", 200)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity=$2 AND field='parent_lookup'`, directRole, setName)
	_, _ = get(key(1)+"/parent", "reader", 403)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE id=$1`, lookupID)
	// Source share, including alternate-key source, is rechecked for
	// navigation and expansion before reading the lookup GUID.
	exec(`UPDATE record_data.owned_read_rows SET parent_lookup=$1 WHERE id=$1`, id(4))
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, table, id(4), readerID)
	_, _ = get(alt("outside")+"/parent", "reader", 200)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, table)
	_, _ = get(alt("outside")+"/parent", "reader", 404)
	_, _ = get(key(4)+"/parent", "reader", 404)
	// FK loss removes the CSDL binding and fails closed on execution.
	_, raw = get(base+"$metadata", "admin", 200)
	if !strings.Contains(raw, `NavigationPropertyBinding Path="parent" Target="other_owned_read_rows"`) || strings.Contains(raw, `NavigationPropertyBinding Path="ownedChildren" Target="owned_read_rows"`) {
		t.Fatal("incorrect owned forward CSDL")
	}
	exec(`ALTER TABLE record_data.owned_read_rows DROP CONSTRAINT owned_read_rows_parent_lookup_fkey`)
	_, _ = get(key(1)+"/parent", "admin", 500)
	_, raw = get(base+"$metadata", "admin", 200)
	if strings.Contains(raw, `NavigationPropertyBinding Path="parent" Target="other_owned_read_rows"`) {
		t.Fatal("invalid FK advertised")
	}
	exec(`ALTER TABLE record_data.owned_read_rows ADD CONSTRAINT owned_read_rows_parent_lookup_fkey FOREIGN KEY(parent_lookup) REFERENCES record_data.other_owned_read_rows(id)`)
	// Now make the destination user-owned too. Basic source access never
	// lends the caller target visibility. A target share is separate.
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, otherTable)
	exec(`UPDATE catalog_record_routes SET allow_owned_read=true WHERE table_id=$1`, otherTable)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity='other_owned_read_rows'`, directRole)
	_, _ = get(key(1)+"/parent", "reader", 404)
	_, _ = get(alt("own")+"?$expand=parent", "reader", 404)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, directRole, setName)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation) VALUES($1,$2,$3,true,'read')`, otherTable, id(4), testGroup)
	_, _ = get(key(1)+"/parent", "reader-no-groups", 404)
	_, _ = get(key(1), "reader-no-groups", 200)
	_, _ = get(alt("own")+"/parent", "reader", 200)
	_, _ = get(composite("own")+"?$expand=parent", "reader", 200)
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=NULL WHERE id=$1`, id(4))
	_, _ = get(key(1)+"/parent", "admin", 404)
	_, _ = get(key(1)+"/parent", "reader", 404)
	exec(`UPDATE record_data.other_owned_read_rows SET _ldv_owner_id=$1 WHERE id=$2`, adminID, id(4))
	media, body = batchBody(t, batchGET(alt("own")+"/parent"), batchGET(key(1)+"?$expand=parent"), batchGET(key(2)+"/parent"))
	bh, br = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results = readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(br)))
	if len(results) != 3 || results[0].status != 200 || results[1].status != 200 || results[2].status != 404 {
		t.Fatalf("owned navigation batch: %+v", results)
	}
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, otherTable)
	_, _ = get(alt("own")+"/parent", "reader", 404)
	_, _ = get(key(1)+"?$expand=parent", "reader", 404)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, directRole, setName)
	// Organization-owned sources also cannot bypass owned target scope.
	exec(`UPDATE catalog_record_routes SET allow_owned_read=false,allow_update=true WHERE table_id=$1`, table)
	exec(`UPDATE catalog_tables SET ownership='OrganizationOwned' WHERE id=$1`, table)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','global')`, directRole, setName)
	_, _ = get(key(1)+"/parent", "reader", 404)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, otherTable, id(4), readerID)
	_, _ = get(key(1)+"/parent", "reader", 200)
	_, _ = get(alt("own")+"?$expand=parent", "reader", 200)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE id=$1`, relationshipID)
	request("PATCH", key(1), "admin", fmt.Sprintf(`{"parent@odata.bind":%q}`, strings.TrimPrefix(targetPath, base)), 404, http.Header{"If-Match": {"*"}})
	request("DELETE", key(1)+"/parent/$ref", "admin", "", 404, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reference_write=false WHERE id=$1`, relationshipID)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, otherTable)
	_, _ = get(key(1)+"/parent", "reader", 404)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2`, directRole, setName)
	exec(`UPDATE catalog_tables SET ownership='UserOwned' WHERE id=$1`, table)
	exec(`UPDATE catalog_record_routes SET allow_update=false,allow_owned_read=true WHERE table_id=$1`, table)
	// Return to the default-disabled mapping and check the original
	// mutation gates, including the atomic changeset below.
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_read=false WHERE id=$1`, relationshipID)
	testOwnedReverseCollections(t, ctx, db, request, base, ownedReverseFixture{childTable: table, parentTable: otherTable, lookup: lookupID, relationship: relationshipID, directRole: directRole, childSet: setName, groupRole: groupRole, id: id})
	testOwnedManyToMany(t, ctx, db, request, base, origin, ownedReverseFixture{childTable: table, parentTable: otherTable, lookup: lookupID, relationship: relationshipID, directRole: directRole, childSet: setName, groupRole: groupRole, id: id})
	testOwnedLookupProperties(t, ctx, db, request, base, ownedReverseFixture{childTable: table, parentTable: otherTable, lookup: lookupID, relationship: relationshipID, directRole: directRole, childSet: setName, groupRole: groupRole, id: id})
	testOwnedLifecycleReads(t, ctx, db, request, base, ownedReverseFixture{childTable: table, parentTable: otherTable, lookup: lookupID, relationship: relationshipID, directRole: directRole, childSet: setName, groupRole: groupRole, origin: origin, id: id})
	_, _ = get(key(1)+"/parent", "admin", 404)
	request("PATCH", key(1), "admin", `{"title":"no"}`, 404, nil)
	request("POST", path, "admin", `{"title":"no"}`, 404, nil)
	request("DELETE", key(1), "admin", "", 404, nil)
	request("PATCH", alt("own"), "admin", `{"title":"no"}`, 404, http.Header{"If-Match": {"*"}})
	request("DELETE", composite("own"), "admin", "", 404, nil)
	request("PUT", alt("own")+"/title", "admin", `{"value":"no"}`, 404, http.Header{"If-Match": {"*"}})
	request("DELETE", key(1)+"/title", "admin", "", 404, nil)
	media, body = changesetBody(t, changeDelete(composite("own")))
	bh, br = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, changes := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(br))})
	if ok || len(changes) != 1 || changes[0].status != 404 {
		t.Fatalf("owned changeset mutation: %+v", changes)
	}
	_, raw = get(composite("own"), "admin", 200)
	if decode(raw)["id"] != id(1) || decode(raw)["title"] != "own" {
		t.Fatalf("owned mutation changed record: %s", raw)
	}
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
