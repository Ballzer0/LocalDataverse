package api

import (
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

// AttributeTypeCode is legacy discovery metadata. These names identify
// definitions, not supported record types or the caller's privileges.
var attributeTypeCodes = [...]string{
	"Boolean", "Customer", "DateTime", "Decimal", "Double", "Integer",
	"Lookup", "Memo", "Money", "Owner", "PartyList", "Picklist",
	"State", "Status", "String", "Uniqueidentifier", "CalendarRules",
	"Virtual", "BigInt", "ManagedProperty", "EntityName",
}

func knownAttributeType(kind string) bool {
	for _, candidate := range attributeTypeCodes {
		if candidate == kind {
			return true
		}
	}
	return false
}

func knownAttributeTypeName(name string) bool {
	return name == "ImageType" || name == "MultiSelectPicklistType" ||
		(strings.HasSuffix(name, "Type") && knownAttributeType(strings.TrimSuffix(name, "Type")))
}

type attributeTypeName struct{ Value string }

func attributeTypeDisplayName(a catalog.Attribute) *attributeTypeName {
	if !knownAttributeType(a.Type) {
		return nil
	}
	if a.Type == "Virtual" {
		// Legacy Virtual cannot distinguish images, multi-select or actual
		// virtual fields. Do not invent the missing modern type name.
		if a.VirtualTypeName == nil {
			return nil
		}
		return &attributeTypeName{Value: *a.VirtualTypeName}
	}
	return &attributeTypeName{Value: a.Type + "Type"}
}
