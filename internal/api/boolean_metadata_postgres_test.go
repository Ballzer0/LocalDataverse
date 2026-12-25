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

func testBooleanMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, ...string) (http.Header, string), base, tableID string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	root := base + "EntityDefinitions(" + tableID + ")/Attributes"
	path := root + "(LogicalName='active')/" + booleanAttributeCast
	cast := root + "/" + booleanAttributeCast
	var activeID string
	if err := db.QueryRow(ctx, `SELECT id::text FROM catalog_attributes WHERE table_id=$1 AND logical_name='active'`, tableID).Scan(&activeID); err != nil {
		t.Fatal(err)
	}
	const optionID = "28596acc-1c8f-441f-b1e6-c90233888912"
	query := "?$select=LogicalName,DefaultValue&$expand=OptionSet"
	_, raw := request("GET", path+query, "reader", "", 200)
	var unknown struct {
		DefaultValue *bool
		OptionSet    *struct{ MetadataId string }
	}
	if err := json.Unmarshal([]byte(raw), &unknown); err != nil || unknown.DefaultValue != nil || unknown.OptionSet != nil || !strings.Contains(raw, `"DefaultValue":null`) || !strings.Contains(raw, `"OptionSet":null`) {
		t.Fatalf("unknown Boolean metadata: %s", raw)
	}
	request("GET", path+"/OptionSet", "reader", "", 204)
	exec(`UPDATE catalog_attributes SET boolean_default_value=(logical_name='private_flag') WHERE table_id=$1 AND logical_name IN ('active','private_flag')`, tableID)
	exec(`INSERT INTO catalog_boolean_options(id,attribute_id,name,false_label,true_label)
        VALUES($1,$2,'fixture_active_options','[{"Label":"Inactive","LanguageCode":1033},{"Label":"Inaktiv","LanguageCode":1044}]',
        '[{"Label":"Active","LanguageCode":1033},{"Label":"Aktiv","LanguageCode":1044}]')`, optionID, activeID)
	defer func() {
		exec(`DELETE FROM catalog_boolean_options WHERE id=$1`, optionID)
		exec(`UPDATE catalog_attributes SET boolean_default_value=NULL WHERE table_id=$1 AND logical_name IN ('active','private_flag')`, tableID)
	}()
	type option struct {
		Value int
		Label metadataLabel
	}
	type definition struct {
		MetadataId, Name, OptionSetType string
		IsGlobal                        bool
		FalseOption, TrueOption         option
	}
	for _, address := range []string{path, root + "(" + activeID + ")/" + booleanAttributeCast} {
		_, raw = request("GET", address+query+"&LabelLanguages=1044", "reader", "", 200)
		var row struct {
			LogicalName, MetadataId string
			DefaultValue            *bool
			OptionSet               *definition
		}
		if err := json.Unmarshal([]byte(raw), &row); err != nil || row.LogicalName != "active" || row.MetadataId != activeID || row.DefaultValue == nil || *row.DefaultValue || row.OptionSet == nil {
			t.Fatalf("Boolean metadata: %s", raw)
		}
		got := row.OptionSet
		if got.MetadataId != optionID || got.Name != "fixture_active_options" || got.IsGlobal || got.OptionSetType != "Boolean" ||
			got.FalseOption.Value != 0 || got.TrueOption.Value != 1 ||
			len(got.FalseOption.Label.LocalizedLabels) != 1 || got.FalseOption.Label.LocalizedLabels[0].Label != "Inaktiv" ||
			len(got.TrueOption.Label.LocalizedLabels) != 1 || got.TrueOption.Label.LocalizedLabels[0].Label != "Aktiv" ||
			got.TrueOption.Label.UserLocalizedLabel == nil || got.TrueOption.Label.UserLocalizedLabel.Label != "Active" {
			t.Fatalf("Boolean options or label languages: %s", raw)
		}
	}
	for _, address := range []string{path, root + "(" + activeID + ")/" + booleanAttributeCast} {
		_, raw = request("GET", address+"/OptionSet?$select=TrueOption,FalseOption&LabelLanguages=1044", "reader", "", 200)
		var direct map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &direct); err != nil || len(direct) != 4 ||
			string(direct["MetadataId"]) != `"`+optionID+`"` ||
			!strings.Contains(string(direct["TrueOption"]), `"Label":"Aktiv"`) ||
			!strings.Contains(string(direct["FalseOption"]), `"Label":"Inaktiv"`) {
			t.Fatalf("direct Boolean options: %s", raw)
		}
	}
	request("GET", path+"/GlobalOptionSet", "reader", "", 404)
	request("GET", path+"/OptionSet?$select=Options", "reader", "", 400)
	request("GET", path+"/OptionSet?$expand=TrueOption", "reader", "", 400)
	request("GET", path+"/OptionSet", "unknown", "", 403)
	request("DELETE", path+"/OptionSet", "admin", "", 405)
	request("GET", root+"(LogicalName='private_flag')/"+booleanAttributeCast+"/OptionSet", "reader", "", 204)
	_, raw = request("GET", cast+"?$select=LogicalName,DefaultValue&$filter="+url.QueryEscape("DefaultValue eq true")+"&$expand=OptionSet", "reader", "", 200)
	var rows struct {
		Value []struct {
			LogicalName  string
			DefaultValue *bool
			OptionSet    *definition
		}
	}
	if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows.Value) != 1 || rows.Value[0].LogicalName != "private_flag" || rows.Value[0].DefaultValue == nil || !*rows.Value[0].DefaultValue || rows.Value[0].OptionSet != nil {
		t.Fatalf("Boolean true filter or missing local options: %s", raw)
	}
	_, raw = request("GET", cast+"?$select=LogicalName,DefaultValue&$filter="+url.QueryEscape("DefaultValue eq false"), "reader", "", 200)
	if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows.Value) != 1 || rows.Value[0].LogicalName != "active" || rows.Value[0].DefaultValue == nil || *rows.Value[0].DefaultValue {
		t.Fatalf("Boolean false filter: %s", raw)
	}
	_, raw = request("GET", path+"?$select=LogicalName&$expand="+url.QueryEscape("OptionSet($select=TrueOption,FalseOption)"), "reader", "", 200)
	var projected struct{ OptionSet map[string]json.RawMessage }
	if err := json.Unmarshal([]byte(raw), &projected); err != nil || len(projected.OptionSet) != 3 || projected.OptionSet["MetadataId"] == nil || projected.OptionSet["TrueOption"] == nil || projected.OptionSet["FalseOption"] == nil {
		t.Fatalf("Boolean option projection: %s", raw)
	}
	for _, bad := range []string{"OptionSet($select=Options)", "OptionSet($select=TrueOption,TrueOption)", "GlobalOptionSet", "OptionSet,OptionSet", "OptionSet($filter=Name eq 'x')"} {
		request("GET", path+"?$expand="+url.QueryEscape(bad), "reader", "", 400)
	}
	request("GET", root+"?$select=DefaultValue", "reader", "", 400)
	request("GET", root+"(LogicalName='title')/"+booleanAttributeCast, "reader", "", 404)
	request("GET", cast+"?$filter="+url.QueryEscape("DefaultValue eq 'false'"), "reader", "", 400)
	request("GET", path, "unknown", "", 403)
	request("PATCH", path, "admin", `{"DefaultValue":true}`, 405)
	for _, sql := range []string{
		`UPDATE catalog_attributes SET boolean_default_value=true WHERE table_id=$1 AND logical_name='title'`,
		`INSERT INTO catalog_boolean_options(id,attribute_id,name,false_label,true_label) SELECT gen_random_uuid(),id,'invalid_string','[]','[]' FROM catalog_attributes WHERE table_id=$1 AND logical_name='title'`,
		`UPDATE catalog_boolean_options SET false_label='{}' WHERE id=(SELECT b.id FROM catalog_boolean_options b JOIN catalog_attributes a ON a.id=b.attribute_id WHERE a.table_id=$1 AND a.logical_name='active')`,
	} {
		if _, err := db.Exec(ctx, sql, tableID); err == nil {
			t.Fatalf("invalid Boolean metadata accepted: %s", sql)
		}
	}
}
