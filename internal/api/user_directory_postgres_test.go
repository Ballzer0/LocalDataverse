package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testUserDirectory(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, table, role string) {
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
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	path := base + "systemusers"
	key := path + "(" + readerID + ")"
	adminKey := path + "(" + adminID + ")"
	get(key, "admin", 404) // existing metadata alone is never a directory route
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
        (gen_random_uuid(),$1,'systemuserid','SystemUserId','Uniqueidentifier',true,false),
        (gen_random_uuid(),$1,'fullname','FullName','String',false,true)`, table)
	exec(`UPDATE catalog_tables SET allow_user_directory_read=true WHERE id=$1`, table)
	exec(`UPDATE principals SET directory_fullname='Fixture Reader' WHERE id=$1`, readerID)
	defer func() {
		exec(`UPDATE principals SET directory_fullname=NULL,active=true WHERE id=$1`, readerID)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='systemusers'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers'`, role)
		exec(`UPDATE catalog_tables SET allow_user_directory_read=false WHERE id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
	}()
	get(key, "reader", 403)
	get(path+"/$count", "reader", 403)
	if !strings.Contains(get(base, "admin", 200), `"name":"systemusers"`) {
		t.Fatal("directory missing service document")
	}
	model := get(base+"$metadata", "admin", 200)
	if !strings.Contains(model, `EntitySet Name="systemusers"`) || !strings.Contains(model, `EntityType Name="systemuser"`) {
		t.Fatal("directory missing CSDL")
	}
	row := decode(get(key, "admin", 200))
	if row["systemuserid"] != readerID || row["fullname"] != "Fixture Reader" {
		t.Fatalf("directory row %+v", row)
	}
	for _, private := range []string{"directory_fullname", "active", "business_unit", "ui_language_id", "azureactivedirectoryobjectid", "roles", "isdisabled"} {
		if _, ok := row[private]; ok {
			t.Fatalf("private directory property %s", private)
		}
		get(key+"?$select="+private, "admin", 400)
	}
	row = decode(get(adminKey, "admin", 200))
	if name, ok := row["fullname"]; !ok || name != nil {
		t.Fatalf("unknown name not null %+v", row)
	}
	get(adminKey+"/fullname", "admin", 204)
	get(adminKey+"/fullname/$value", "admin", 204)
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','read','basic')`, role)
	get(key, "reader", 403)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='systemusers'`, role)
	row = decode(get(key, "reader", 200))
	if _, ok := row["fullname"]; ok || row["systemuserid"] != readerID {
		t.Fatalf("secured fullname visible %+v", row)
	}
	get(key+"/fullname", "reader", 404)
	get(key+"/fullname/$value", "reader", 404)
	get(path+"?$orderby=fullname", "reader", 403)
	get(path+"/$count?$filter="+url.QueryEscape("fullname eq 'Fixture Reader'"), "reader", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,'systemusers','fullname','read')`, role)
	if get(key+"/fullname/$value", "reader", 200) != "Fixture Reader" {
		t.Fatal("raw fullname")
	}
	if decode(get(key+"/fullname", "reader", 200))["value"] != "Fixture Reader" {
		t.Fatal("JSON fullname")
	}
	if get(path+"/$count?$filter="+url.QueryEscape("fullname eq 'Fixture Reader'"), "reader", 200) != "1" {
		t.Fatal("filtered count")
	}
	first := decode(get(path+"?$select=fullname&$orderby=fullname", "reader", 200, "odata.maxpagesize=1"))
	next, ok := first["@odata.nextLink"].(string)
	if !ok || next == "" {
		t.Fatalf("missing continuation %+v", first)
	}
	get(next, "reader", 200, "odata.maxpagesize=1")
	get(path+"(fullname='Fixture Reader')", "admin", 404)
	request("PATCH", key, "admin", `{"fullname":"overwrite"}`, 404, http.Header{"If-Match": {"*"}})
	request("POST", path, "admin", `{"fullname":"fake"}`, 404, nil)
	request("DELETE", key, "admin", "", 404, nil)
	request("PUT", key+"/fullname", "admin", `{"value":"overwrite"}`, 404, nil)
	media, body := batchBody(t, batchGET(key), batchGET(key+"/fullname/$value"))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 2 || results[0].status != 200 || results[1].body != "Fixture Reader" {
		t.Fatalf("directory batch %+v", results)
	}
	exec(`UPDATE principals SET active=false WHERE id=$1`, readerID)
	get(key, "reader", 403)
	if decode(get(key, "admin", 200))["fullname"] != "Fixture Reader" {
		t.Fatal("inactive identity lost")
	}
	exec(`UPDATE principals SET active=true WHERE id=$1`, readerID)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='systemusers'`, role)
	get(next, "reader", 403)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers'`, role)
	get(key, "reader", 403)
	// No arbitrary catalog projection into sensitive identity policy.
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES(gen_random_uuid(),$1,'active','Active','Boolean')`, table)
	if strings.Contains(get(base+"$metadata", "admin", 200), `EntitySet Name="systemusers"`) {
		t.Fatal("malformed directory advertised")
	}
	get(key, "admin", 500)
	exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='active'`, table)
	// Native-route overlap cannot turn a directory opt-in into an
	// ordinary writable resource or a conflicting advertised schema.
	exec(`CREATE TABLE record_data.user_directory_shadow(systemuserid uuid PRIMARY KEY,fullname text)`)
	defer exec(`DROP TABLE record_data.user_directory_shadow`)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_create,allow_update,allow_delete) VALUES($1,'user_directory_shadow',true,true,true)`, table)
	defer exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
	exec(`INSERT INTO record_data.user_directory_shadow VALUES($1,'shadow')`, readerID)
	get(key, "admin", 500)
	request("PATCH", key, "admin", `{"fullname":"overwrite"}`, 404, http.Header{"If-Match": {"*"}})
	media, body = changesetBody(t, changeDelete(key))
	bh, raw = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	success, changes := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if success || len(changes) != 1 || changes[0].status != 404 {
		t.Fatalf("shadow batch %+v", changes)
	}
	var shadow string
	if err := db.QueryRow(ctx, `SELECT fullname FROM record_data.user_directory_shadow WHERE systemuserid=$1`, readerID).Scan(&shadow); err != nil || shadow != "shadow" {
		t.Fatalf("shadow changed %q %v", shadow, err)
	}
	if strings.Contains(get(base+"$metadata", "admin", 200), `EntitySet Name="systemusers"`) {
		t.Fatal("conflicting directory advertised")
	}
	exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
	if decode(get(key, "admin", 200))["fullname"] != "Fixture Reader" {
		t.Fatal("directory writes changed policy")
	}
}
