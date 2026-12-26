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

// The reserved synthetic table is metadata-only. Discovering a definition,
// including unsupported platform types, must never grant record access.
func testAttributeIdentityMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, ...string) (http.Header, string),
	base, tableID string) {
	t.Helper()
	root := base + "EntityDefinitions(" + tableID + ")/Attributes"
	type fixture struct{ logical, kind, modern string }
	cases := []fixture{
		{"enabled", "Boolean", "BooleanType"}, {"customer", "Customer", "CustomerType"},
		{"date", "DateTime", "DateTimeType"}, {"decimal", "Decimal", "DecimalType"},
		{"doublevalue", "Double", "DoubleType"}, {"integer", "Integer", "IntegerType"},
		{"lookup", "Lookup", "LookupType"}, {"memo", "Memo", "MemoType"},
		{"money", "Money", "MoneyType"}, {"owner", "Owner", "OwnerType"},
		{"parties", "PartyList", "PartyListType"}, {"choice", "Picklist", "PicklistType"},
		{"state", "State", "StateType"}, {"status", "Status", "StatusType"},
		{"name", "String", "StringType"}, {"testid", "Uniqueidentifier", "UniqueidentifierType"},
		{"calendar", "CalendarRules", "CalendarRulesType"}, {"virtual", "Virtual", "VirtualType"},
		{"bigint", "BigInt", "BigIntType"}, {"managed", "ManagedProperty", "ManagedPropertyType"},
		{"entity", "EntityName", "EntityNameType"}, {"image", "Virtual", "ImageType"},
		{"multiselect", "Virtual", "MultiSelectPicklistType"}, {"unspecified", "Virtual", ""},
	}
	defer func() {
		if _, err := db.Exec(ctx, "DELETE FROM catalog_attributes WHERE table_id=$1", tableID); err != nil {
			t.Error(err)
		}
	}()
	for _, f := range cases {
		var modern *string
		if f.kind == "Virtual" && f.modern != "" {
			modern = &f.modern
		}
		if _, err := db.Exec(ctx, `INSERT INTO catalog_attributes
			(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured,virtual_attribute_type_name)
			VALUES(gen_random_uuid(),$1,$2,$2,$3,$4,$5,$6)`, tableID, f.logical, f.kind, f.logical == "testid", f.logical == "money", modern); err != nil {
			t.Fatal(err)
		}
	}
	type row struct {
		MetadataId, LogicalName, EntityLogicalName, AttributeType string
		IsPrimaryName, IsPrimaryId, IsSecured                     bool
		AttributeTypeName                                         *attributeTypeName
	}
	fields := "$select=LogicalName,EntityLogicalName,AttributeType,AttributeTypeName,IsPrimaryName,IsPrimaryId,IsSecured"
	_, raw := request("GET", root+"?"+fields, "reader", "", 200)
	var list struct{ Value []row }
	if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list.Value) != len(cases) {
		t.Fatalf("unexpected metadata-only rows: %s", raw)
	}
	byName := map[string]row{}
	for _, r := range list.Value {
		byName[r.LogicalName] = r
	}
	for _, f := range cases {
		r := byName[f.logical]
		if r.MetadataId == "" || r.EntityLogicalName != "testcatalog1" || r.AttributeType != f.kind ||
			r.IsPrimaryName != (f.logical == "name") || r.IsPrimaryId != (f.logical == "testid") || r.IsSecured != (f.logical == "money") ||
			(f.modern == "" && r.AttributeTypeName != nil) || (f.modern != "" && (r.AttributeTypeName == nil || r.AttributeTypeName.Value != f.modern)) {
			t.Fatalf("incorrect metadata for %s: %+v", f.logical, r)
		}
	}
	for _, f := range []struct{ predicate, names string }{
		{"AttributeTypeName/Value eq 'ImageType'", "image"},
		{"AttributeTypeName/Value eq 'MultiSelectPicklistType'", "multiselect"},
		{"AttributeTypeName/Value eq 'VirtualType'", "virtual"},
		{"AttributeTypeName/Value eq 'StringType'", "name"},
		{"AttributeType eq Microsoft.Dynamics.CRM.AttributeTypeCode'Virtual'", "image,multiselect,unspecified,virtual"},
		{"AttributeType eq Microsoft.Dynamics.CRM.AttributeTypeCode'Decimal'", "decimal"},
		{"IsPrimaryName eq true", "name"}, {"IsPrimaryId eq true", "testid"},
		{"IsSecured eq true", "money"}, {"EntityLogicalName eq 'account'", ""},
	} {
		_, raw = request("GET", root+"?$select=LogicalName&$filter="+url.QueryEscape(f.predicate), "reader", "", 200)
		var rows struct{ Value []row }
		if err := json.Unmarshal([]byte(raw), &rows); err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, r := range rows.Value {
			names = append(names, r.LogicalName)
		}
		if strings.Join(names, ",") != f.names {
			t.Fatalf("filter %s: %s", f.predicate, raw)
		}
	}
	name := byName["name"]
	for _, address := range []string{root + "(" + name.MetadataId + ")", root + "(LogicalName='name')"} {
		_, raw = request("GET", address+"/"+stringAttributeCast+"?"+fields, "reader", "", 200)
		var r row
		if err := json.Unmarshal([]byte(raw), &r); err != nil || r.MetadataId != name.MetadataId ||
			!r.IsPrimaryName || r.AttributeTypeName == nil || r.AttributeTypeName.Value != "StringType" {
			t.Fatalf("keyed typed identity: %s", raw)
		}
	}
	_, raw = request("GET", base+"EntityDefinitions(LogicalName='testcatalog1')?$expand="+
		url.QueryEscape("Attributes($select=LogicalName,EntityLogicalName,AttributeTypeName;$filter=AttributeTypeName/Value eq 'ImageType')"), "reader", "", 200)
	var nested struct{ Attributes []row }
	if err := json.Unmarshal([]byte(raw), &nested); err != nil || len(nested.Attributes) != 1 ||
		nested.Attributes[0].LogicalName != "image" || nested.Attributes[0].EntityLogicalName != "testcatalog1" {
		t.Fatalf("nested metadata type filter: %s", raw)
	}
	_, raw = request("GET", root+"/"+stringAttributeCast+"?$filter="+url.QueryEscape("AttributeTypeName/Value eq 'ImageType'"), "reader", "", 200)
	if !strings.Contains(raw, `"value":[]`) {
		t.Fatalf("cast and type filter must intersect: %s", raw)
	}
	for _, bad := range []string{"AttributeTypeName/Value eq 'BogusType'", "AttributeTypeName eq 'StringType'", "IsPrimaryName eq 'true'", "IsSecured eq 1", "AttributeType eq Microsoft.Dynamics.CRM.AttributeTypeCode'Bogus'"} {
		request("GET", root+"?$filter="+url.QueryEscape(bad), "reader", "", 400)
	}
	request("GET", root, "unknown", "", 403)
	request("PATCH", root+"(LogicalName='image')", "admin", `{"AttributeTypeName":{"Value":"VirtualType"}}`, 405)
	request("GET", base+"testcatalogs1", "admin", "", 404)
	for _, change := range []struct{ attr, value string }{{"name", "ImageType"}, {"image", "StringType"}, {"image", "BogusType"}} {
		if _, err := db.Exec(ctx, "UPDATE catalog_attributes SET virtual_attribute_type_name=$1 WHERE table_id=$2 AND logical_name=$3", change.value, tableID, change.attr); err == nil {
			t.Fatalf("invalid virtual type override accepted: %v", change)
		}
	}
}
