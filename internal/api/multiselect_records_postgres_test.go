package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testMultiSelectRecordReads(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err == nil {
			t.Fatalf("invalid opt-in accepted: %s", sql)
		}
	}
	const table = "c5d44801-4e1c-48a7-a81b-133713aa1201"
	const choice = "c5d44801-4e1c-48a7-a81b-133713aa1202"
	const parent = "c5d44801-4e1c-48a7-a81b-133713aa1203"
	const child = "c5d44801-4e1c-48a7-a81b-133713aa1204"
	const empty = "c5d44801-4e1c-48a7-a81b-133713aa1205"
	const lookup = "c5d44801-4e1c-48a7-a81b-133713aa1206"
	const local = "c5d44801-4e1c-48a7-a81b-133713aa1207"
	exec(`CREATE TABLE record_data.multiselect_reads(id uuid PRIMARY KEY,title text,choices integer[],secured_choices integer[],hidden_choices integer[],parent_lookup uuid REFERENCES record_data.multiselect_reads(id),_ldv_version uuid NOT NULL DEFAULT gen_random_uuid())`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='multiselect_reads'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='multiselect_reads'`, role)
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE referencing_attribute_id=$1`, lookup)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1`, lookup)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_choices WHERE id=$1`, choice)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.multiselect_reads`)
	}()
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.multiselect_reads FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`INSERT INTO record_data.multiselect_reads(id,title,choices,secured_choices,hidden_choices,parent_lookup) VALUES
 ($1,'Parent',ARRAY[2,1,0,-2147483648,2147483647],ARRAY[7,55],ARRAY[99],NULL),
 ($2,'Child',NULL,ARRAY[NULL]::integer[],ARRAY[99],$1),
 ($3,'Empty',ARRAY[]::integer[],NULL,NULL,NULL)`, parent, child, empty)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
 VALUES($1,'multiselect_read','MultiSelectRead','multiselect_reads','id','title','OrganizationOwned','multiselect_reads')`, table)
	exec(`INSERT INTO catalog_choices(id,name) VALUES($1,'multiselect_read_global')`, choice)
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position) VALUES($1,2,0),($1,1,1),($1,7,2)`, choice)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,virtual_attribute_type_name,is_primary_id,is_secured,global_choice_id,allow_multiselect_read) VALUES
 (gen_random_uuid(),$1,'id','Id','Uniqueidentifier',NULL,true,false,NULL,false),
 (gen_random_uuid(),$1,'title','Title','String',NULL,false,false,NULL,false),
 (gen_random_uuid(),$1,'choices','Choices','Virtual','MultiSelectPicklistType',false,false,$2,true),
 (gen_random_uuid(),$1,'secured_choices','SecuredChoices','Virtual','MultiSelectPicklistType',false,true,NULL,true),
 (gen_random_uuid(),$1,'hidden_choices','HiddenChoices','Virtual','MultiSelectPicklistType',false,false,$2,false),
 ($3,$1,'parent_lookup','ParentLookup','Lookup',NULL,false,false,NULL,false)`, table, choice, lookup)
	exec(`INSERT INTO catalog_choices(id,attribute_id,attribute_type,name) SELECT $2,id,'Virtual','multiselect_read_local' FROM catalog_attributes WHERE table_id=$1 AND logical_name='secured_choices'`, table, local)
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position) VALUES($1,7,0),($1,55,1)`, local)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_create,allow_update,emit_version) VALUES($1,'multiselect_reads',true,true,true)`, table)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, lookup, table)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reverse_navigation)
 VALUES(gen_random_uuid(),'MultiSelectParent',$1,$2,'children','parentRecord',true,true)`, lookup, table)
	reject(`UPDATE catalog_attributes SET allow_multiselect_read=true WHERE table_id=$1 AND logical_name='title'`, table)
	reject(`UPDATE catalog_attributes SET virtual_attribute_type_name=NULL WHERE table_id=$1 AND logical_name='choices'`, table)
	set := base + "multiselect_reads"
	path := func(id string) string { return set + "(" + id + ")" }
	get := func(p, who string, want int, h http.Header, prefs ...string) (http.Header, string) {
		t.Helper()
		return request("GET", p, who, "", want, h, prefs...)
	}
	decode := func(raw string) map[string]any {
		t.Helper()
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	_, _ = get(path(parent), "reader", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'multiselect_reads','read','global')`, role)
	h, raw := get(path(parent)+"?$select=choices,secured_choices", "reader", 200, nil)
	row := decode(raw)
	const value = "2,1,0,-2147483648,2147483647"
	if row["choices"] != value || row["secured_choices"] != nil || h.Get("ETag") == "" {
		t.Fatalf("projected choices or ETag: %v %v", h, row)
	}
	if _, present := row["secured_choices"]; present {
		t.Fatal("secured choices field present")
	}
	_, raw = get(path(parent)+"/choices", "reader", 200, nil)
	if decode(raw)["value"] != value {
		t.Fatalf("JSON property: %s", raw)
	}
	_, raw = get(path(parent)+"/choices/$value", "reader", 200, nil)
	if raw != value {
		t.Fatalf("raw property: %s", raw)
	}
	_, _ = get(path(parent)+"/secured_choices", "reader", 404, nil)
	_, _ = get(path(parent)+"/secured_choices/$value", "reader", 404, nil)
	_, _ = get(path(parent)+"?$select=hidden_choices", "admin", 400, nil)
	_, _ = get(path(child)+"/choices/$value", "reader", 204, nil)
	_, raw = get(path(empty)+"?$select=choices", "reader", 200, nil)
	if decode(raw)["choices"] != "" {
		t.Fatalf("empty array: %s", raw)
	}
	_, raw = get(path(child)+"?$select=choices,secured_choices", "reader", 200, nil)
	if v, present := decode(raw)["choices"]; !present || v != nil {
		t.Fatalf("null array: %s", raw)
	}
	_, raw = get(set+"?$select=id,choices&$filter="+url.QueryEscape("choices eq null")+"&$count=true", "reader", 200, nil)
	if decode(raw)["@odata.count"] != float64(1) {
		t.Fatalf("null filter: %s", raw)
	}
	_, _ = get(set+"?$filter="+url.QueryEscape("secured_choices ne null"), "reader", 403, nil)
	_, _ = get(set+"?$orderby=secured_choices", "reader", 403, nil)
	_, _ = get(set+"?$orderby=choices", "reader", 400, nil)
	for _, f := range []string{"choices eq '2,1'", "choices eq 2", "contains(choices,'2')", "choices gt 2"} {
		_, _ = get(set+"?$filter="+url.QueryEscape(f), "reader", 400, nil)
	}
	member := func(op, field, option string) string {
		return "Microsoft.Dynamics.CRM." + op + "(PropertyName='" + field + "',PropertyValues=['" + option + "'])"
	}
	contains2 := member("ContainValues", "choices", "2")
	excludes2 := member("DoesNotContainValues", "choices", "2")
	filterPath := func(route, expr string) string {
		return route + "?$select=title&$count=true&$filter=" + url.QueryEscape(expr)
	}
	for _, tc := range []struct {
		expr, title string
		count       int
	}{
		{contains2, "Parent", 1},
		{excludes2, "Empty", 1},
		{"not " + contains2, "Empty", 1},
		{"not (" + excludes2 + ")", "Parent", 1},
		{member("ContainValues", "choices", "-2147483648"), "Parent", 1},
		{member("ContainValues", "choices", "2147483647"), "Parent", 1},
		{member("ContainValues", "choices", "0"), "Parent", 1},
		{member("ContainValues", "choices", "21"), "", 0},
		{contains2 + " and title eq 'Parent'", "Parent", 1},
		{"not (" + contains2 + " or choices eq null)", "Empty", 1},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyValues=['2'],PropertyName='choices')", "Parent", 1},
	} {
		_, raw = get(filterPath(set, tc.expr), "reader", 200, nil)
		result := decode(raw)
		rows := result["value"].([]any)
		if result["@odata.count"] != float64(tc.count) || len(rows) != tc.count || (tc.count == 1 && rows[0].(map[string]any)["title"] != tc.title) {
			t.Fatalf("membership %s: %s", tc.expr, raw)
		}
	}
	_, raw = get(set+"/$count?$filter="+url.QueryEscape(contains2), "reader", 200, nil)
	if raw != "1" {
		t.Fatalf("membership count segment: %s", raw)
	}
	_, _ = get(filterPath(set, member("ContainValues", "title", "2")), "reader", 400, nil)
	_, _ = get(filterPath(set, member("ContainValues", "hidden_choices", "99")), "admin", 400, nil)
	securedMember := member("ContainValues", "secured_choices", "7")
	_, _ = get(filterPath(set, "title ne null or "+securedMember), "reader", 403, nil)
	_, _ = get(set+"/$count?$filter="+url.QueryEscape(securedMember), "reader", 403, nil)
	_, _ = get(filterPath(set, member("DoesNotContainValues", "secured_choices", "7")), "reader", 403, nil)
	_, _ = get(path(parent)+"?$select=id&$expand="+url.QueryEscape("children($select=title;$top=0;$filter="+securedMember+")"), "reader", 403, nil)
	// Inner batch reads use the same count and field-level authorization.
	filterMedia, filterBody := batchBody(t, batchGET(filterPath(set, contains2)), batchGET(set+"/$count?$filter="+url.QueryEscape(securedMember)))
	batchHeaders, batchRaw := request("POST", base+"$batch", "reader", filterBody, 200, http.Header{"Content-Type": {filterMedia}})
	filterResults := readBatchResults(t, 200, batchHeaders, io.NopCloser(strings.NewReader(batchRaw)))
	if len(filterResults) != 2 || filterResults[0].status != 200 || decode(filterResults[0].body)["@odata.count"] != float64(1) || filterResults[1].status != 403 {
		t.Fatalf("batch membership authorization: %+v", filterResults)
	}
	// The documented alias form uses typed request-local bindings. The same
	// table/field grants apply after resolution, including counts and batches.
	const aliasMember = "Microsoft.Dynamics.CRM.ContainValues(PropertyName=@f,PropertyValues=@v)"
	aliasOptions := func(field, value string) url.Values {
		return url.Values{"$filter": {aliasMember}, "@f": {"'" + field + "'"}, "@v": {"['" + value + "']"}}
	}
	aliasQuery := aliasOptions("choices", "2")
	aliasQuery.Set("$select", "title")
	aliasQuery.Set("$count", "true")
	_, raw = get(set+"?"+aliasQuery.Encode(), "reader", 200, nil)
	if row := decode(raw); row["@odata.count"] != float64(1) || row["value"].([]any)[0].(map[string]any)["title"] != "Parent" {
		t.Fatalf("alias membership: %s", raw)
	}
	negativeAlias := aliasOptions("choices", "2")
	negativeAlias.Set("$filter", "Microsoft.Dynamics.CRM.DoesNotContainValues(PropertyValues=@v,PropertyName=@f)")
	negativeAlias.Set("$select", "title")
	_, raw = get(set+"?"+negativeAlias.Encode(), "reader", 200, nil)
	if rows := decode(raw)["value"].([]any); len(rows) != 1 || rows[0].(map[string]any)["title"] != "Empty" {
		t.Fatalf("negative alias membership: %s", raw)
	}
	_, raw = get(set+"/$count?"+aliasOptions("choices", "2").Encode(), "reader", 200, nil)
	if raw != "1" {
		t.Fatalf("alias count segment: %s", raw)
	}
	_, _ = get(set+"/$count?"+aliasOptions("secured_choices", "7").Encode(), "reader", 403, nil)
	_, _ = get(set+"?"+aliasOptions("hidden_choices", "99").Encode(), "admin", 400, nil)
	_, _ = get(set+"?"+aliasOptions("title", "2").Encode(), "reader", 400, nil)
	_, _ = get(set+"?"+url.Values{"$filter": {aliasMember}, "@v": {"['2']"}}.Encode(), "reader", 400, nil)
	_, _ = get(path(parent)+"?"+url.Values{"$expand": {"children($filter=" + aliasMember + ")"}, "@f": {"'choices'"}, "@v": {"['2']"}}.Encode(), "reader", 400, nil)
	aliasBatchMedia, aliasBatchBody := batchBody(t, batchGET(set+"?"+aliasQuery.Encode()), batchGET(set+"?"+url.Values{"$filter": {aliasMember}}.Encode()))
	aliasBatchHeaders, aliasBatchRaw := request("POST", base+"$batch", "reader", aliasBatchBody, 200, http.Header{"Content-Type": {aliasBatchMedia}})
	aliasResults := readBatchResults(t, 200, aliasBatchHeaders, io.NopCloser(strings.NewReader(aliasBatchRaw)))
	if len(aliasResults) != 2 || aliasResults[0].status != 200 || decode(aliasResults[0].body)["@odata.count"] != float64(1) || aliasResults[1].status != 400 {
		t.Fatalf("batch alias scope: %+v", aliasResults)
	}
	// Exercise nested and standalone relationship collection filters and
	// continuation authorization using two matching rows.
	exec(`UPDATE record_data.multiselect_reads SET choices=ARRAY[2],secured_choices=ARRAY[7] WHERE id=$1`, child)
	_, raw = get(filterPath(path(parent)+"/children", contains2), "reader", 200, nil)
	if row := decode(raw); row["@odata.count"] != float64(1) || row["value"].([]any)[0].(map[string]any)["title"] != "Child" {
		t.Fatalf("related membership: %s", raw)
	}
	_, raw = get(path(parent)+"?$select=id&$expand="+url.QueryEscape("children($select=title;$filter="+contains2+")"), "reader", 200, nil)
	related := decode(raw)["children"].([]any)
	if len(related) != 1 || related[0].(map[string]any)["title"] != "Child" {
		t.Fatalf("nested membership: %s", raw)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'multiselect_reads','secured_choices','read')`, role)
	_, raw = get(filterPath(set, securedMember), "reader", 200, nil, "odata.maxpagesize=1")
	filteredPage := decode(raw)
	if filteredPage["@odata.count"] != float64(2) || len(filteredPage["value"].([]any)) != 1 || filteredPage["@odata.nextLink"] == nil {
		t.Fatalf("membership paging: %s", raw)
	}
	filterNext := filteredPage["@odata.nextLink"].(string)
	_, raw = get(filterNext, "reader", 200, nil)
	if len(decode(raw)["value"].([]any)) != 1 {
		t.Fatalf("membership continuation: %s", raw)
	}
	securedAliased := aliasOptions("secured_choices", "7")
	securedAliased.Set("$select", "title")
	securedAliased.Set("$count", "true")
	_, raw = get(set+"?"+securedAliased.Encode(), "reader", 200, nil, "odata.maxpagesize=1")
	aliasPage := decode(raw)
	if aliasPage["@odata.count"] != float64(2) || aliasPage["@odata.nextLink"] == nil {
		t.Fatalf("aliased paging: %s", raw)
	}
	aliasNext := aliasPage["@odata.nextLink"].(string)
	nextURL, err := url.Parse(aliasNext)
	if err != nil || nextURL.Query().Get("@f") != "'secured_choices'" || nextURL.Query().Get("@v") != "['7']" {
		t.Fatalf("alias bindings lost in continuation: %s %v", aliasNext, err)
	}
	_, raw = get(aliasNext, "reader", 200, nil)
	if len(decode(raw)["value"].([]any)) != 1 {
		t.Fatalf("aliased next page: %s", raw)
	}
	tampered := nextURL.Query()
	tampered.Set("@f", "'choices'")
	nextURL.RawQuery = tampered.Encode()
	_, _ = get(nextURL.String(), "reader", 400, nil)
	tampered.Set("@f", "'secured_choices'")
	tampered.Set("@v", "['55']")
	nextURL.RawQuery = tampered.Encode()
	_, _ = get(nextURL.String(), "reader", 400, nil)
	_, raw = get(path(parent)+"/children?"+aliasQuery.Encode(), "reader", 200, nil)
	if decode(raw)["@odata.count"] != float64(1) {
		t.Fatalf("navigation alias: %s", raw)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='multiselect_reads'`, role)
	_, _ = get(filterNext, "reader", 403, nil)
	_, _ = get(aliasNext, "reader", 403, nil)
	exec(`UPDATE record_data.multiselect_reads SET choices=NULL,secured_choices=ARRAY[NULL]::integer[] WHERE id=$1`, child)
	h, raw = get(set+"?$select=choices", "reader", 200, nil, "odata.maxpagesize=1")
	page := decode(raw)
	if len(page["value"].([]any)) != 1 || page["@odata.nextLink"] == nil {
		t.Fatalf("paged row: %v %v", h, page)
	}
	next := page["@odata.nextLink"].(string)
	_, raw = get(next, "reader", 200, nil)
	if len(decode(raw)["value"].([]any)) != 1 {
		t.Fatalf("next page: %s", raw)
	}
	_, raw = get(path(child)+"/parentRecord?$select=choices", "reader", 200, nil)
	if decode(raw)["choices"] != value {
		t.Fatalf("navigation: %s", raw)
	}
	_, raw = get(path(parent)+"?$select=id&$expand=children($select=choices)", "reader", 200, nil)
	children := decode(raw)["children"].([]any)
	if len(children) != 1 || children[0].(map[string]any)["choices"] != nil {
		t.Fatalf("expanded children: %s", raw)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'multiselect_reads','secured_choices','read')`, role)
	h, raw = get(path(parent)+"?$select=secured_choices", "reader", 200, nil)
	if decode(raw)["secured_choices"] != "7,55" {
		t.Fatalf("granted field: %s", raw)
	}
	_, _ = get(path(child)+"?$select=secured_choices", "reader", 500, nil)
	tag := h.Get("ETag")
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='multiselect_reads'`, role)
	h, raw = get(path(parent)+"?$select=secured_choices", "reader", 200, http.Header{"If-None-Match": {tag}})
	if _, present := decode(raw)["secured_choices"]; present || tag == "" || h.Get("ETag") != tag {
		t.Fatalf("revoked field conditional response: %v %s", h, raw)
	}
	_, _ = get(path(child)+"?$select=secured_choices", "reader", 200, nil)
	// A colliding ordinary navigation cannot bypass a secured multi-select
	// field or claim its name through expansion.
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='secured_choices' WHERE referencing_attribute_id=$1`, lookup)
	_, _ = get(path(child)+"/secured_choices", "reader", 404, nil)
	_, _ = get(path(child)+"?$select=id&$expand=secured_choices", "admin", 404, nil)
	exec(`UPDATE catalog_one_to_many_relationships SET referencing_navigation='parentRecord' WHERE referencing_attribute_id=$1`, lookup)
	// Formatted annotations resolve only authorized returned options, with
	// independent local/global definitions and the caller's trusted language.
	exact := `odata.include-annotations="` + formattedTerm + `"`
	suffix := "@" + formattedTerm
	selection := "?$select=choices,secured_choices"
	exec(`UPDATE catalog_choice_options SET label=CASE value
		WHEN 1 THEN '[{"Label":"One","LanguageCode":1033},{"Label":"En","LanguageCode":1044}]'::jsonb
		WHEN 2 THEN '[{"Label":"Two","LanguageCode":1033}]'::jsonb
		WHEN 7 THEN '[{"Label":"Global seven","LanguageCode":1033}]'::jsonb END WHERE choice_id=$1`, choice)
	exec(`UPDATE catalog_choice_options SET label=CASE value
		WHEN 7 THEN '[{"Label":"Local seven","LanguageCode":1033}]'::jsonb
		WHEN 55 THEN '[{"Label":"Private","LanguageCode":1033},{"Label":"Privat","LanguageCode":1044}]'::jsonb END WHERE choice_id=$1`, local)
	// First check omission when any historical value no longer has a label.
	_, raw = get(path(parent)+selection, "reader", 200, nil, exact)
	if row := decode(raw); row["choices"] != value || row["choices"+suffix] != nil || row["secured_choices"+suffix] != nil {
		t.Fatalf("retired selection or denied annotation: %v", row)
	}
	exec(`UPDATE record_data.multiselect_reads SET choices=ARRAY[1,2,7] WHERE id=$1`, parent)
	exec(`UPDATE principals SET ui_language_id=1044 WHERE id=$1`, readerID)
	defer exec(`UPDATE principals SET ui_language_id=1033 WHERE id=$1`, readerID)
	h, raw = get(path(parent)+selection, "reader", 200, nil, exact)
	tag = h.Get("ETag")
	if row := decode(raw); row["choices"] != "1,2,7" || row["choices"+suffix] != "En; Two; Global seven" || row["secured_choices"+suffix] != nil || h.Get("Preference-Applied") != exact {
		t.Fatalf("localized selections in wire order: %v %v", h, row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'multiselect_reads','secured_choices','read')`, role)
	_, raw = get(path(parent)+selection, "reader", 200, nil, exact)
	if row := decode(raw); row["secured_choices"+suffix] != "Local seven; Privat" || row["choices"+suffix] != "En; Two; Global seven" {
		t.Fatalf("independent choice definitions: %v", row)
	}
	_, raw = get(path(parent)+selection, "admin", 200, http.Header{"Accept-Language": {"nb-NO"}}, exact)
	if row := decode(raw); row["secured_choices"+suffix] != "Local seven; Private" || row["choices"+suffix] != "One; Two; Global seven" {
		t.Fatalf("administrator language: %v", row)
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='multiselect_reads'`, role)
	_, raw = get(path(parent)+selection, "reader", 200, http.Header{"If-None-Match": {tag}}, exact)
	if row := decode(raw); row["choices"+suffix] != "En; Two; Global seven" || row["secured_choices"+suffix] != nil {
		t.Fatalf("revoked annotated field: %v", row)
	}
	for _, id := range []string{child, empty} {
		_, raw = get(path(id)+selection, "reader", 200, nil, exact)
		if _, ok := decode(raw)["choices"+suffix]; ok {
			t.Fatalf("invented empty/null annotation: %s", raw)
		}
	}
	_, raw = get(path(parent)+selection, "reader", 200, nil, `odata.include-annotations="*,-`+formattedTerm+`"`)
	if decode(raw)["choices"+suffix] != nil {
		t.Fatalf("excluded annotation: %s", raw)
	}
	_, raw = get(path(child)+"?$select=id&$expand=parentRecord($select=choices)", "reader", 200, nil, exact)
	if row := decode(raw)["parentRecord"].(map[string]any); row["choices"+suffix] != "En; Two; Global seven" {
		t.Fatalf("expanded multi-select annotation: %v", row)
	}
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"New","LanguageCode":1044}]' WHERE choice_id=$1 AND value=1`, choice)
	h, raw = get(path(parent)+selection, "reader", 200, http.Header{"If-None-Match": {tag}}, exact)
	if decode(raw)["choices"+suffix] != "New; Two; Global seven" || h.Get("ETag") != tag {
		t.Fatalf("label change must not change record version: %v %s", h, raw)
	}
	formattedMedia, formattedBody := batchBody(t, "GET "+path(parent)+selection+" HTTP/1.1\r\nPrefer: "+exact+"\r\n\r\n", batchGET(path(parent)+selection))
	h, raw = request("POST", base+"$batch", "reader", formattedBody, 200, http.Header{"Content-Type": {formattedMedia}})
	formattedResults := readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(raw)))
	if len(formattedResults) != 2 || formattedResults[0].status != 200 || decode(formattedResults[0].body)["choices"+suffix] != "New; Two; Global seven" || formattedResults[1].status != 200 || decode(formattedResults[1].body)["choices"+suffix] != nil {
		t.Fatalf("inner batch annotation preference: %+v", formattedResults)
	}
	// A malformed secured definition must not be inspected after revocation.
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"A","LanguageCode":1044},{"Label":"B","LanguageCode":1044}]' WHERE choice_id=$1 AND value=55`, local)
	_, raw = get(path(parent)+selection, "reader", 200, nil, exact)
	if row := decode(raw); row["choices"+suffix] != "New; Two; Global seven" {
		t.Fatalf("denied malformed definition affected public labels: %v", row)
	} else if _, present := row["secured_choices"+suffix]; present {
		t.Fatalf("denied annotation present: %v", row)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'multiselect_reads','secured_choices','read')`, role)
	_, _ = get(path(parent)+selection, "reader", 500, nil, exact)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='multiselect_reads'`, role)
	// Ambiguous labels fail only when their returned option is requested.
	exec(`UPDATE catalog_choice_options SET label='[{"Label":"A","LanguageCode":1044},{"Label":"B","LanguageCode":1044}]' WHERE choice_id=$1 AND value=1`, choice)
	_, _ = get(path(parent)+selection, "reader", 500, nil, exact)
	_, _ = get(path(parent)+selection, "reader", 200, nil)
	_, _ = get(path(parent)+"?$select=title", "reader", 200, nil, exact)
	_, _ = get(path(empty)+selection, "reader", 200, nil, exact)
	// A lookahead row on a later page must not cause an annotation failure
	// in the current page, even though the raw projection decodes that row.
	_, raw = get(set+"?$select=choices&$orderby=title", "reader", 200, nil, exact, "odata.maxpagesize=2")
	firstPage := decode(raw)
	if len(firstPage["value"].([]any)) != 2 || firstPage["@odata.nextLink"] == nil {
		t.Fatalf("malformed label on lookahead page: %v", firstPage)
	}
	_, _ = get(firstPage["@odata.nextLink"].(string), "reader", 500, nil, exact)
	exec(`UPDATE catalog_choice_options SET label='[]' WHERE choice_id=$1 AND value=1`, choice)
	_, raw = get(path(parent)+selection, "reader", 200, nil, exact)
	if row := decode(raw); row["choices"] != "1,2,7" || row["choices"+suffix] != nil {
		t.Fatalf("missing translation must not produce partial annotation: %v", row)
	}
	exec(`UPDATE principals SET ui_language_id=1033 WHERE id=$1`, readerID)
	// Corrupt operator-supplied values fail closed only for returned projected
	// fields. A denied field never reaches the decoder.
	for _, invalid := range []string{"ARRAY[1,1]", "ARRAY[NULL]::integer[]", "ARRAY[[1,2],[3,4]]", "'[0:1]={1,2}'::integer[]", "ARRAY(SELECT generate_series(1,151))"} {
		exec("UPDATE record_data.multiselect_reads SET choices="+invalid+" WHERE id=$1", parent)
		_, _ = get(path(parent)+"?$select=title", "reader", 200, nil)
		_, _ = get(path(parent)+"?$select=choices", "reader", 500, nil)
		for _, f := range []string{member("ContainValues", "choices", "1"), member("DoesNotContainValues", "choices", "1"), "not " + member("ContainValues", "choices", "1")} {
			_, raw = get(filterPath(set, "title eq 'Parent' and ("+f+")"), "reader", 200, nil)
			if decode(raw)["@odata.count"] != float64(0) {
				t.Fatalf("malformed selection participated in membership: %s", raw)
			}
		}
	}
	exec(`UPDATE record_data.multiselect_reads SET choices=ARRAY(SELECT generate_series(1,150)) WHERE id=$1`, parent)
	_, raw = get(path(parent)+"?$select=choices", "reader", 200, nil)
	if len(strings.Split(decode(raw)["choices"].(string), ",")) != 150 {
		t.Fatalf("150 value limit: %s", raw)
	}
	exec(`UPDATE record_data.multiselect_reads SET choices=ARRAY[2,1,0,-2147483648,2147483647] WHERE id=$1`, parent)
	media, body := batchBody(t, batchGET(path(parent)+"?$select=choices"), batchGET(path(child)+"/choices/$value"))
	h, raw = request("POST", base+"$batch", "reader", body, 200, http.Header{"Content-Type": {media}})
	result := readBatchResults(t, 200, h, io.NopCloser(strings.NewReader(raw)))
	if len(result) != 2 || result[0].status != 200 || decode(result[0].body)["choices"] != value || result[1].status != 204 {
		t.Fatalf("batch records: %+v", result)
	}
	// CSDL advertises the opted-in fields as read-only Edm.String, not
	// the unsupported Virtual fields or physical array type.
	_, raw = get(base+"$metadata", "reader", 200, nil)
	type prop struct {
		Name        string `xml:"Name,attr"`
		Type        string `xml:"Type,attr"`
		Annotations []struct {
			Term string `xml:"Term,attr"`
		} `xml:"Annotation"`
	}
	var model struct {
		Schemas []struct {
			Types []struct {
				Name       string `xml:"Name,attr"`
				Properties []prop `xml:"Property"`
			} `xml:"EntityType"`
		} `xml:"DataServices>Schema"`
	}
	if err := xml.Unmarshal([]byte(raw), &model); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, schema := range model.Schemas {
		for _, typ := range schema.Types {
			if typ.Name == "multiselect_read" {
				for _, p := range typ.Properties {
					if p.Name == "hidden_choices" {
						t.Fatal("unopted property in CSDL")
					}
					if p.Name == "choices" || p.Name == "secured_choices" {
						if p.Type != "Edm.String" || len(p.Annotations) != 1 || p.Annotations[0].Term != "Org.OData.Core.V1.Permissions" {
							t.Fatalf("incorrect CSDL: %+v", p)
						}
						found++
					}
				}
			}
		}
	}
	if found != 2 {
		t.Fatalf("missing CSDL properties: %d", found)
	}
	request("PATCH", path(parent), "admin", `{"choices":"1"}`, 400, nil)
	request("POST", set, "admin", `{"choices":"1"}`, 400, nil)
	request("PUT", path(parent)+"/choices", "admin", `{"value":"1"}`, 400, nil)
	// Removing the migration-managed definition makes an enabled route
	// invalid; it cannot silently expose an arbitrary PostgreSQL array.
	exec(`UPDATE catalog_attributes SET global_choice_id=NULL WHERE table_id=$1 AND logical_name='choices'`, table)
	_, _ = get(path(parent)+"?$select=choices", "admin", 500, nil)
	_, raw = get(base+"$metadata", "admin", 200, nil)
	if strings.Contains(raw, `<Property Name="choices" Type="Edm.String"`) {
		t.Fatal("unbound mapping advertised")
	}
	exec(`UPDATE catalog_attributes SET global_choice_id=$2 WHERE table_id=$1 AND logical_name='choices'`, table, choice)
	// A physically incompatible enabled mapping fails closed and isn't advertised.
	exec(`ALTER TABLE record_data.multiselect_reads ALTER COLUMN choices TYPE text USING choices::text`)
	_, _ = get(path(parent)+"?$select=choices", "admin", 500, nil)
	_, raw = get(base+"$metadata", "admin", 200, nil)
	if strings.Contains(raw, `<Property Name="choices" Type="Edm.String"`) {
		t.Fatal("invalid mapping advertised")
	}
}
