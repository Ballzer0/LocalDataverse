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

// Dates must be discovered correctly before enabling any date record IO.
// The reader in this fixture has no record privileges on fixture_records.
func testDateTimeMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN event_local timestamptz, ADD COLUMN event_date date, ADD COLUMN event_wall timestamp`)
	defer func() {
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('event_local','event_date','event_wall','event_unknown')`, tableID)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN event_local,DROP COLUMN event_date,DROP COLUMN event_wall`)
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
	exec(`UPDATE record_data.fixture_records SET event_local='2026-12-24T12:34:56Z',event_date='2026-12-25',event_wall='2026-12-26T07:30:00' WHERE id=$1`, firstID)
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
	request("GET", collection+"("+firstID+")?$select=event_local", "admin", "", 400, nil)
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	if strings.Contains(raw, `Name="event_local"`) || strings.Contains(raw, `Name="event_date"`) || strings.Contains(raw, `Name="event_wall"`) {
		t.Fatal("DateTime record properties advertised before implementation")
	}
	for _, sql := range []string{
		`UPDATE catalog_attributes SET datetime_behavior='UTC' WHERE table_id=$1 AND logical_name='event_local'`,
		`UPDATE catalog_attributes SET datetime_format='DateAndTime' WHERE table_id=$1 AND logical_name='event_date'`,
		`UPDATE catalog_attributes SET datetime_format='DateOnly' WHERE table_id=$1 AND logical_name='title'`,
		`UPDATE catalog_attributes SET datetime_can_change_value=true WHERE table_id=$1 AND logical_name='event_unknown'`,
		`UPDATE catalog_attributes SET datetime_max_supported_value='infinity' WHERE table_id=$1 AND logical_name='event_local'`,
		`UPDATE catalog_attributes SET datetime_min_supported_value='1752-12-31T00:00:00Z' WHERE table_id=$1 AND logical_name='event_local'`,
		`UPDATE catalog_attributes SET datetime_min_supported_value='2020-01-01T00:00:00Z',datetime_max_supported_value='2019-01-01T00:00:00Z' WHERE table_id=$1 AND logical_name='event_local'`,
		`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='event_date'`,
		`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='event_date'`,
	} {
		if _, err := db.Exec(ctx, sql, tableID); err == nil {
			t.Fatalf("invalid DateTime configuration accepted: %s", sql)
		}
	}
}
