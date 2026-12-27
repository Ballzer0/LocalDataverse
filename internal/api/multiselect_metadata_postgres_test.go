package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testMultiSelectMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, ...string) (http.Header, string), base string) {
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
			t.Fatalf("invalid choice binding accepted: %s", sql)
		}
	}
	const table = "819d4515-0a09-49d0-b863-419a3c5dc101"
	const global = "819d4515-0a09-49d0-b863-419a3c5dc102"
	const local = "819d4515-0a09-49d0-b863-419a3c5dc103"
	const attr = "819d4515-0a09-49d0-b863-419a3c5dc104"
	const rowID = "819d4515-0a09-49d0-b863-419a3c5dc105"
	exec(`CREATE TABLE record_data.multiselect_cases(id uuid PRIMARY KEY, local_multi text, global_multi text, single integer)`)
	defer func() {
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, table)
		exec(`DELETE FROM catalog_choices WHERE id=$1`, global)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, table)
		exec(`DROP TABLE record_data.multiselect_cases`)
	}()
	exec(`INSERT INTO record_data.multiselect_cases VALUES($1,'100,200','100',100)`, rowID)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
 VALUES($1,'multiselect_case','MultiSelectCase','multiselect_cases','id','id','OrganizationOwned','multiselect_cases')`, table)
	exec(`INSERT INTO catalog_choices(id,name) VALUES($1,'multi_global_options')`, global)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,virtual_attribute_type_name,is_primary_id,is_secured,global_choice_id) VALUES
   ($1,$2,'local_multi','LocalMulti','Virtual','MultiSelectPicklistType',false,true,NULL),
   (gen_random_uuid(),$2,'global_multi','GlobalMulti','Virtual','MultiSelectPicklistType',false,false,$3),
   (gen_random_uuid(),$2,'unset_multi','UnsetMulti','Virtual','MultiSelectPicklistType',false,false,NULL),
   (gen_random_uuid(),$2,'single','Single','Picklist',NULL,false,false,$3),
   (gen_random_uuid(),$2,'image','Image','Virtual','ImageType',false,false,NULL),
   (gen_random_uuid(),$2,'generic','Generic','Virtual','VirtualType',false,false,NULL),
   (gen_random_uuid(),$2,'unspecified','Unspecified','Virtual',NULL,false,false,NULL),
   (gen_random_uuid(),$2,'id','Id','Uniqueidentifier',NULL,true,false,NULL)`, attr, table, global)
	// A local definition for Virtual must explicitly name the legacy type,
	// and only the exact multi-select subtype can bind it.
	reject(`INSERT INTO catalog_choices(id,attribute_id,name) VALUES($1,$2,'wrong_type')`, local, attr)
	exec(`INSERT INTO catalog_choices(id,attribute_id,attribute_type,name) VALUES($1,$2,'Virtual','multi_local_options')`, local, attr)
	exec(`INSERT INTO catalog_choice_options(choice_id,value,position,label) VALUES
 ($1,200,0,'[{"Label":"Two hundred","LanguageCode":1033},{"Label":"To hundre","LanguageCode":1044}]'),
 ($1,100,1,'[{"Label":"One hundred","LanguageCode":1033}]'),
 ($2,100,0,'[{"Label":"Shared option","LanguageCode":1033}]'),($2,101,1,'[{"Label":"Other shared option","LanguageCode":1033}]')`, local, global)
	for _, name := range []string{"image", "generic", "unspecified", "global_multi"} {
		reject(`INSERT INTO catalog_choices(id,attribute_id,attribute_type,name)
  SELECT gen_random_uuid(),id,'Virtual','ineligible' FROM catalog_attributes WHERE table_id=$1 AND logical_name=$2`, table, name)
	}
	for _, name := range []string{"image", "generic", "unspecified", "local_multi", "id"} {
		reject(`UPDATE catalog_attributes SET global_choice_id=$3 WHERE table_id=$1 AND logical_name=$2`, table, name, global)
	}
	for _, name := range []string{"local_multi", "global_multi"} {
		reject(`UPDATE catalog_attributes SET virtual_attribute_type_name='ImageType' WHERE table_id=$1 AND logical_name=$2`, table, name)
		reject(`UPDATE catalog_attributes SET virtual_attribute_type_name=NULL WHERE table_id=$1 AND logical_name=$2`, table, name)
	}
	reject(`INSERT INTO catalog_choices(id,attribute_type,name) VALUES(gen_random_uuid(),'Virtual','invalid_global')`)
	reject(`UPDATE catalog_attributes SET global_choice_id=$2 WHERE id=$1`, attr, local)
	reject(`UPDATE catalog_attributes SET allow_custom_create=true WHERE id=$1`, attr)
	reject(`UPDATE catalog_attributes SET allow_custom_update=true WHERE id=$1`, attr)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true, allow_custom_update=true WHERE table_id=$1 AND logical_name='single'`, table)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_create,allow_update) VALUES($1,'multiselect_cases',true,true)`, table)
	meta := base + "EntityDefinitions(" + table + ")/Attributes"
	type option struct {
		Value int
		Label metadataLabel
	}
	type definition struct {
		MetadataId, Name, OptionSetType string
		IsGlobal                        bool
		Options                         []option
	}
	type field struct {
		MetadataId, LogicalName, AttributeType string
		AttributeTypeName                      attributeTypeName
		OptionSet, GlobalOptionSet             *definition
	}
	get := func(path string, who string, want int) string {
		t.Helper()
		_, raw := request("GET", path, who, "", want)
		return raw
	}
	for _, path := range []string{meta + "(" + attr + ")", meta + "(LogicalName='local_multi')"} {
		raw := get(path+"/"+multiSelectAttributeCast+"?$expand=OptionSet,GlobalOptionSet&LabelLanguages=1044", "reader", 200)
		var f field
		if err := json.Unmarshal([]byte(raw), &f); err != nil || f.MetadataId != attr || f.AttributeType != "Virtual" || f.AttributeTypeName.Value != "MultiSelectPicklistType" || f.OptionSet == nil || f.GlobalOptionSet == nil {
			t.Fatalf("multi-select cast: %s", raw)
		}
		for _, o := range []*definition{f.OptionSet, f.GlobalOptionSet} {
			if o.MetadataId != local || o.IsGlobal || o.OptionSetType != "Picklist" || len(o.Options) != 2 || o.Options[0].Value != 200 || o.Options[1].Value != 100 || len(o.Options[0].Label.LocalizedLabels) != 1 || o.Options[0].Label.LocalizedLabels[0].Label != "To hundre" || o.Options[0].Label.UserLocalizedLabel == nil || o.Options[0].Label.UserLocalizedLabel.Label != "Two hundred" {
				t.Fatalf("local definition: %+v", o)
			}
		}
		for _, nav := range []string{"OptionSet", "GlobalOptionSet"} {
			raw = get(path+"/"+multiSelectAttributeCast+"/"+nav+"?$select=Options", "reader", 200)
			var d definition
			if json.Unmarshal([]byte(raw), &d) != nil || d.MetadataId != local || len(d.Options) != 2 || d.Name != "" {
				t.Fatalf("direct option projection: %s", raw)
			}
		}
		get(path+"/"+picklistAttributeCast, "reader", 404)
	}
	raw := get(meta+"/"+multiSelectAttributeCast+"?$select=LogicalName&$expand=OptionSet($select=Options)", "reader", 200)
	var fields struct{ Value []field }
	if json.Unmarshal([]byte(raw), &fields) != nil || len(fields.Value) != 3 || fields.Value[0].LogicalName != "global_multi" || fields.Value[0].OptionSet == nil || fields.Value[0].OptionSet.MetadataId != global || len(fields.Value[0].OptionSet.Options) != 2 || fields.Value[1].LogicalName != "local_multi" || fields.Value[2].LogicalName != "unset_multi" || fields.Value[2].OptionSet != nil {
		t.Fatalf("typed collection: %s", raw)
	}
	get(meta+"(LogicalName='unset_multi')/"+multiSelectAttributeCast+"/OptionSet", "reader", 204)
	for _, name := range []string{"single", "image", "generic", "unspecified"} {
		get(meta+"(LogicalName='"+name+"')/"+multiSelectAttributeCast, "reader", 404)
		get(meta+"(LogicalName='"+name+"')/"+multiSelectAttributeCast+"/OptionSet", "reader", 404)
	}
	raw = get(meta+"(LogicalName='global_multi')/"+multiSelectAttributeCast+"/GlobalOptionSet", "reader", 200)
	var globalDef definition
	if json.Unmarshal([]byte(raw), &globalDef) != nil || globalDef.MetadataId != global || !globalDef.IsGlobal || len(globalDef.Options) != 2 {
		t.Fatalf("global choice binding: %s", raw)
	}
	raw = get(meta+"(LogicalName='single')/"+picklistAttributeCast+"/OptionSet", "reader", 200)
	if json.Unmarshal([]byte(raw), &globalDef) != nil || globalDef.MetadataId != global || !globalDef.IsGlobal {
		t.Fatalf("single choice binding: %s", raw)
	}
	// Discovery cannot grant record access or turn unsupported Virtual
	// columns into ordinary strings or integers on the data surface.
	record := base + "multiselect_cases(" + rowID + ")"
	get(record, "reader", 403)
	raw = get(record, "admin", 200)
	if strings.Contains(raw, "local_multi") || strings.Contains(raw, "global_multi") || strings.Contains(raw, "100,200") {
		t.Fatalf("unsupported fields leaked: %s", raw)
	}
	get(record+"?$select=local_multi", "admin", 400)
	request("POST", meta, "admin", `{}`, 405)
	request("PATCH", meta+"("+attr+")/"+multiSelectAttributeCast, "admin", `{}`, 405)
	request("PATCH", record, "admin", `{"single":101}`, 204)
	request("PATCH", record, "admin", `{"local_multi":"100","single":100}`, 400)
	request("POST", base+"multiselect_cases", "admin", `{"global_multi":"100","single":100}`, 400)
	var count int
	var stored string
	var single int
	if err := db.QueryRow(ctx, `SELECT count(*),min(local_multi),min(single) FROM record_data.multiselect_cases`).Scan(&count, &stored, &single); err != nil || count != 1 || stored != "100,200" || single != 101 {
		t.Fatalf("unsupported writes affected physical rows: %d %q %d %v", count, stored, single, err)
	}
}
