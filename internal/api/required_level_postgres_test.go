package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Verify the managed-property representation independently of actual row
// permissions and without allowing any HTTP caller to modify metadata.
func testRequiredLevelMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, ...string) (http.Header, string), keyed, tableID, nameID string) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := keyed + "/Attributes"
	namePath := path + "(LogicalName='name')"
	const propertyName = "canmodifyrequirementlevelsettings"
	decode := func(raw string) map[string]json.RawMessage {
		t.Helper()
		var row map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	read := func(address, token string, want *catalog.RequiredLevel) {
		t.Helper()
		_, raw := request("GET", address+"?$select=RequiredLevel", token, "", 200)
		row := decode(raw)
		var got *catalog.RequiredLevel
		if err := json.Unmarshal(row["RequiredLevel"], &got); err != nil {
			t.Fatalf("read required level: %s", raw)
		}
		if (want == nil) != (got == nil) || (want != nil && *want != *got) || len(row) != 3 || row["MetadataId"] == nil || row["LogicalName"] != nil {
			t.Fatalf("required level projection: %s, want %#v", raw, want)
		}
	}
	read(namePath, "reader", nil)
	exec(`UPDATE catalog_attributes SET required_level=CASE logical_name WHEN 'accountid' THEN 'SystemRequired' WHEN 'name' THEN 'ApplicationRequired' WHEN 'secret' THEN 'Recommended' END,
        required_level_can_be_changed=logical_name<>'accountid',required_level_managed_property_name=$2
        WHERE table_id=$1 AND logical_name IN ('accountid','name','secret')`, tableID, propertyName)
	defer exec(`UPDATE catalog_attributes SET required_level=NULL,required_level_can_be_changed=NULL,required_level_managed_property_name=NULL WHERE table_id=$1`, tableID)
	intended := catalog.RequiredLevel{Value: "ApplicationRequired", CanBeChanged: true, ManagedPropertyLogicalName: propertyName}
	read(namePath, "reader", &intended)
	read(path+"("+nameID+")/"+stringAttributeCast, "admin", &intended)
	read(path+"(LogicalName='accountid')", "reader", &catalog.RequiredLevel{Value: "SystemRequired", CanBeChanged: false, ManagedPropertyLogicalName: propertyName})
	read(path+"(LogicalName='secret')", "reader", &catalog.RequiredLevel{Value: "Recommended", CanBeChanged: true, ManagedPropertyLogicalName: propertyName})
	filter := func(level string) string {
		return "RequiredLevel/Value eq Microsoft.Dynamics.CRM.AttributeRequiredLevel'" + level + "'"
	}
	for _, test := range []struct{ level, name string }{{"ApplicationRequired", "name"}, {"SystemRequired", "accountid"}, {"Recommended", "secret"}, {"None", ""}} {
		_, raw := request("GET", path+"?$select=LogicalName,RequiredLevel&$filter="+url.QueryEscape(filter(test.level)), "reader", "", 200)
		var rows struct {
			Value []struct {
				LogicalName   string
				RequiredLevel *catalog.RequiredLevel
			}
		}
		if err := json.Unmarshal([]byte(raw), &rows); err != nil {
			t.Fatal(err)
		}
		if test.name == "" {
			if len(rows.Value) != 0 {
				t.Fatalf("unknown metadata returned as None: %s", raw)
			}
		} else if len(rows.Value) != 1 || rows.Value[0].LogicalName != test.name || rows.Value[0].RequiredLevel == nil || rows.Value[0].RequiredLevel.Value != test.level {
			t.Fatalf("filter %s: %s", test.level, raw)
		}
	}
	_, raw := request("GET", keyed+"?$select=LogicalName&$expand="+url.QueryEscape("Attributes($select=LogicalName,RequiredLevel;$filter="+filter("ApplicationRequired")+")"), "reader", "", 200)
	var expanded struct {
		Attributes []struct {
			LogicalName   string
			RequiredLevel *catalog.RequiredLevel
		}
	}
	if err := json.Unmarshal([]byte(raw), &expanded); err != nil || len(expanded.Attributes) != 1 || expanded.Attributes[0].LogicalName != "name" ||
		expanded.Attributes[0].RequiredLevel == nil || *expanded.Attributes[0].RequiredLevel != intended {
		t.Fatalf("nested required level: %s", raw)
	}
	_, raw = request("GET", path+"/"+stringAttributeCast+"?$select=LogicalName&$filter="+url.QueryEscape(filter("SystemRequired")), "reader", "", 200)
	if !strings.Contains(raw, `"value":[]`) {
		t.Fatalf("cast must exclude non-string required level: %s", raw)
	}
	exec(`UPDATE catalog_attributes SET required_level='None' WHERE id=$1`, nameID)
	read(namePath, "reader", &catalog.RequiredLevel{Value: "None", CanBeChanged: true, ManagedPropertyLogicalName: propertyName})
	for _, bad := range []string{
		"RequiredLevel/Value eq 'ApplicationRequired'",
		"RequiredLevel/Value eq Microsoft.Dynamics.CRM.AttributeRequiredLevel'Unknown'",
		"RequiredLevel eq Microsoft.Dynamics.CRM.AttributeRequiredLevel'None'",
		filter("None") + " or " + filter("Recommended"),
	} {
		request("GET", path+"?$filter="+url.QueryEscape(bad), "reader", "", 400)
	}
	request("GET", namePath+"?$filter="+url.QueryEscape(filter("None")), "reader", "", 400)
	request("GET", keyed+"?$select=RequiredLevel", "reader", "", 400)
	request("GET", namePath, "unknown", "", 403)
	request("PATCH", namePath, "admin", `{"RequiredLevel":{"Value":"SystemRequired"}}`, 405)
	for _, query := range []string{
		"UPDATE catalog_attributes SET required_level='Invalid' WHERE id=$1",
		"UPDATE catalog_attributes SET required_level_can_be_changed=NULL WHERE id=$1",
		"UPDATE catalog_attributes SET required_level_managed_property_name='' WHERE id=$1",
		"UPDATE catalog_attributes SET required_level=NULL WHERE id=$1",
	} {
		if _, err := db.Exec(ctx, query, nameID); err == nil {
			t.Fatalf("invalid metadata accepted: %s", query)
		}
	}
	read(namePath, "reader", &catalog.RequiredLevel{Value: "None", CanBeChanged: true, ManagedPropertyLogicalName: propertyName})
}
