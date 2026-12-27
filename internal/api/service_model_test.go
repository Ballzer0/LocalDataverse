package api

import (
	"encoding/json"
	"encoding/xml"
	"net/http"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

func TestMetadataServiceModel(t *testing.T) {
	handler := New(testVerifier{}, &testStore{}, nil)
	root := request(t, handler, http.MethodGet, "", "reader", "")
	csdl := request(t, handler, http.MethodGet, "$metadata", "reader", "")
	if root.Code != 200 || csdl.Code != 200 {
		t.Fatalf("service root %d, CSDL %d", root.Code, csdl.Code)
	}
	var rootDoc struct {
		Value []struct{ Name, URL, Kind string }
	}
	if err := json.Unmarshal(root.Body.Bytes(), &rootDoc); err != nil {
		t.Fatal(err)
	}
	type namedType struct {
		Name string `xml:"Name,attr"`
		Type string `xml:"Type,attr"`
	}
	var doc struct {
		Schema struct {
			Container struct {
				Sets []struct {
					Name string `xml:"Name,attr"`
					Type string `xml:"EntityType,attr"`
				} `xml:"EntitySet"`
			} `xml:"EntityContainer"`
			Enums []struct {
				Name    string `xml:"Name,attr"`
				Members []struct {
					Name  string `xml:"Name,attr"`
					Value int    `xml:"Value,attr"`
				} `xml:"Member"`
			} `xml:"EnumType"`
			ComplexTypes []struct {
				Name       string      `xml:"Name,attr"`
				Properties []namedType `xml:"Property"`
			} `xml:"ComplexType"`
			Types []struct {
				Name       string      `xml:"Name,attr"`
				Base       string      `xml:"BaseType,attr"`
				Properties []namedType `xml:"Property"`
				Navigation []namedType `xml:"NavigationProperty"`
			} `xml:"EntityType"`
		} `xml:"DataServices>Schema"`
	}
	if err := xml.Unmarshal(csdl.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	attributeCodes := map[string]int{}
	for i, name := range attributeTypeCodes {
		attributeCodes[name] = i
	}
	for _, enum := range doc.Schema.Enums {
		if enum.Name == "AttributeTypeCode" {
			for _, member := range enum.Members {
				if n, ok := attributeCodes[member.Name]; !ok || n != member.Value {
					t.Fatalf("invalid AttributeTypeCode: %#v", member)
				}
				delete(attributeCodes, member.Name)
			}
		}
	}
	if len(attributeCodes) != 0 {
		t.Fatalf("missing AttributeTypeCode members: %v", attributeCodes)
	}
	var typeNameOK bool
	for _, typ := range doc.Schema.ComplexTypes {
		if typ.Name == "AttributeTypeDisplayName" {
			typeNameOK = len(typ.Properties) == 1 && typ.Properties[0].Name == "Value" && typ.Properties[0].Type == "Edm.String"
		}
	}
	if !typeNameOK {
		t.Fatal("missing AttributeTypeDisplayName complex type")
	}
	formats := map[string]int{"None": 0, "Duration": 1, "TimeZone": 2, "Language": 3, "Locale": 4}
	for _, enum := range doc.Schema.Enums {
		if enum.Name != "IntegerFormat" {
			continue
		}
		for _, member := range enum.Members {
			if want, ok := formats[member.Name]; !ok || member.Value != want {
				t.Errorf("unexpected IntegerFormat member: %#v", member)
			}
			delete(formats, member.Name)
		}
	}
	if len(formats) != 0 {
		t.Errorf("missing IntegerFormat members: %#v", formats)
	}
	requiredLevels := map[string]int{"None": 0, "SystemRequired": 1, "ApplicationRequired": 2, "Recommended": 3}
	for _, enum := range doc.Schema.Enums {
		if enum.Name != "AttributeRequiredLevel" {
			continue
		}
		for _, member := range enum.Members {
			if n, ok := requiredLevels[member.Name]; !ok || n != member.Value {
				t.Fatalf("invalid required level enum: %#v", member)
			}
			delete(requiredLevels, member.Name)
		}
	}
	if len(requiredLevels) != 0 {
		t.Fatalf("missing required levels: %v", requiredLevels)
	}
	requiredProps := map[string]string{"Value": crmTypeNamespace + "AttributeRequiredLevel", "CanBeChanged": "Edm.Boolean", "ManagedPropertyLogicalName": "Edm.String"}
	for _, typ := range doc.Schema.ComplexTypes {
		if typ.Name != "AttributeRequiredLevelManagedProperty" {
			continue
		}
		for _, field := range typ.Properties {
			if requiredProps[field.Name] != field.Type {
				t.Fatalf("invalid required level CSDL: %#v", field)
			}
			delete(requiredProps, field.Name)
		}
	}
	if len(requiredProps) != 0 {
		t.Fatalf("missing required level CSDL: %v", requiredProps)
	}
	stringFormats := map[string]int{"Email": 0, "Text": 1, "TextArea": 2, "Url": 3, "TickerSymbol": 4, "PhoneticGuide": 5, "VersionNumber": 6, "Phone": 7, "Json": 8, "RichText": 9}
	for _, enum := range doc.Schema.Enums {
		if enum.Name != "StringFormat" {
			continue
		}
		for _, member := range enum.Members {
			if n, ok := stringFormats[member.Name]; !ok || n != member.Value {
				t.Fatalf("bad StringFormat member: %#v", member)
			}
			delete(stringFormats, member.Name)
		}
	}
	if len(stringFormats) != 0 {
		t.Fatalf("missing StringFormat members: %v", stringFormats)
	}
	dateFormats := map[string]int{"DateOnly": 0, "DateAndTime": 1}
	for _, enum := range doc.Schema.Enums {
		if enum.Name != "DateTimeFormat" {
			continue
		}
		for _, member := range enum.Members {
			if n, ok := dateFormats[member.Name]; !ok || n != member.Value {
				t.Fatalf("invalid datetime format: %#v", member)
			}
			delete(dateFormats, member.Name)
		}
	}
	if len(dateFormats) != 0 {
		t.Fatalf("missing datetime format: %#v", dateFormats)
	}
	dateTypes := map[string]map[string]string{
		"DateTimeBehavior":       {"Value": "Edm.String"},
		"BooleanManagedProperty": {"Value": "Edm.Boolean", "CanBeChanged": "Edm.Boolean", "ManagedPropertyLogicalName": "Edm.String"},
	}
	for _, typ := range doc.Schema.ComplexTypes {
		want, ok := dateTypes[typ.Name]
		if !ok {
			continue
		}
		for _, field := range typ.Properties {
			if want[field.Name] != field.Type {
				t.Fatalf("invalid datetime complex property: %#v", field)
			}
			delete(want, field.Name)
		}
		if len(want) != 0 {
			t.Fatalf("missing datetime complex property: %#v", want)
		}
		delete(dateTypes, typ.Name)
	}
	if len(dateTypes) != 0 {
		t.Fatalf("missing datetime complex type: %#v", dateTypes)
	}
	var formatNameOK bool
	for _, typ := range doc.Schema.ComplexTypes {
		if typ.Name == "StringFormatName" {
			formatNameOK = len(typ.Properties) == 1 && typ.Properties[0].Name == "Value" && typ.Properties[0].Type == "Edm.String"
		}
	}
	if !formatNameOK {
		t.Fatal("missing StringFormatName complex type")
	}
	var correctBooleanEnum bool
	for _, enum := range doc.Schema.Enums {
		if enum.Name == "OptionSetType" {
			for _, member := range enum.Members {
				if member.Name == "Boolean" && member.Value == 3 {
					correctBooleanEnum = true
				}
			}
		}
	}
	if !correctBooleanEnum {
		t.Fatal("missing Boolean OptionSetType")
	}
	sets := map[string]string{}
	for _, entry := range doc.Schema.Container.Sets {
		sets[entry.Name] = entry.Type
	}
	if len(sets) != len(rootDoc.Value) ||
		sets[entityDefinitionsSet] != "Microsoft.Dynamics.CRM.EntityMetadata" ||
		sets[globalChoicesSet] != "Microsoft.Dynamics.CRM.OptionSetMetadataBase" ||
		sets[entity] != "Microsoft.Dynamics.CRM.account" {
		t.Fatalf("unexpected entity sets: %#v", sets)
	}
	for _, entry := range rootDoc.Value {
		if sets[entry.Name] == "" || entry.URL != entry.Name || entry.Kind != "EntitySet" {
			t.Fatalf("service advertises an inconsistent entry: %#v", entry)
		}
	}
	samples := map[string]map[string]any{
		"EntityKeyMetadata":                    entityKeyProperties(catalog.EntityKey{}, labelSelection{}),
		"EntityMetadata":                       tableProperties(catalog.Table{}, labelSelection{}),
		"AttributeMetadata":                    attributeProperties(catalog.Attribute{}, labelSelection{}, ""),
		"IntegerAttributeMetadata":             attributeProperties(catalog.Attribute{}, labelSelection{}, integerAttributeCast),
		"BigIntAttributeMetadata":              attributeProperties(catalog.Attribute{}, labelSelection{}, bigIntAttributeCast),
		"DateTimeAttributeMetadata":            attributeProperties(catalog.Attribute{}, labelSelection{}, dateTimeAttributeCast),
		"MoneyAttributeMetadata":               attributeProperties(catalog.Attribute{}, labelSelection{}, moneyAttributeCast),
		"DoubleAttributeMetadata":              attributeProperties(catalog.Attribute{}, labelSelection{}, doubleAttributeCast),
		"DecimalAttributeMetadata":             attributeProperties(catalog.Attribute{}, labelSelection{}, decimalAttributeCast),
		"BooleanAttributeMetadata":             attributeProperties(catalog.Attribute{}, labelSelection{}, booleanAttributeCast),
		"BooleanOptionSetMetadata":             booleanOptionProperties(&catalog.BooleanOptionSet{}, labelSelection{}),
		"StringAttributeMetadata":              attributeProperties(catalog.Attribute{}, labelSelection{}, stringAttributeCast),
		"MemoAttributeMetadata":                attributeProperties(catalog.Attribute{}, labelSelection{}, memoAttributeCast),
		"UniqueIdentifierAttributeMetadata":    attributeProperties(catalog.Attribute{}, labelSelection{}, guidAttributeCast),
		"PicklistAttributeMetadata":            attributeProperties(catalog.Attribute{}, labelSelection{}, picklistAttributeCast),
		"MultiSelectPicklistAttributeMetadata": attributeProperties(catalog.Attribute{}, labelSelection{}, multiSelectAttributeCast),
		"OptionSetMetadata":                    choiceProperties(&catalog.ChoiceSet{}, labelSelection{}, true),
		"LookupAttributeMetadata":              attributeProperties(catalog.Attribute{}, labelSelection{}, lookupAttributeCast),
		"RelationshipMetadataBase":             relationshipProperties(catalog.Relationship{}, ""),
		"OneToManyRelationshipMetadata":        relationshipProperties(catalog.Relationship{}, oneToManyRelationshipCast),
		"ManyToManyRelationshipMetadata":       relationshipProperties(catalog.Relationship{}, manyToManyRelationshipCast),
	}
	// Resolve inherited fields explicitly; derived casts must match the served model.
	typeProperties := map[string]map[string]bool{}
	for _, typ := range doc.Schema.Types {
		props := map[string]bool{}
		for _, field := range typ.Properties {
			props[field.Name] = true
			if typ.Name == "EntityMetadata" && field.Name == "IsOptimisticConcurrencyEnabled" && field.Type != "Edm.Boolean" {
				t.Errorf("incorrect optimistic concurrency CSDL type: %s", field.Type)
			}
			if typ.Name == "AttributeMetadata" && field.Name == "RequiredLevel" && field.Type != crmTypeNamespace+"AttributeRequiredLevelManagedProperty" {
				t.Fatalf("bad RequiredLevel property type: %s", field.Type)
			}
			if typ.Name == "LookupAttributeMetadata" && field.Name == "Targets" && field.Type != "Collection(Edm.String)" {
				t.Errorf("unexpected Targets CSDL type: %s", field.Type)
			}
		}
		if typ.Name == "BooleanAttributeMetadata" {
			if len(typ.Properties) != 1 || typ.Properties[0].Name != "DefaultValue" || typ.Properties[0].Type != "Edm.Boolean" ||
				len(typ.Navigation) != 1 || typ.Navigation[0].Name != "OptionSet" || typ.Navigation[0].Type != crmTypeNamespace+"BooleanOptionSetMetadata" {
				t.Fatalf("invalid Boolean attribute model: %#v", typ)
			}
		}
		if typ.Name == "BooleanOptionSetMetadata" {
			want := map[string]string{"FalseOption": crmTypeNamespace + "OptionMetadata", "TrueOption": crmTypeNamespace + "OptionMetadata"}
			for _, field := range typ.Properties {
				if field.Type != want[field.Name] {
					t.Fatalf("invalid Boolean option model: %#v", field)
				}
				delete(want, field.Name)
			}
			if len(want) != 0 {
				t.Fatalf("missing Boolean options: %v", want)
			}
		}
		if typ.Name == "StringAttributeMetadata" {
			want := map[string]string{"MaxLength": "Edm.Int32", "Format": crmTypeNamespace + "StringFormat", "FormatName": crmTypeNamespace + "StringFormatName"}
			for _, field := range typ.Properties {
				if field.Type != want[field.Name] {
					t.Fatalf("unexpected String metadata property: %#v", field)
				}
				delete(want, field.Name)
			}
			if len(want) != 0 {
				t.Fatalf("missing String metadata properties: %v", want)
			}
		}
		if typ.Name == "DateTimeAttributeMetadata" {
			want := map[string]string{"DateTimeBehavior": crmTypeNamespace + "DateTimeBehavior", "Format": crmTypeNamespace + "DateTimeFormat", "CanChangeDateTimeBehavior": crmTypeNamespace + "BooleanManagedProperty", "MinSupportedValue": "Edm.DateTimeOffset", "MaxSupportedValue": "Edm.DateTimeOffset"}
			for _, field := range typ.Properties {
				if want[field.Name] != field.Type {
					t.Fatalf("invalid datetime metadata: %#v", field)
				}
				delete(want, field.Name)
			}
			if len(want) != 0 {
				t.Fatalf("missing datetime metadata properties: %#v", want)
			}
		}
		if typ.Name == "IntegerAttributeMetadata" {
			want := map[string]string{"MinValue": "Edm.Int32", "MaxValue": "Edm.Int32", "Format": crmTypeNamespace + "IntegerFormat"}
			for _, field := range typ.Properties {
				if field.Type != want[field.Name] {
					t.Errorf("unexpected Integer metadata property: %#v", field)
				}
				delete(want, field.Name)
			}
			if len(want) != 0 {
				t.Errorf("missing Integer metadata properties: %#v", want)
			}
		}
		typeProperties[typ.Name] = props
	}
	modelsChecked, navChecked := 0, false
	manyNavChecked, keyNavChecked := false, false
	choiceNavChecked, globalNavChecked := false, false
	for _, typ := range doc.Schema.Types {
		if typ.Name == "EnumAttributeMetadata" && typ.Base == crmTypeNamespace+"AttributeMetadata" {
			for _, n := range typ.Navigation {
				choiceNavChecked = choiceNavChecked || (n.Name == "OptionSet" && n.Type == crmTypeNamespace+"OptionSetMetadata")
				globalNavChecked = globalNavChecked || (n.Name == "GlobalOptionSet" && n.Type == crmTypeNamespace+"OptionSetMetadata")
			}
		}
		sample, ok := samples[typ.Name]
		if !ok {
			continue
		}
		modelsChecked++
		names := map[string]bool{}
		expectedBase := crmTypeNamespace + "MetadataBase"
		if supportedAttributeCast(crmTypeNamespace + typ.Name) {
			expectedBase = crmTypeNamespace + "AttributeMetadata"
			for name := range typeProperties["AttributeMetadata"] {
				names[name] = true
			}
		}
		if typ.Name == "PicklistAttributeMetadata" || typ.Name == "MultiSelectPicklistAttributeMetadata" {
			expectedBase = crmTypeNamespace + "EnumAttributeMetadata"
		}
		if typ.Name == "OptionSetMetadata" || typ.Name == "BooleanOptionSetMetadata" {
			expectedBase = crmTypeNamespace + "OptionSetMetadataBase"
			for name := range typeProperties["OptionSetMetadataBase"] {
				names[name] = true
			}
		}
		if typ.Name == "OneToManyRelationshipMetadata" || typ.Name == "ManyToManyRelationshipMetadata" {
			expectedBase = crmTypeNamespace + "RelationshipMetadataBase"
			for name := range typeProperties["RelationshipMetadataBase"] {
				names[name] = true
			}
		}
		if typ.Base != expectedBase {
			t.Errorf("%s base type = %q, want %q", typ.Name, typ.Base, expectedBase)
		}
		names["MetadataId"] = true
		for _, field := range typ.Properties {
			names[field.Name] = true
		}
		if len(names) != len(sample) {
			t.Errorf("%s model has %d fields while JSON has %d", typ.Name, len(names), len(sample))
		}
		for name := range sample {
			if !names[name] {
				t.Errorf("%s JSON property %s is absent from CSDL", typ.Name, name)
			}
		}
		for _, property := range typ.Navigation {
			if typ.Name == "EntityMetadata" && property.Name == entityKeysSet && property.Type == "Collection(Microsoft.Dynamics.CRM.EntityKeyMetadata)" {
				keyNavChecked = true
			}
			if typ.Name == "EntityMetadata" && property.Name == manyToManySet && property.Type == "Collection("+manyToManyRelationshipCast+")" {
				manyNavChecked = true
			}
			if typ.Name == "EntityMetadata" && property.Name == "Attributes" &&
				property.Type == "Collection(Microsoft.Dynamics.CRM.AttributeMetadata)" {
				navChecked = true
			}
		}
	}
	if modelsChecked != len(samples) || !navChecked || !manyNavChecked || !keyNavChecked || !choiceNavChecked || !globalNavChecked {
		t.Fatal("CSDL does not declare the implemented navigation and all metadata types")
	}
}
