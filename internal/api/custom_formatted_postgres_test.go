package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testFormattedRecords(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const table = "61a1fa01-ade0-43ca-991a-1d8e03af0101"
	const local = "61a1fa01-ade0-43ca-991a-1d8e03af0102"
	const global = "61a1fa01-ade0-43ca-991a-1d8e03af0103"
	const parent = "61a1fa01-ade0-43ca-991a-1d8e03af0104"
	const child = "61a1fa01-ade0-43ca-991a-1d8e03af0105"
	const missing = "61a1fa01-ade0-43ca-991a-1d8e03af0106"
	const retired = "61a1fa01-ade0-43ca-991a-1d8e03af0107"
	const parentAttr = "61a1fa01-ade0-43ca-991a-1d8e03af0108"
	const key = "61a1fa01-ade0-43ca-991a-1d8e03af0109"
	exec(`CREATE TABLE record_data.annotated_rows(id uuid PRIMARY KEY,title text NOT NULL UNIQUE,stage integer,private_stage integer,enabled boolean,parent_lookup uuid REFERENCES record_data.annotated_rows(id),_ldv_version uuid NOT NULL DEFAULT gen_random_uuid())`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='annotated_rows'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='annotated_rows'`, role)
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE referencing_attribute_id=$1`, parentAttr)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1`, parentAttr)
		exec(`DELETE FROM catalog_entity_keys WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_choices WHERE id IN ($1,$2)`, local, global)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.annotated_rows`)
	}()
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.annotated_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`INSERT INTO record_data.annotated_rows(id,title,stage,private_stage,enabled,parent_lookup) VALUES
		($1,'Parent',7,55,true,NULL),($2,'Child',0,55,false,$1),($3,'Missing',8,NULL,NULL,NULL),($4,'Retired',99,NULL,true,NULL)`, parent, child, missing, retired)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name) VALUES($1,'annotated_row','AnnotatedRow','annotated_rows','id','title','OrganizationOwned','annotated_rows')`, table)
	exec(`INSERT INTO catalog_choices(id,name) VALUES($1,'formatted_global')`, global)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured,global_choice_id) VALUES
		(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true,false,NULL),
		(gen_random_uuid(),$1,'title','Title','String',false,false,NULL),
		(gen_random_uuid(),$1,'stage','Stage','Picklist',false,false,NULL),
		(gen_random_uuid(),$1,'private_stage','PrivateStage','Picklist',false,true,$2),
		(gen_random_uuid(),$1,'enabled','Enabled','Boolean',false,false,NULL),
		($3,$1,'parent_lookup','ParentLookup','Lookup',false,false,NULL)`, table, global, parentAttr)
	exec(`INSERT INTO catalog_choices(id,attribute_id,name) SELECT $1,id,'formatted_local' FROM catalog_attributes WHERE table_id=$2 AND logical_name='stage'`, local, table)
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position,label) VALUES
		($1,7,0,'[{"Label":"Open","LanguageCode":1033},{"Label":"Åpen","LanguageCode":1044}]'),
		($1,0,1,'[{"Label":"Zero","LanguageCode":1033}]'),
		($1,8,2,'[{"Label":"Kun norsk","LanguageCode":1044}]'),
		($2,55,0,'[{"Label":"Confidential stage","LanguageCode":1033}]')`, local, global)
	exec(`INSERT INTO catalog_boolean_options(id,attribute_id,name,false_label,true_label)
		SELECT gen_random_uuid(),id,'formatted_enabled','[{"Label":"Disabled","LanguageCode":1033}]','[{"Label":"Enabled","LanguageCode":1033},{"Label":"Aktiv","LanguageCode":1044}]' FROM catalog_attributes WHERE table_id=$1 AND logical_name='enabled'`, table)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,emit_version) VALUES($1,'annotated_rows',true)`, table)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, parentAttr, table)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reverse_navigation)
		VALUES(gen_random_uuid(),'AnnotatedParent',$1,$2,'childRows','parentRecord',true,true)`, parentAttr, table)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'title_key','TitleKey',1)`, key, table)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, key, table)
	set := base + "annotated_rows"
	path := func(id string) string { return set + "(" + id + ")" }
	selected := "?$select=stage,enabled,private_stage"
	exact := `odata.include-annotations="` + formattedTerm + `"`
	wild := `odata.include-annotations="*"`
	suffix := "@" + formattedTerm
	decode := func(raw string) map[string]any {
		t.Helper()
		var r map[string]any
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	get := func(path, who string, want int, headers http.Header, prefs ...string) (http.Header, map[string]any) {
		t.Helper()
		h, raw := request("GET", path, who, "", want, headers, prefs...)
		if want == 200 {
			return h, decode(raw)
		}
		return h, nil
	}
	_, _ = get(path(parent)+selected, "reader", 403, nil, exact)
	exec(`INSERT INTO role_grants VALUES($1,'annotated_rows','read','global')`, role)
	h, raw := get(path(parent)+selected, "reader", 200, nil)
	tag := h.Get("ETag")
	if tag == "" || raw["stage"] != float64(7) || raw["enabled"] != true || raw["stage"+suffix] != nil {
		t.Fatalf("plain raw: %v %v", h, raw)
	}
	for _, pref := range []string{exact, wild, `odata.include-annotations="OData.Community.Display.V1.*"`} {
		h, row := get(path(parent)+selected, "reader", 200, nil, pref)
		if _, present := row["private_stage"]; present {
			t.Fatalf("denied raw value present: %v", row)
		}
		if _, present := row["private_stage"+suffix]; present {
			t.Fatalf("denied annotation present: %v", row)
		}
		applied := exact
		if pref == wild {
			applied = `odata.include-annotations="` + formattedTerm + "," + associatedNavigationTerm + "," + lookupLogicalNameTerm + `"`
		}
		if row["stage"] != float64(7) || row["stage"+suffix] != "Open" || row["enabled"] != true || row["enabled"+suffix] != "Enabled" || row["private_stage"] != nil || row["private_stage"+suffix] != nil || h.Get("Preference-Applied") != applied {
			t.Fatalf("formatted projection: %v %v", h, row)
		}
	}
	_, row := get(path(child)+selected, "reader", 200, nil, exact)
	if row["stage"] != float64(0) || row["stage"+suffix] != "Zero" || row["enabled"] != false || row["enabled"+suffix] != "Disabled" {
		t.Fatalf("zero/false: %v", row)
	}
	for _, id := range []string{missing, retired} {
		_, row := get(path(id)+selected, "reader", 200, nil, exact)
		if _, ok := row["stage"+suffix]; ok {
			t.Fatalf("invented missing label: %v", row)
		}
		if id == missing && (row["enabled"] != nil || row["enabled"+suffix] != nil) {
			t.Fatalf("null Boolean: %v", row)
		}
	}
	_, row = get(path(parent)+"?$select=title", "reader", 200, nil, wild)
	if row["stage"+suffix] != nil || row["enabled"+suffix] != nil || row["title"+suffix] != nil {
		t.Fatalf("unprojected annotation: %v", row)
	}
	_, row = get(path(parent)+selected, "reader", 200, nil, `odata.include-annotations="*,-`+formattedTerm+`"`)
	if row["stage"+suffix] != nil {
		t.Fatalf("excluded annotation: %v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'annotated_rows','private_stage','read')`, role)
	_, row = get(path(parent)+selected, "reader", 200, nil, exact)
	if row["private_stage"] != float64(55) || row["private_stage"+suffix] != "Confidential stage" {
		t.Fatalf("global choice: %v", row)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='annotated_rows'`, role)
	_, row = get(path(parent)+selected, "reader", 200, nil, exact)
	if row["private_stage"+suffix] != nil {
		t.Fatalf("revoked formatted grant: %v", row)
	}
	_, row = get(set+"(title='Parent')"+selected, "reader", 200, nil, wild)
	if row["stage"+suffix] != "Open" {
		t.Fatalf("alternate key: %v", row)
	}
	_, row = get(path(child)+"/parentRecord?$select=stage", "reader", 200, nil, exact)
	if row["stage"+suffix] != "Open" {
		t.Fatalf("navigation annotation: %v", row)
	}
	_, row = get(path(parent)+"?$select=stage&$expand=childRows($select=stage,enabled)", "reader", 200, nil, exact)
	children := row["childRows"].([]any)
	if row["stage"+suffix] != "Open" || len(children) != 1 || children[0].(map[string]any)["enabled"+suffix] != "Disabled" {
		t.Fatalf("expand annotation: %v", row)
	}
	h, row = get(set+"?$select=stage&$orderby=title", "reader", 200, nil, wild, "odata.maxpagesize=1")
	if !strings.Contains(h.Get("Preference-Applied"), formattedTerm) || !strings.Contains(h.Get("Preference-Applied"), lookupLogicalNameTerm) || !strings.Contains(h.Get("Preference-Applied"), "odata.maxpagesize=1") || row["@odata.nextLink"] == nil {
		t.Fatalf("combined paging preference: %v %v", h, row)
	}
	// Malformed labels must not affect unauthenticated/denied/unprojected
	// values, or ordinary raw GETs. Fail closed rather than choose a
	// random translation when a projected requested label is ambiguous.
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"Confidential A","LanguageCode":1033},{"Label":"Confidential B","LanguageCode":1033}]' WHERE choice_id=$1 AND value=55`, global)
	_, row = get(path(parent)+selected, "reader", 200, nil, exact)
	if _, present := row["private_stage"+suffix]; present {
		t.Fatalf("denied malformed label: %v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'annotated_rows','private_stage','read')`, role)
	_, _ = get(path(parent)+selected, "reader", 500, nil, exact)
	_, _ = get(path(parent)+selected, "reader", 200, nil)
	_, _ = get(path(parent)+"?$select=stage", "reader", 200, nil, exact)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='annotated_rows'`, role)
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"Confidential stage","LanguageCode":1033}]' WHERE choice_id=$1 AND value=55`, global)
	// A catalog label can change without changing the record ETag.
	public := path(parent) + "?$select=stage,enabled"
	h, _ = get(public, "reader", 200, nil)
	conditional := http.Header{"If-None-Match": {h.Get("ETag")}}
	_, _ = get(public, "reader", 304, conditional)
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"Renamed","LanguageCode":1033}]' WHERE choice_id=$1 AND value=7`, local)
	h, row = get(public, "reader", 200, conditional, exact)
	if row["stage"+suffix] != "Renamed" || h.Get("ETag") != conditional.Get("If-None-Match") {
		t.Fatalf("annotation ETag: %v %v", h, row)
	}
	media, body := batchBody(t, "GET "+public+" HTTP/1.1\r\nPrefer: "+exact+"\r\n\r\n", batchGET(public))
	h, batchRaw := request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	res := readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(batchRaw)))
	if len(res) != 2 || res[0].status != 200 || res[0].header.Get("Preference-Applied") != exact || decode(res[0].body)["stage"+suffix] != "Renamed" || res[1].status != 200 || decode(res[1].body)["stage"+suffix] != nil {
		t.Fatalf("inner batch preference: %+v", res)
	}
	// Locale is loaded from the authenticated local principal, not a caller
	// header or the metadata translation-list filter. Different users of the
	// same row keep separate labels; changing settings does not change ETags.
	if _, err := db.Exec(ctx, `UPDATE principals SET ui_language_id=0 WHERE id=$1`, readerID); err == nil {
		t.Fatal("nonpositive UI language accepted")
	}
	exec(`UPDATE principals SET ui_language_id=1044 WHERE id=$1`, readerID)
	defer exec(`UPDATE principals SET ui_language_id=1033 WHERE id=$1`, readerID)
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"Open","LanguageCode":1033},{"Label":"Åpen","LanguageCode":1044}]' WHERE choice_id=$1 AND value=7`, local)
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"Confidential stage","LanguageCode":1033},{"Label":"Privat","LanguageCode":1044}]' WHERE choice_id=$1 AND value=55`, global)
	for _, tc := range []struct{ who, stage, enabled string }{
		{"reader", "Åpen", "Aktiv"}, {"admin", "Open", "Enabled"},
	} {
		h, row := get(public, tc.who, 200, http.Header{"If-None-Match": {conditional.Get("If-None-Match")}, "Accept-Language": {"nb-NO"}}, exact)
		if row["stage"+suffix] != tc.stage || row["enabled"+suffix] != tc.enabled || h.Get("ETag") != conditional.Get("If-None-Match") {
			t.Fatalf("language selection: %v %v", h, row)
		}
	}
	_, row = get(path(child)+selected, "reader", 200, nil, exact)
	if row["stage"+suffix] != "Zero" || row["enabled"+suffix] != "Disabled" || row["private_stage"+suffix] != nil {
		t.Fatalf("base-language fallback or secured field: %v", row)
	}
	_, row = get(path(missing)+selected, "reader", 200, nil, exact)
	if row["stage"+suffix] != "Kun norsk" {
		t.Fatalf("preferred-only label: %v", row)
	}
	_, row = get(path(parent)+"?$select=stage&$expand=childRows($select=stage,enabled)", "reader", 200, nil, exact)
	if row["stage"+suffix] != "Åpen" || row["childRows"].([]any)[0].(map[string]any)["enabled"+suffix] != "Disabled" {
		t.Fatalf("expanded language: %v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'annotated_rows','private_stage','read')`, role)
	_, row = get(path(parent)+selected, "reader", 200, nil, exact)
	if row["private_stage"+suffix] != "Privat" {
		t.Fatalf("localized global choice: %v", row)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='annotated_rows'`, role)
	// A chosen duplicate must not silently fall back to English.
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"Open","LanguageCode":1033},{"Label":"Åpen","LanguageCode":1044},{"Label":"Ambiguous","LanguageCode":1044}]' WHERE choice_id=$1 AND value=7`, local)
	_, _ = get(public, "reader", 500, nil, exact)
	_, row = get(public, "admin", 200, nil, exact)
	if row["stage"+suffix] != "Open" {
		t.Fatalf("unrelated duplicate locale interferes: %v", row)
	}
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"Open","LanguageCode":1033},{"Label":"Åpen","LanguageCode":1044}]' WHERE choice_id=$1 AND value=7`, local)

	// All localized metadata routes use the same trusted language, including
	// nested attributes/keys and both kinds of option metadata.
	translations := `[{"Label":"English","LanguageCode":1033},{"Label":"Norsk","LanguageCode":1044}]`
	exec(`UPDATE catalog_tables SET display_name=$2::jsonb WHERE id=$1`, table, translations)
	exec(`UPDATE catalog_attributes SET display_name=$2::jsonb WHERE table_id=$1 AND logical_name='stage'`, table, translations)
	exec(`UPDATE catalog_entity_keys SET display_name=$2::jsonb WHERE id=$1`, key, translations)
	meta := base + "EntityDefinitions(LogicalName='annotated_row')"
	filter := "?LabelLanguages=1033"
	checkLabel := func(label any, preferred string, code float64) {
		t.Helper()
		l := label.(map[string]any)
		all := l["LocalizedLabels"].([]any)
		user := l["UserLocalizedLabel"].(map[string]any)
		if len(all) != 1 || all[0].(map[string]any)["LanguageCode"] != float64(1033) || user["LanguageCode"] != code || user["Label"] != preferred {
			t.Fatalf("metadata language/filter separation: %v", l)
		}
	}
	_, row = get(meta+filter+"&$select=DisplayName&$expand=Attributes($select=DisplayName;$filter=LogicalName+eq+'stage'),Keys($select=DisplayName)", "reader", 200, nil)
	checkLabel(row["DisplayName"], "Norsk", 1044)
	checkLabel(row["Attributes"].([]any)[0].(map[string]any)["DisplayName"], "Norsk", 1044)
	checkLabel(row["Keys"].([]any)[0].(map[string]any)["DisplayName"], "Norsk", 1044)
	_, row = get(meta+"/Keys("+key+")"+filter, "reader", 200, nil)
	checkLabel(row["DisplayName"], "Norsk", 1044)
	_, row = get(meta+"/Attributes(LogicalName='stage')"+filter, "admin", 200, nil)
	checkLabel(row["DisplayName"], "English", 1033)
	_, row = get(meta+"/Attributes(LogicalName='stage')/"+picklistAttributeCast+"/OptionSet"+filter, "reader", 200, nil)
	checkLabel(row["Options"].([]any)[0].(map[string]any)["Label"], "Åpen", 1044)
	_, row = get(meta+"/Attributes(LogicalName='enabled')/"+booleanAttributeCast+"?LabelLanguages=1033&$expand=OptionSet", "reader", 200, nil)
	checkLabel(row["OptionSet"].(map[string]any)["TrueOption"].(map[string]any)["Label"], "Aktiv", 1044)
	checkLabel(row["OptionSet"].(map[string]any)["FalseOption"].(map[string]any)["Label"], "Disabled", 1033)
	_, row = get(base+globalChoicesSet+"("+global+")/"+optionSetCast+filter, "reader", 200, nil)
	checkLabel(row["Options"].([]any)[0].(map[string]any)["Label"], "Privat", 1044)
	media, body = batchBody(t, "GET "+public+" HTTP/1.1\r\nPrefer: "+exact+"\r\n\r\n", batchGET(meta+filter))
	h, batchRaw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	res = readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(batchRaw)))
	if len(res) != 2 || res[0].status != 200 || res[1].status != 200 || decode(res[0].body)["stage"+suffix] != "Åpen" {
		t.Fatalf("batch localized record/metadata: %+v", res)
	}
	checkLabel(decode(res[1].body)["DisplayName"], "Norsk", 1044)
	// Changing UI language cannot convey a table privilege. Authenticated
	// metadata discovery remains available even after record Read is revoked.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='annotated_rows'`, role)
	_, row = get(meta+filter, "reader", 200, nil)
	checkLabel(row["DisplayName"], "Norsk", 1044)
	_, _ = get(public, "reader", 403, nil, exact)
	// Revoking local activation denies both metadata and records regardless
	// of language. The fixture restores the principal on exit.
	exec(`UPDATE principals SET active=false WHERE id=$1`, readerID)
	defer exec(`UPDATE principals SET active=true WHERE id=$1`, readerID)
	_, _ = get(public, "reader", 403, nil, exact)
	_, _ = get(meta, "reader", 403, nil)

}
