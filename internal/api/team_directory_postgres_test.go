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

// Invoked with registered team and existing metadata-only team catalog.
func testTeamDirectory(t *testing.T, ctx context.Context, db *pgxpool.Pool,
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
	path := base + "teams"
	key := path + "(" + mappedFixtureTeamID + ")"
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
        (gen_random_uuid(),$1,'teamid','TeamId','Uniqueidentifier',true,false),
        (gen_random_uuid(),$1,'name','Name','String',false,true)`, table)
	exec(`UPDATE catalog_tables SET allow_team_directory_read=true WHERE id=$1`, table)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='teams'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams'`, role)
		exec(`UPDATE catalog_tables SET allow_team_directory_read=false WHERE id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
	}()
	get(key, "reader", 403)
	get(path+"/$count", "reader", 403)
	get(key+"/name/$value", "reader", 403)
	root := get(base, "admin", 200)
	if !strings.Contains(root, `"name":"teams"`) {
		t.Fatal("missing service-set", root)
	}
	model := get(base+"$metadata", "admin", 200)
	if !strings.Contains(model, `EntitySet Name="teams"`) || !strings.Contains(model, `EntityType Name="team"`) {
		t.Fatal("missing team CSDL")
	}
	row := decode(get(key, "admin", 200))
	if row["teamid"] != mappedFixtureTeamID || row["name"] != "Renamed mapped team" {
		t.Fatalf("team projection %+v", row)
	}
	for _, private := range []string{"entra_group_id", "azureactivedirectoryobjectid", "active", "business_unit", "roles"} {
		if _, ok := row[private]; ok {
			t.Fatalf("directory exposed %s", private)
		}
		get(key+"?$select="+private, "admin", 400)
	}
	// Basic table privilege is insufficient for this conservative
	// organization-wide read-only directory.
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','basic')`, role)
	get(key, "reader", 403)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='teams'`, role)
	row = decode(get(key, "reader", 200))
	if row["teamid"] != mappedFixtureTeamID || row["name"] != nil {
		t.Fatalf("secured name %+v", row)
	}
	get(key+"/name/$value", "reader", 404)
	get(key+"/name", "reader", 404)
	get(path+"/$count?$filter="+url.QueryEscape("name eq 'Renamed mapped team'"), "reader", 403)
	get(path+"?$orderby=name", "reader", 403)
	exec(`INSERT INTO role_field_grants VALUES($1,'teams','name','read')`, role)
	if val := get(key+"/name/$value", "reader", 200); val != "Renamed mapped team" {
		t.Fatal("raw name", val)
	}
	if val := decode(get(key+"/name", "reader", 200))["value"]; val != "Renamed mapped team" {
		t.Fatal("JSON name", val)
	}
	if n := get(path+"/$count?$filter="+url.QueryEscape("name eq 'Renamed mapped team'"), "reader", 200); n != "1" {
		t.Fatal("filtered team count", n)
	}
	get(path+"("+testGroup+")", "reader", 404)
	get(path+"(name='Renamed mapped team')", "reader", 404)
	get(key+"/businessunitid", "admin", 404)
	// No write path, even when the caller is the local administrator.
	request("PATCH", key, "admin", `{"name":"overwritten"}`, 404, http.Header{"If-Match": {"*"}})
	request("POST", path, "admin", `{"name":"new"}`, 404, nil)
	request("DELETE", key, "admin", "", 404, nil)
	request("PUT", key+"/name", "admin", `{"value":"overwritten"}`, 404, nil)
	media, body := batchBody(t, batchGET(key), batchGET(key+"/name/$value"))
	bh, raw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	results := readBatchResults(t, 200, bh, io.NopCloser(strings.NewReader(raw)))
	if len(results) != 2 || results[0].status != 200 || results[1].body != "Renamed mapped team" {
		t.Fatalf("directory batch %+v", results)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='teams'`, role)
	get(key+"/name/$value", "reader", 404)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams'`, role)
	get(key, "reader", 403)
	// Invalid catalog must suppress service discovery and cannot
	// convert a private column into a public property.
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type)
        VALUES(gen_random_uuid(),$1,'entra_group_id','EntraGroupId','Uniqueidentifier')`, table)
	if strings.Contains(get(base+"$metadata", "admin", 200), `EntitySet Name="teams"`) {
		t.Fatal("invalid directory advertised")
	}
	get(key, "admin", 500)
	exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='entra_group_id'`, table)
	// A conflicting ordinary route cannot shadow or mutate the directory.
	exec(`CREATE TABLE record_data.directory_shadow(teamid uuid PRIMARY KEY,name text NOT NULL)`)
	defer exec(`DROP TABLE record_data.directory_shadow`)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_update,allow_create,allow_delete) VALUES($1,'directory_shadow',true,true,true)`, table)
	defer exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
	exec(`INSERT INTO record_data.directory_shadow VALUES($1,'fake')`, mappedFixtureTeamID)
	get(key, "admin", 500)
	request("PATCH", key, "admin", `{"name":"overwritten"}`, 404, http.Header{"If-Match": {"*"}})
	media, body = changesetBody(t, changeDelete(key))
	bh, raw = request("POST", base+"$batch", "admin", body, 200, http.Header{"Content-Type": {media}})
	ok, changes := readChangesetResults(t, &http.Response{StatusCode: 200, Header: bh, Body: io.NopCloser(strings.NewReader(raw))})
	if ok || len(changes) != 1 || changes[0].status != 404 {
		t.Fatalf("shadow changeset %+v", changes)
	}
	var shadow string
	if err := db.QueryRow(ctx, `SELECT name FROM record_data.directory_shadow WHERE teamid=$1`, mappedFixtureTeamID).Scan(&shadow); err != nil || shadow != "fake" {
		t.Fatalf("shadow mutated: %s %v", shadow, err)
	}
	if strings.Contains(get(base+"$metadata", "admin", 200), `EntitySet Name="teams"`) {
		t.Fatal("conflicting directory advertised")
	}
	exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
	if row := decode(get(key, "admin", 200)); row["name"] != "Renamed mapped team" {
		t.Fatalf("directory writes changed data %+v", row)
	}
}
