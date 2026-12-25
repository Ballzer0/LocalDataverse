package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testStringFormatMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, ...string) (http.Header, string), keyed, tableID, nameID string) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	cast := keyed + "/Attributes/" + stringAttributeCast
	name := keyed + "/Attributes(LogicalName='name')/" + stringAttributeCast
	check := func(path, modern, legacy string) {
		t.Helper()
		_, raw := request("GET", path+"?$select=Format,FormatName", "reader", "", 200)
		var row struct {
			MetadataID string `json:"MetadataId"`
			Format     *string
			FormatName *struct{ Value string }
		}
		if err := json.Unmarshal([]byte(raw), &row); err != nil || row.MetadataID != nameID {
			t.Fatalf("format metadata: %s", raw)
		}
		if modern == "" {
			if row.Format != nil || row.FormatName != nil {
				t.Fatalf("unconfigured format invented: %s", raw)
			}
		} else if row.Format == nil || row.FormatName == nil || *row.Format != legacy || row.FormatName.Value != modern {
			t.Fatalf("modern/legacy format %s/%s: %s", modern, legacy, raw)
		}
	}
	check(name, "", "")
	defer exec(`UPDATE catalog_attributes SET string_format_name=NULL WHERE table_id=$1`, tableID)
	for _, tc := range []struct{ modern, legacy string }{
		{"Text", "Text"}, {"Email", "Email"}, {"TextArea", "TextArea"}, {"Url", "Url"},
		{"TickerSymbol", "TickerSymbol"}, {"VersionNumber", "VersionNumber"}, {"Phone", "Text"}, {"Json", "Text"}, {"RichText", "Text"},
	} {
		exec(`UPDATE catalog_attributes SET string_format_name=$2 WHERE id=$1`, nameID, tc.modern)
		check(name, tc.modern, tc.legacy)
		check(keyed+"/Attributes("+nameID+")/"+stringAttributeCast, tc.modern, tc.legacy)
	}
	exec(`UPDATE catalog_attributes SET string_format_name=CASE logical_name WHEN 'name' THEN 'Phone' WHEN 'secret' THEN 'Text' END WHERE table_id=$1 AND attribute_type='String'`, tableID)
	for _, tc := range []struct {
		filter string
		names  []string
	}{
		{"FormatName/Value eq 'Phone'", []string{"name"}},
		{"FormatName/Value eq 'Text'", []string{"secret"}},
		{"Format eq Microsoft.Dynamics.CRM.StringFormat'Text'", []string{"name", "secret"}},
		{"Format eq Microsoft.Dynamics.CRM.StringFormat'Phone'", nil},
		{"FormatName/Value eq 'Json'", nil},
	} {
		_, raw := request("GET", cast+"?$select=LogicalName,Format,FormatName&$filter="+url.QueryEscape(tc.filter), "reader", "", 200)
		var rows struct {
			Value []struct{ LogicalName string }
		}
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows.Value) != len(tc.names) {
			t.Fatalf("filter %s: %s", tc.filter, raw)
		}
		for i, n := range tc.names {
			if rows.Value[i].LogicalName != n {
				t.Fatalf("filter %s: %s", tc.filter, raw)
			}
		}
	}
	for _, bad := range []string{
		"Format eq 'Text'", "FormatName eq 'Phone'", "FormatName/Value eq 'Invalid'",
		"Format eq Microsoft.Dynamics.CRM.StringFormat'Invalid'",
		"FormatName/Value eq 'Phone' or FormatName/Value eq 'Text'",
	} {
		request("GET", cast+"?$filter="+url.QueryEscape(bad), "reader", "", 400)
	}
	request("GET", keyed+"/Attributes?$select=Format,FormatName", "reader", "", 400)
	request("GET", keyed+"/Attributes?$filter="+url.QueryEscape("FormatName/Value eq 'Phone'"), "reader", "", 400)
	request("GET", name+"?$filter="+url.QueryEscape("FormatName/Value eq 'Phone'"), "reader", "", 400)
	request("GET", name, "unknown", "", 403)
	request("PATCH", name, "admin", `{"FormatName":{"Value":"Email"}}`, 405)
	for _, query := range []string{
		"UPDATE catalog_attributes SET string_format_name='Invalid' WHERE table_id=$1 AND logical_name='name'",
		"UPDATE catalog_attributes SET string_format_name='Text' WHERE table_id=$1 AND logical_name='accountid'",
	} {
		if _, err := db.Exec(ctx, query, tableID); err == nil {
			t.Fatalf("unsupported format accepted: %s", query)
		}
	}
	check(name, "Phone", "Text")
}
