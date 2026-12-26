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

// Discovery and temporal record reads share migration-defined behavior.
// The reader initially has no record privileges on fixture_records.
func testDateTimeMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const second = "28596acc-1c8f-441f-b1e6-c902338889b1"
	const midnight = "28596acc-1c8f-441f-b1e6-c902338889b2"
	const created = "28596acc-1c8f-441f-b1e6-c902338889b4"
	const conditional = "28596acc-1c8f-441f-b1e6-c902338889b5"
	const upsert = "28596acc-1c8f-441f-b1e6-c902338889b6"
	const dateKey = "28596acc-1c8f-441f-b1e6-c902338889b7"
	const instantKey = "28596acc-1c8f-441f-b1e6-c902338889b8"
	const wallKey = "28596acc-1c8f-441f-b1e6-c902338889b9"
	const empty = "28596acc-1c8f-441f-b1e6-c902338889b3"
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN event_local timestamptz, ADD COLUMN event_date date, ADD COLUMN event_wall timestamp, ADD COLUMN event_narrow timestamp(3)`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='event_local'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('read','create','write','delete')`, role)
		exec(`UPDATE catalog_record_routes SET allow_create=false,allow_update=false,allow_delete=false WHERE table_id=$1`, tableID)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, tableID)
		exec(`DELETE FROM record_data.fixture_records WHERE id IN ($1,$2,$3,$4,$5,$6)`, second, midnight, empty, created, conditional, upsert)
		exec(`DELETE FROM record_data.fixture_records WHERE title LIKE 'Temporal key %'`)
		exec(`DELETE FROM catalog_entity_keys WHERE id IN ($1,$2,$3)`, dateKey, instantKey, wallKey)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('event_local','event_date','event_wall','event_unknown','event_narrow')`, tableID)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN event_local,DROP COLUMN event_date,DROP COLUMN event_wall,DROP COLUMN event_narrow`)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured,datetime_behavior,datetime_format)
        VALUES (gen_random_uuid(),$1,'event_local','EventLocal','DateTime',true,'UserLocal','DateOnly'),
        (gen_random_uuid(),$1,'event_date','EventDate','DateTime',false,'DateOnly','DateOnly'),
        (gen_random_uuid(),$1,'event_wall','EventWall','DateTime',false,'TimeZoneIndependent','DateAndTime'),
        (gen_random_uuid(),$1,'event_unknown','EventUnknown','DateTime',false,NULL,NULL)`, tableID)
	exec(`UPDATE catalog_attributes SET datetime_min_supported_value='1753-01-01T01:00:00+01:00',
        datetime_max_supported_value='9999-12-31T23:59:59.999999Z',datetime_can_change_value=false,
        datetime_can_change_can_be_changed=true,datetime_can_change_managed_property_name='canchangedatetimebehavior'
        WHERE table_id=$1 AND logical_name='event_local'`, tableID)
	exec(`UPDATE record_data.fixture_records SET event_local='2026-10-25T02:30:00+02:00',event_date='2026-10-25',event_wall='2026-10-25T02:30:00' WHERE id=$1`, firstID)
	// Fictional agreement handover at the ambiguous Oslo wall-clock time.
	exec(`INSERT INTO record_data.fixture_records(id,title,event_local,event_date,event_wall) VALUES
        ($1,'Temporal handover two','2026-10-25T02:30:00+01:00','2026-10-25','2026-10-25T02:30:00'),
        ($2,'Temporal midnight','2026-10-25T00:15:00+02:00','2026-10-25','2026-10-25T00:15:00.123456'),
        ($3,'Temporal no handover',NULL,NULL,NULL)`, second, midnight, empty)
	attrs := base + "EntityDefinitions(" + tableID + ")/Attributes"
	typed := attrs + "(LogicalName='event_local')/" + dateTimeAttributeCast
	_, raw := request("GET", typed+"?$select=DateTimeBehavior,Format,MinSupportedValue,MaxSupportedValue,CanChangeDateTimeBehavior", "reader", "", 200, nil)
	var row struct {
		MetadataId, Format, MinSupportedValue, MaxSupportedValue string
		DateTimeBehavior                                         struct{ Value string }
		CanChangeDateTimeBehavior                                struct {
			Value, CanBeChanged        bool
			ManagedPropertyLogicalName string
		}
	}
	if err := json.Unmarshal([]byte(raw), &row); err != nil || row.MetadataId == "" || row.Format != "DateOnly" ||
		row.DateTimeBehavior.Value != "UserLocal" || row.MinSupportedValue != "1753-01-01T00:00:00Z" ||
		row.MaxSupportedValue != "9999-12-31T23:59:59.999999Z" ||
		row.CanChangeDateTimeBehavior.Value || !row.CanChangeDateTimeBehavior.CanBeChanged ||
		row.CanChangeDateTimeBehavior.ManagedPropertyLogicalName != "canchangedatetimebehavior" {
		t.Fatalf("DateTime metadata: %s", raw)
	}
	request("GET", attrs+"("+row.MetadataId+")/"+dateTimeAttributeCast, "reader", "", 200, nil)
	request("GET", attrs+"("+row.MetadataId+")/"+stringAttributeCast, "reader", "", 404, nil)
	request("GET", typed, "unknown", "", 403, nil)
	request("GET", typed, "", "", 401, nil)
	request("GET", attrs+"?$select=DateTimeBehavior", "reader", "", 400, nil)
	request("GET", attrs+"/"+dateTimeAttributeCast+"?$select=MaxLength", "reader", "", 400, nil)
	_, raw = request("GET", attrs+"(LogicalName='event_unknown')/"+dateTimeAttributeCast, "reader", "", 200, nil)
	for _, p := range []string{"DateTimeBehavior", "Format", "MinSupportedValue", "MaxSupportedValue", "CanChangeDateTimeBehavior"} {
		if !strings.Contains(raw, `"`+p+`":null`) {
			t.Fatalf("unknown DateTime facet %s: %s", p, raw)
		}
	}
	for _, tc := range []struct {
		filter string
		want   []string
	}{
		{"DateTimeBehavior/Value eq 'UserLocal'", []string{"event_local"}},
		{"DateTimeBehavior/Value eq 'DateOnly'", []string{"event_date"}},
		{"DateTimeBehavior/Value eq 'TimeZoneIndependent'", []string{"event_wall"}},
		{"Format eq Microsoft.Dynamics.CRM.DateTimeFormat'DateOnly'", []string{"event_date", "event_local"}},
		{"Format eq Microsoft.Dynamics.CRM.DateTimeFormat'DateAndTime'", []string{"event_wall"}},
		{"CanChangeDateTimeBehavior/Value eq false", []string{"event_local"}},
		{"CanChangeDateTimeBehavior/Value eq true", nil},
	} {
		_, raw = request("GET", attrs+"/"+dateTimeAttributeCast+"?$select=LogicalName&$filter="+url.QueryEscape(tc.filter), "reader", "", 200, nil)
		var out struct {
			Value []struct{ LogicalName string }
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out.Value) != len(tc.want) {
			t.Fatalf("DateTime filter %s: %s", tc.filter, raw)
		}
		for i, v := range out.Value {
			if v.LogicalName != tc.want[i] {
				t.Fatalf("DateTime filter %s: %s", tc.filter, raw)
			}
		}
	}
	for _, filter := range []string{"DateTimeBehavior/Value eq 'UTC'", "Format eq Microsoft.Dynamics.CRM.StringFormat'Text'", "CanChangeDateTimeBehavior/Value eq 'false'"} {
		request("GET", attrs+"/"+dateTimeAttributeCast+"?$filter="+url.QueryEscape(filter), "reader", "", 400, nil)
	}
	request("GET", attrs+"?$filter="+url.QueryEscape("DateTimeBehavior/Value eq 'DateOnly'"), "reader", "", 400, nil)
	request("PATCH", typed, "admin", `{"Format":"DateAndTime"}`, 405, nil)
	request("DELETE", typed, "admin", "", 405, nil)
	request("GET", collection+"("+firstID+")", "reader", "", 403, nil)
	request("GET", collection+"("+firstID+")?$select=event_local", "admin", "", 200, nil)
	request("GET", collection+"("+firstID+")?$select=event_unknown", "admin", "", 400, nil)
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	if !strings.Contains(raw, `Name="event_local" Type="Edm.DateTimeOffset"`) || !strings.Contains(raw, `Name="event_date" Type="Edm.Date"`) || !strings.Contains(raw, `Name="event_wall" Type="Edm.DateTimeOffset"`) || strings.Contains(raw, `Name="event_unknown"`) {
		t.Fatal("incorrect behavior-specific record model")
	}
	for _, sql := range []string{
		`UPDATE catalog_attributes SET datetime_behavior='UTC' WHERE table_id=$1 AND logical_name='event_local'`,
		`UPDATE catalog_attributes SET datetime_format='DateAndTime' WHERE table_id=$1 AND logical_name='event_date'`,
		`UPDATE catalog_attributes SET datetime_format='DateOnly' WHERE table_id=$1 AND logical_name='title'`,
		`UPDATE catalog_attributes SET datetime_can_change_value=true WHERE table_id=$1 AND logical_name='event_unknown'`,
		`UPDATE catalog_attributes SET datetime_max_supported_value='infinity' WHERE table_id=$1 AND logical_name='event_local'`,
		`UPDATE catalog_attributes SET datetime_min_supported_value='1752-12-31T00:00:00Z' WHERE table_id=$1 AND logical_name='event_local'`,
		`UPDATE catalog_attributes SET datetime_min_supported_value='2020-01-01T00:00:00Z',datetime_max_supported_value='2019-01-01T00:00:00Z' WHERE table_id=$1 AND logical_name='event_local'`,
		`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='event_unknown'`,
		`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='event_unknown'`,
	} {
		if _, err := db.Exec(ctx, sql, tableID); err == nil {
			t.Fatalf("invalid DateTime configuration accepted: %s", sql)
		}
	}

	path := func(id string) string { return collection + "(" + id + ")" }
	read := func(id, token string, date, instant, wall any) {
		t.Helper()
		_, raw := request("GET", path(id)+"?$select=event_date,event_local,event_wall", token, "", 200, nil)
		var out map[string]any
		if err := json.Unmarshal([]byte(raw), &out); err != nil || out["event_date"] != date || out["event_local"] != instant || out["event_wall"] != wall {
			t.Fatalf("temporal record: %s", raw)
		}
		if token == "reader" && instant == nil {
			if _, ok := out["event_local"]; ok {
				t.Fatalf("secured temporal value leaked: %s", raw)
			}
		}
	}
	read(firstID, "admin", "2026-10-25", "2026-10-25T00:30:00Z", "2026-10-25T02:30:00Z")
	read(second, "admin", "2026-10-25", "2026-10-25T01:30:00Z", "2026-10-25T02:30:00Z")
	read(midnight, "admin", "2026-10-25", "2026-10-24T22:15:00Z", "2026-10-25T00:15:00.123456Z")
	read(empty, "admin", nil, nil, nil)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','read','global')`, role)
	read(firstID, "reader", "2026-10-25", nil, "2026-10-25T02:30:00Z")
	request("GET", path(firstID)+"/event_local", "reader", "", 404, nil)
	request("GET", path(firstID)+"/event_local/$value", "reader", "", 404, nil)
	request("GET", collection+"/$count?$filter="+url.QueryEscape("event_local eq 2026-10-25T00:30:00Z"), "reader", "", 403, nil)
	request("GET", collection+"?$select=id&$orderby=event_local", "reader", "", 403, nil)
	for _, tc := range []struct{ field, want string }{
		{"event_date", "2026-10-25"}, {"event_local", "2026-10-25T00:30:00Z"}, {"event_wall", "2026-10-25T02:30:00Z"},
	} {
		h, raw := request("GET", path(firstID)+"/"+tc.field, "admin", "", 200, nil)
		assertJSONProperty(t, h, raw, "$metadata#fixture_records("+firstID+")/"+tc.field, tc.want)
		_, raw = request("GET", path(firstID)+"/"+tc.field+"/$value", "admin", "", 200, nil)
		if raw != tc.want {
			t.Fatalf("raw %s: %q", tc.field, raw)
		}
		request("GET", path(empty)+"/"+tc.field, "admin", "", 204, nil)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','event_local','read')`, role)
	read(second, "reader", "2026-10-25", "2026-10-25T01:30:00Z", "2026-10-25T02:30:00Z")
	for _, tc := range []struct{ filter, count string }{
		{"event_date eq 2026-10-25", "3"}, {"event_date ne 2026-10-25", "1"}, {"event_date lt 2026-10-26", "3"}, {"event_date ge null", "1"},
		{"event_local eq 2026-10-25T02:30:00+02:00", "1"}, {"event_local eq 2026-10-25T02:30:00+01:00", "1"},
		{"event_local eq 2026-10-25T00:15:00+02:00 and event_date eq 2026-10-25", "1"},
		{"event_local eq 2026-10-24T22:15:00Z", "1"}, {"event_local gt 2026-10-25T00:30:00Z", "1"},
		{"not (event_local gt 2026-10-25T00:30:00Z)", "3"},
		{"event_wall eq 2026-10-25T02:30:00Z", "2"}, {"event_wall lt 2026-10-25T02:30:00Z", "1"},
		{"event_wall eq 2026-10-25T00:15:00.123456Z", "1"},
	} {
		_, raw := request("GET", collection+"/$count?$filter="+url.QueryEscape(tc.filter), "reader", "", 200, nil)
		if raw != tc.count {
			t.Fatalf("temporal filter %s: %s", tc.filter, raw)
		}
	}
	for _, bad := range []string{"event_date eq '2026-10-25'", "event_date eq 2026-10-25T00:00:00Z", "event_local eq 2026-10-25", "event_local eq '2026-10-25T00:00:00Z'", "event_wall eq 2026-10-25T02:30:00+02:00", "event_date eq 2026-02-30", "event_local gt 2026-10-25T02:30:00+15:00", "contains(event_wall,'2026')", "title eq 2026-10-25"} {
		request("GET", collection+"/$count?$filter="+url.QueryEscape(bad), "reader", "", 400, nil)
	}
	// Unique instants are sorted chronologically across DST; resume over
	// nullable keys with a GUID tie breaker.
	next := collection + "?$select=id&$orderby=event_local&$count=true"
	for i, want := range []string{empty, midnight, firstID, second} {
		_, raw := request("GET", next, "reader", "", 200, nil, "odata.maxpagesize=1")
		var page struct {
			Value []map[string]any
			Next  string `json:"@odata.nextLink"`
			Count int    `json:"@odata.count"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Value) != 1 || page.Value[0]["id"] != want || len(page.Value[0]) != 1 || page.Count != 4 || (page.Next == "") != (i == 3) {
			t.Fatalf("temporal page: %s", raw)
		}
		next = page.Next
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='event_local'`, role)
	request("GET", path(firstID)+"/event_local", "reader", "", 404, nil)
	request("GET", collection+"/$count?$filter="+url.QueryEscape("event_local eq 2026-10-25T00:30:00Z"), "reader", "", 403, nil)
	// Migration flags and table/field grants are independent of read access.
	match := http.Header{"If-Match": []string{"*"}}
	createOnly := http.Header{"If-None-Match": []string{"*"}}
	exec(`UPDATE catalog_record_routes SET allow_create=true,allow_update=true WHERE table_id=$1`, tableID)
	request("PATCH", path(firstID), "admin", `{"event_date":"2026-10-26"}`, 400, match)
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('event_date','event_local','event_wall','title')`, tableID)
	request("PATCH", path(firstID), "reader", `{"event_date":"2026-10-26"}`, 403, match)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','write','global'),($1,'fixture_records','create','global')`, role)
	request("PATCH", path(firstID), "reader", `{"event_date":"2026-10-26","event_local":"2026-10-25T02:30:00+01:00"}`, 403, match)
	read(firstID, "admin", "2026-10-25", "2026-10-25T00:30:00Z", "2026-10-25T02:30:00Z")
	request("POST", collection, "admin", `{"title":"Temporal fixture disabled","event_date":"2026-10-25"}`, 400, nil)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name IN ('event_date','event_local','event_wall','title')`, tableID)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','event_local','read'),($1,'fixture_records','event_local','write')`, role)
	request("POST", collection, "reader", `{"id":"`+created+`","title":"Temporal fixture denied","event_local":"2026-10-25T02:30:00+02:00"}`, 403, nil)
	request("GET", path(created), "admin", "", 404, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','event_local','create')`, role)
	request("PATCH", path(firstID), "reader", `{"event_date":"2026-10-25","event_local":"2026-10-25T02:30:00+01:00","event_wall":"2026-10-25T02:30:00Z"}`, 204, match)
	read(firstID, "reader", "2026-10-25", "2026-10-25T01:30:00Z", "2026-10-25T02:30:00Z")
	request("PATCH", path(second), "reader", `{"event_local":"2026-10-25T02:30:00+02:00"}`, 204, match)
	read(second, "reader", "2026-10-25", "2026-10-25T00:30:00Z", "2026-10-25T02:30:00Z")
	request("PATCH", path(firstID), "reader", `{"event_local":"2026-10-25T00:15:00+02:00"}`, 204, match)
	read(firstID, "reader", "2026-10-25", "2026-10-24T22:15:00Z", "2026-10-25T02:30:00Z")
	for _, body := range []string{
		`{"event_date":"2026-02-29"}`, `{"event_date":"2026-10-25T00:00:00Z"}`, `{"event_date":20261025}`,
		`{"event_local":"2026-10-25"}`, `{"event_local":"2026-10-25T02:30:00"}`, `{"event_local":"2026-10-25T02:30:00+15:00"}`,
		`{"event_local":"1753-01-01T00:00:00+02:00"}`, `{"event_local":"2026-10-25T02:30:00.0000001Z"}`,
		`{"event_wall":"2026-10-25T02:30:00+02:00"}`, `{"event_wall":true}`,
		`{"event_date":"2026-10-26","event_wall":"not a date"}`,
	} {
		request("PATCH", path(firstID), "reader", body, 400, match)
	}
	read(firstID, "reader", "2026-10-25", "2026-10-24T22:15:00Z", "2026-10-25T02:30:00Z")
	exec(`UPDATE catalog_attributes SET datetime_min_supported_value='2026-10-25T00:00:00Z',datetime_max_supported_value='2026-12-31T00:00:00Z' WHERE table_id=$1 AND logical_name='event_date'`, tableID)
	request("PATCH", path(firstID), "reader", `{"event_date":"2026-10-24"}`, 400, match)
	request("PATCH", path(firstID), "reader", `{"event_date":"2027-01-01"}`, 400, match)
	// Reject the narrow timestamp typmod before it silently rounds.
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,datetime_behavior,datetime_format,allow_custom_create,allow_custom_update)
        VALUES(gen_random_uuid(),$1,'event_narrow','EventNarrow','DateTime','TimeZoneIndependent','DateAndTime',true,true)`, tableID)
	request("PATCH", path(firstID), "reader", `{"event_narrow":"2026-10-25T02:30:00.123456Z"}`, 400, match)
	request("PUT", path(firstID)+"/event_narrow", "reader", `{"value":"2026-10-25T02:30:00.123000Z"}`, 204, nil)
	_, raw = request("GET", path(firstID)+"/event_narrow/$value", "reader", "", 200, nil)
	if raw != "2026-10-25T02:30:00.123Z" {
		t.Fatalf("narrow timestamp: %s", raw)
	}
	request("PUT", path(firstID)+"/event_wall", "reader", `{"value":"2026-10-25T02:30:00.123000Z"}`, 204, nil)
	read(firstID, "reader", "2026-10-25", "2026-10-24T22:15:00Z", "2026-10-25T02:30:00.123Z")
	request("DELETE", path(firstID)+"/event_wall", "reader", "", 204, nil)
	request("GET", path(firstID)+"/event_wall/$value", "reader", "", 204, nil)
	request("PUT", path(firstID)+"/event_date", "reader", `{"value":"2026-12-31"}`, 204, nil)
	request("PATCH", path(firstID), "reader", `{"event_local":null}`, 204, match)
	read(firstID, "admin", "2026-12-31", nil, nil)
	request("POST", collection, "reader", `{"id":"`+created+`","title":"Temporal created","event_date":"2026-10-25","event_local":"2026-10-25T02:30:00+02:00","event_wall":"2026-10-25T02:30:00Z"}`, 204, nil)
	read(created, "reader", "2026-10-25", "2026-10-25T00:30:00Z", "2026-10-25T02:30:00Z")
	request("PATCH", path(conditional), "reader", `{"title":"Temporal conditional","event_local":"2026-10-25T02:30:00+01:00","event_wall":null}`, 204, createOnly)
	read(conditional, "reader", nil, "2026-10-25T01:30:00Z", nil)
	request("PATCH", path(conditional), "reader", `{"title":"Temporal duplicate","event_local":"2026-10-25T02:30:00+02:00"}`, 412, createOnly)
	request("PATCH", path(upsert), "reader", `{"title":"Temporal upsert","event_date":"2026-10-25","event_local":"2026-10-25T02:30:00+02:00"}`, 204, nil)
	request("PATCH", path(upsert), "reader", `{"event_local":"2026-10-25T02:30:00+01:00"}`, 204, nil)
	read(upsert, "reader", "2026-10-25", "2026-10-25T01:30:00Z", nil)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='event_local' AND operation='write'`, role)
	request("PATCH", path(upsert), "reader", `{"event_local":"2026-10-25T02:30:00+02:00"}`, 403, match)
	read(upsert, "reader", "2026-10-25", "2026-10-25T01:30:00Z", nil)
	// No schema or metadata change occurs even when the field is writable.
	request("PATCH", typed, "admin", `{"DateTimeBehavior":{"Value":"DateOnly"}}`, 405, nil)
	// Secured temporal attributes cannot address a record even for admin.
	instant := func(raw string) string { return collection + "(event_local=" + raw + ")" }
	request("GET", instant("2026-10-25T02:30:00+01:00"), "admin", "", 400, nil)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='event_local' AND operation='read'`, role)
	request("GET", instant("2026-10-25T02:30:00+01:00"), "reader", "", 403, nil)
	// Migration-owned unsecured keys with validated uniqueness. Reuse the
	// fictional DST handover rows, retaining both distinct instants.
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='event_local'`, tableID)
	exec(`UPDATE record_data.fixture_records SET event_local=NULL WHERE id IN ($1,$2,$3)`, created, conditional, upsert)
	exec(`UPDATE record_data.fixture_records SET event_local='2026-10-25T02:30:00+01:00' WHERE id=$1`, firstID)
	exec(`ALTER TABLE record_data.fixture_records ADD UNIQUE(event_local), ADD UNIQUE(title,event_date), ADD CONSTRAINT temporal_wall_key UNIQUE(event_narrow)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES
        ($1,$4,'date_key','DateKey',2),($2,$4,'instant_key','InstantKey',3),($3,$4,'wall_key','WallKey',4)`, dateKey, instantKey, wallKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,CASE logical_name WHEN 'title' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('title','event_date')`, dateKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='event_local'`, instantKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='event_narrow'`, wallKey, tableID)
	wall := func(raw string) string { return collection + "(event_narrow=" + raw + ")" }
	date := func(title, day string) string {
		return collection + "(title='" + url.PathEscape(title) + "',event_date=" + day + ")"
	}
	identity := func(address, want string) {
		t.Helper()
		_, raw := request("GET", address+"?$select=id", "reader", "", 200, nil)
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil || row["id"] != want {
			t.Fatalf("temporal key identity: %s", raw)
		}
	}
	identity(instant("2026-10-25T02:30:00+02:00"), second)
	identity(instant("2026-10-25T02:30:00+01:00"), firstID)
	identity(instant("2026-10-25T01:30:00Z"), firstID)
	identity(instant("2026-10-25T00:15:00+02:00"), midnight)
	identity(wall("2026-10-25T02:30:00.123000Z"), firstID)
	identity(date("Route fixture", "2026-12-31"), firstID)
	_, raw = request("GET", instant("2026-10-25T02:30:00+02:00")+"/event_local/$value", "reader", "", 200, nil)
	if raw != "2026-10-25T00:30:00Z" {
		t.Fatalf("temporal key raw %s", raw)
	}
	for _, bad := range []string{instant("'2026-10-25T01:30:00Z'"), instant("2026-10-25"), instant("2026-10-25T02:30:00"), wall("2026-10-25T02:30:00+02:00"), date("Route fixture", "2026-12-31T00:00:00Z"), collection + "(title=2026-10-25)", collection + "(event_unknown=2026-10-25)"} {
		request("GET", bad, "reader", "", 400, nil)
	}
	request("GET", instant("2026-10-25T03:30:00Z"), "reader", "", 404, nil)
	request("GET", instant("2026-10-25T01:30:00Z"), "unknown", "", 403, nil)
	addr := instant("2026-10-26T02:30:00+01:00")
	request("PATCH", addr, "reader", `{"title":"Temporal key mismatch","event_local":"2026-10-26T02:30:00+02:00"}`, 400, createOnly)
	request("PATCH", addr, "reader", `{"title":"Temporal key instant","event_local":"2026-10-26T01:30:00Z"}`, 204, createOnly)
	request("PATCH", addr, "reader", `{"title":"Temporal key renamed"}`, 204, match)
	request("GET", addr, "reader", "", 200, nil)
	request("PATCH", addr, "reader", `{"title":"Temporal key duplicate"}`, 412, createOnly)
	request("PATCH", addr, "reader", `{"event_local":"2026-10-26T03:30:00Z"}`, 400, match)
	request("PATCH", instant("2026-10-26T01:30:00Z"), "reader", `{"title":"Temporal key upsert","event_local":"2026-10-26T02:30:00+01:00"}`, 204, nil)
	request("PATCH", addr, "reader", `{"title":"Temporal key mismatch","event_local":"2026-10-26T02:30:00+02:00"}`, 400, nil)
	request("PATCH", instant("2026-10-27T02:30:00+01:00"), "reader", `{"title":"Temporal key new instant"}`, 204, nil)
	dateAddr := date("Temporal key date", "2026-11-01")
	request("PATCH", dateAddr, "reader", `{"event_wall":"2026-11-01T08:00:00Z","event_date":"2026-11-02"}`, 400, createOnly)
	request("PATCH", dateAddr, "reader", `{"event_wall":"2026-11-01T08:00:00Z","event_date":"2026-11-01"}`, 204, createOnly)
	request("PATCH", date("Temporal key out of range", "2026-10-24"), "admin", `{"event_wall":"2026-10-24T08:00:00Z"}`, 400, createOnly)
	wallAddr := wall("2026-11-01T08:00:00.123Z")
	request("PATCH", wall("2026-11-01T08:00:00.123456Z"), "reader", `{"title":"Temporal key precision"}`, 400, createOnly)
	request("PATCH", wallAddr, "reader", `{"title":"Temporal key wall","event_narrow":"2026-11-01T08:00:00.123000Z"}`, 204, createOnly)
	request("PATCH", wallAddr, "reader", `{"title":"Temporal key wall upsert","event_narrow":"2026-11-01T08:00:00.123Z"}`, 204, nil)
	request("PATCH", wallAddr, "reader", `{"title":"Temporal key mismatch","event_narrow":"2026-11-01T08:00:00.123+02:00"}`, 400, nil)
	exec(`UPDATE catalog_record_routes SET allow_delete=true WHERE table_id=$1`, tableID)
	request("DELETE", addr, "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','delete','global')`, role)
	request("DELETE", instant("2026-10-26T01:30:00Z"), "reader", "", 204, nil)
	request("GET", addr, "reader", "", 404, nil)
	request("DELETE", dateAddr, "reader", "", 204, nil)
	request("DELETE", wallAddr, "reader", "", 204, nil)
	exec(`ALTER TABLE record_data.fixture_records DROP CONSTRAINT temporal_wall_key`)
	request("GET", wall("2026-10-25T02:30:00.123Z"), "admin", "", 500, nil)
	// Invalid stored values and incorrect physical storage fail closed.
	exec(`UPDATE record_data.fixture_records SET event_date='infinity' WHERE id=$1`, firstID)
	request("GET", path(firstID)+"/event_date", "admin", "", 500, nil)
	exec(`UPDATE record_data.fixture_records SET event_date='2026-10-25' WHERE id=$1`, firstID)
	exec(`ALTER TABLE record_data.fixture_records ALTER COLUMN event_wall TYPE text`)
	request("GET", path(firstID)+"?$select=event_wall", "admin", "", 500, nil)
	request("PATCH", path(firstID), "admin", `{"event_wall":"2026-10-25T02:30:00Z"}`, 500, match)
}
