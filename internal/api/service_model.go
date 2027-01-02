package api

import (
	"context"
	_ "embed"
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

// The fixed OData types and Accounts model are embedded; custom record sets
// are appended from the migration-managed read model.
//
//go:embed service_metadata.xml
var metadata string

const entityDefinitionsSet = "EntityDefinitions"
const globalChoicesSet = "GlobalOptionSetDefinitions"

func serviceEntries() []map[string]string {
	return []map[string]string{
		{"name": entity, "kind": "EntitySet", "url": entity},
		{"name": entityDefinitionsSet, "kind": "EntitySet", "url": entityDefinitionsSet},
		{"name": relationshipDefinitionsSet, "kind": "EntitySet", "url": relationshipDefinitionsSet},
		{"name": globalChoicesSet, "kind": "EntitySet", "url": globalChoicesSet},
	}
}

func (s *server) customReadSets(ctx context.Context) ([]records.ReadSet, error) {
	if catalog, ok := s.records.(records.ReadModel); ok {
		return catalog.CustomReadSets(ctx)
	}
	return nil, nil
}

type csdlRecordProperty struct {
	Name        string                   `xml:"Name,attr"`
	Type        string                   `xml:"Type,attr"`
	Nullable    string                   `xml:"Nullable,attr,omitempty"`
	Scale       string                   `xml:"Scale,attr,omitempty"`
	Annotations []csdlPropertyAnnotation `xml:"Annotation"`
}

type csdlPropertyAnnotation struct {
	Term       string `xml:"Term,attr"`
	EnumMember string `xml:"EnumMember,attr"`
}

type csdlNavigationProperty struct {
	Name       string                     `xml:"Name,attr"`
	Type       string                     `xml:"Type,attr"`
	Constraint *csdlReferentialConstraint `xml:"ReferentialConstraint,omitempty"`
}
type csdlReferentialConstraint struct {
	Property           string `xml:"Property,attr"`
	ReferencedProperty string `xml:"ReferencedProperty,attr"`
}

type csdlNavigationBinding struct {
	Path   string `xml:"Path,attr"`
	Target string `xml:"Target,attr"`
}

type csdlRecordKey struct {
	PropertyRef struct {
		Name string `xml:"Name,attr"`
	}
}

func csdlKey(name string) *csdlRecordKey {
	k := &csdlRecordKey{}
	k.PropertyRef.Name = name
	return k
}

type csdlRecordType struct {
	XMLName    xml.Name                 `xml:"EntityType"`
	Name       string                   `xml:"Name,attr"`
	BaseType   string                   `xml:"BaseType,attr,omitempty"`
	Key        *csdlRecordKey           `xml:"Key,omitempty"`
	Properties []csdlRecordProperty     `xml:"Property"`
	Navigation []csdlNavigationProperty `xml:"NavigationProperty"`
}
type csdlRecordSet struct {
	XMLName      xml.Name                `xml:"EntitySet"`
	Name         string                  `xml:"Name,attr"`
	Type         string                  `xml:"EntityType,attr"`
	Bindings     []csdlNavigationBinding `xml:"NavigationPropertyBinding"`
	Restrictions string                  `xml:",innerxml"`
}

const readRestrictions = `<Annotation Term="Capabilities.ReadRestrictions"><Record>
<PropertyValue Property="Readable" Bool="true"/>
<PropertyValue Property="ReadByKeyRestrictions"><Record><PropertyValue Property="Readable" Bool="true"/></Record></PropertyValue>
</Record></Annotation>`

func insertRestriction(insertable bool) string {
	return fmt.Sprintf(`<Annotation Term="Capabilities.InsertRestrictions"><Record><PropertyValue Property="Insertable" Bool="%t"/></Record></Annotation>`, insertable)
}

func updateRestriction(updatable bool) string {
	return fmt.Sprintf(`<Annotation Term="Capabilities.UpdateRestrictions"><Record><PropertyValue Property="Updatable" Bool="%t"/></Record></Annotation>`, updatable)
}

func deleteRestriction(deletable bool) string {
	if deletable {
		return `<Annotation Term="Capabilities.DeleteRestrictions"><Record><PropertyValue Property="Deletable" Bool="true"/></Record></Annotation>`
	}
	return `<Annotation Term="Capabilities.DeleteRestrictions"><Record><PropertyValue Property="Deletable" Bool="false"/></Record></Annotation>`
}

func serviceCSDL(sets []records.ReadSet) (string, error) {
	var types, entitySets strings.Builder
	typeEncoder, setEncoder := xml.NewEncoder(&types), xml.NewEncoder(&entitySets)
	// The inherited identity type is emitted once, not as a new entity set.
	for _, set := range sets {
		if set.InheritedPrincipalKey {
			base := csdlRecordType{Name: "principal", BaseType: crmTypeNamespace + "crmbaseentity", Key: csdlKey("ownerid"),
				Properties: []csdlRecordProperty{{Name: "ownerid", Type: "Edm.Guid", Nullable: "false",
					Annotations: []csdlPropertyAnnotation{{Term: "Org.OData.Core.V1.Permissions", EnumMember: "Org.OData.Core.V1.Permission/Read"}}}}}
			if err := typeEncoder.Encode(base); err != nil {
				return "", err
			}
			break
		}
	}
	for _, set := range sets {
		if set.LogicalName == "crmbaseentity" {
			return "", fmt.Errorf("record model collides with abstract platform type")
		}
		typ := csdlRecordType{Name: set.LogicalName, BaseType: crmTypeNamespace + "crmbaseentity", Key: csdlKey(set.PrimaryKey)}
		if set.InheritedPrincipalKey {
			typ.BaseType = crmTypeNamespace + "principal"
			typ.Key = nil
		}
		for _, prop := range set.Properties {
			if set.InheritedPrincipalKey && prop.Name == "ownerid" {
				continue
			}
			d := csdlRecordProperty{Name: prop.Name}
			switch prop.Kind {
			case "String", "Memo", "MultiSelect":
				d.Type = "Edm.String"
			case "Uniqueidentifier", "LookupValue", "OwnershipValue":
				d.Type = "Edm.Guid"
			case "Boolean":
				d.Type = "Edm.Boolean"
			case "DateOnly":
				d.Type = "Edm.Date"
			case "UserLocal", "TimeZoneIndependent":
				d.Type = "Edm.DateTimeOffset"
			case "Double":
				d.Type = "Edm.Double"
			case "Decimal":
				d.Type = "Edm.Decimal"
				d.Scale = "variable"
			case "BigInt":
				d.Type = "Edm.Int64"
			case "Integer", "Picklist":
				d.Type = "Edm.Int32"
			default:
				return "", fmt.Errorf("unsupported record model property kind")
			}
			if prop.ReadOnly && (prop.Kind == "LookupValue" || prop.Kind == "OwnershipValue" || prop.Kind == "Boolean" || prop.Kind == "Integer" || prop.Kind == "Picklist" || prop.Kind == "MultiSelect" || prop.Kind == "Memo" || prop.Kind == "BigInt" || prop.Kind == "Decimal" || prop.Kind == "Double" || prop.Kind == "DateOnly" || prop.Kind == "UserLocal" || prop.Kind == "TimeZoneIndependent") {
				d.Annotations = []csdlPropertyAnnotation{{Term: "Org.OData.Core.V1.Permissions", EnumMember: "Org.OData.Core.V1.Permission/Read"}}
			}
			if prop.Name == set.PrimaryKey {
				d.Nullable = "false"
			}
			typ.Properties = append(typ.Properties, d)
		}
		bindingSet := csdlRecordSet{Name: set.EntitySet, Type: crmTypeNamespace + set.LogicalName,
			Restrictions: readRestrictions + insertRestriction(set.Insertable) + updateRestriction(set.Updatable) + deleteRestriction(set.Deletable)}
		for _, nav := range set.Navigation {
			targetType := crmTypeNamespace + nav.TargetLogicalName
			if nav.Collection {
				targetType = "Collection(" + targetType + ")"
			}
			entry := csdlNavigationProperty{Name: nav.Name, Type: targetType}
			if nav.LookupProperty != "" {
				entry.Constraint = &csdlReferentialConstraint{Property: nav.LookupProperty, ReferencedProperty: nav.TargetPrimaryKey}
			}
			typ.Navigation = append(typ.Navigation, entry)
			// A polymorphic navigation can resolve to multiple entity sets.
			// CSDL 4.0 permits omitting the binding in that case.
			if nav.TargetSet != "" {
				bindingSet.Bindings = append(bindingSet.Bindings, csdlNavigationBinding{Path: nav.Name, Target: nav.TargetSet})
			}
		}
		if err := typeEncoder.Encode(typ); err != nil {
			return "", err
		}
		if set.IdentityDirectory && set.EntitySet == "systemusers" && set.LogicalName == "systemuser" {
			// Emit the bound function only when its actual fixed directory
			// binding type is present in this model.
			if err := typeEncoder.Flush(); err != nil {
				return "", err
			}
			types.WriteString(`<Function Name="RetrievePrincipalAccess" IsBound="true">
  <Parameter Name="entity" Type="Microsoft.Dynamics.CRM.systemuser" Nullable="false"/>
  <Parameter Name="Target" Type="Microsoft.Dynamics.CRM.crmbaseentity" Nullable="false"/>
  <ReturnType Type="Microsoft.Dynamics.CRM.RetrievePrincipalAccessResponse" Nullable="false"/>
</Function>`)
		}
		if err := setEncoder.Encode(bindingSet); err != nil {
			return "", err
		}
	}
	// Dataverse declares UpdateMultiple once on the collection of
	// crmbaseentity; the action's actual table availability remains a
	// separate capability, enforced by the migration catalog.
	for _, set := range sets {
		if set.UpdateMultiple {
			if err := typeEncoder.Flush(); err != nil {
				return "", err
			}
			types.WriteString(`<Action Name="UpdateMultiple" IsBound="true">
  <Parameter Name="entityset" Type="Collection(Microsoft.Dynamics.CRM.crmbaseentity)" Nullable="false"/>
  <Parameter Name="Targets" Type="Collection(Microsoft.Dynamics.CRM.crmbaseentity)" Nullable="false"/>
</Action>`)
			break
		}
	}
	for _, set := range sets {
		if set.CreateMultiple {
			if err := typeEncoder.Flush(); err != nil {
				return "", err
			}
			types.WriteString(`<ComplexType Name="CreateMultipleResponse"><Property Name="Ids" Type="Collection(Edm.Guid)" Nullable="false"/></ComplexType>
<Action Name="CreateMultiple" IsBound="true">
 <Parameter Name="entityset" Type="Collection(Microsoft.Dynamics.CRM.crmbaseentity)" Nullable="false"/>
 <Parameter Name="Targets" Type="Collection(Microsoft.Dynamics.CRM.crmbaseentity)" Nullable="false"/>
 <ReturnType Type="Microsoft.Dynamics.CRM.CreateMultipleResponse" Nullable="false"/>
</Action>`)
			break
		}
	}
	for _, set := range sets {
		if set.CreateMultiple && set.UpdateMultiple {
			if err := typeEncoder.Flush(); err != nil {
				return "", err
			}
			types.WriteString(`<Action Name="UpsertMultiple" IsBound="true">
 <Parameter Name="entityset" Type="Collection(Microsoft.Dynamics.CRM.crmbaseentity)" Nullable="false"/>
 <Parameter Name="Targets" Type="Collection(Microsoft.Dynamics.CRM.crmbaseentity)" Nullable="false"/>
</Action>`)
			break
		}
	}
	out := strings.Replace(metadata, "<!-- custom record types -->", types.String(), 1)
	return strings.Replace(out, "<!-- custom record sets -->", entitySets.String(), 1), nil
}
