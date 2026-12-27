package api

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

var logicalKey = regexp.MustCompile("^LogicalName='([a-z][a-z0-9_]*)'$")

func metadataKey(segment, set string) (string, bool) {
	if segment == set {
		return "", true
	}
	if !strings.HasPrefix(segment, set+"(") || !strings.HasSuffix(segment, ")") {
		return "", false
	}
	key := segment[len(set)+1 : len(segment)-1]
	if guid.MatchString(key) {
		return strings.ToLower(key), true
	}
	if match := logicalKey.FindStringSubmatch(key); match != nil {
		return match[1], true
	}
	return "", false
}

type metadataLabel struct {
	LocalizedLabels    []catalog.LocalizedLabel
	UserLocalizedLabel *catalog.LocalizedLabel
}

// The requested LabelLanguages filter limits the translation list, not
// the caller's UI language, which is resolved at authentication.
type labelSelection struct {
	filter       int
	userLanguage int
}

func labelProperty(labels []catalog.LocalizedLabel, selection labelSelection) metadataLabel {
	out := metadataLabel{LocalizedLabels: make([]catalog.LocalizedLabel, 0, len(labels))}
	// An ambiguous selected language yields no preferred label; do not choose
	// an arbitrary translation. The discovery list remains intact for diagnosis.
	out.UserLocalizedLabel, _ = catalog.UserLabel(labels, selection.userLanguage)
	for _, label := range labels {
		if selection.filter == 0 || label.LanguageCode == selection.filter {
			out.LocalizedLabels = append(out.LocalizedLabels, label)
		}
	}
	return out
}

func metadataProjection(row map[string]any, selected map[string]bool) map[string]any {
	if selected != nil {
		for k := range row {
			if !selected[k] {
				delete(row, k)
			}
		}
	}
	return row
}

func tableProperties(t catalog.Table, language labelSelection) map[string]any {
	return map[string]any{"MetadataId": t.ID, "LogicalName": t.LogicalName, "SchemaName": t.SchemaName,
		"EntitySetName": t.EntitySetName, "PrimaryIdAttribute": t.PrimaryID, "PrimaryNameAttribute": t.PrimaryName, "OwnershipType": t.Ownership, "LogicalCollectionName": t.LogicalCollectionName,
		"DisplayName": labelProperty(t.DisplayName, language), "Description": labelProperty(t.Description, language),
		"IsOptimisticConcurrencyEnabled": t.OptimisticConcurrency}
}

const (
	crmTypeNamespace         = "Microsoft.Dynamics.CRM."
	memoAttributeCast        = crmTypeNamespace + "MemoAttributeMetadata"
	stringAttributeCast      = crmTypeNamespace + "StringAttributeMetadata"
	booleanAttributeCast     = crmTypeNamespace + "BooleanAttributeMetadata"
	dateTimeAttributeCast    = crmTypeNamespace + "DateTimeAttributeMetadata"
	moneyAttributeCast       = crmTypeNamespace + "MoneyAttributeMetadata"
	doubleAttributeCast      = crmTypeNamespace + "DoubleAttributeMetadata"
	decimalAttributeCast     = crmTypeNamespace + "DecimalAttributeMetadata"
	bigIntAttributeCast      = crmTypeNamespace + "BigIntAttributeMetadata"
	integerAttributeCast     = crmTypeNamespace + "IntegerAttributeMetadata"
	guidAttributeCast        = crmTypeNamespace + "UniqueIdentifierAttributeMetadata"
	lookupAttributeCast      = crmTypeNamespace + "LookupAttributeMetadata"
	picklistAttributeCast    = crmTypeNamespace + "PicklistAttributeMetadata"
	multiSelectAttributeCast = crmTypeNamespace + "MultiSelectPicklistAttributeMetadata"
)

func supportedAttributeCast(cast string) bool {
	return cast == stringAttributeCast || cast == memoAttributeCast || cast == booleanAttributeCast || cast == integerAttributeCast || cast == bigIntAttributeCast || cast == decimalAttributeCast || cast == doubleAttributeCast || cast == moneyAttributeCast || cast == dateTimeAttributeCast || cast == guidAttributeCast || cast == lookupAttributeCast || choiceAttributeCast(cast)
}

func choiceAttributeCast(cast string) bool {
	return cast == picklistAttributeCast || cast == multiSelectAttributeCast
}

func matchesAttributeCast(cast string, attribute catalog.Attribute) bool {
	attributeType := attribute.Type
	switch cast {
	case "":
		return true
	case stringAttributeCast:
		return attributeType == "String"
	case memoAttributeCast:
		return attributeType == "Memo"
	case booleanAttributeCast:
		return attributeType == "Boolean"
	case integerAttributeCast:
		return attributeType == "Integer"
	case bigIntAttributeCast:
		return attributeType == "BigInt"
	case dateTimeAttributeCast:
		return attributeType == "DateTime"
	case moneyAttributeCast:
		return attributeType == "Money"
	case doubleAttributeCast:
		return attributeType == "Double"
	case decimalAttributeCast:
		return attributeType == "Decimal"
	case guidAttributeCast:
		return attributeType == "Uniqueidentifier"
	case picklistAttributeCast:
		return attributeType == "Picklist"
	case multiSelectAttributeCast:
		return attributeType == "Virtual" && attribute.VirtualTypeName != nil && *attribute.VirtualTypeName == "MultiSelectPicklistType"
	case lookupAttributeCast:
		return attributeType == "Lookup" || attributeType == "Customer" || attributeType == "Owner"
	default:
		return false
	}
}

func attributeProperties(a catalog.Attribute, language labelSelection, cast string) map[string]any {
	row := map[string]any{"MetadataId": a.ID, "LogicalName": a.LogicalName, "SchemaName": a.SchemaName,
		"EntityLogicalName": a.EntityLogicalName, "AttributeTypeName": attributeTypeDisplayName(a), "IsPrimaryName": a.PrimaryName,
		"RequiredLevel": a.RequiredLevel, "AttributeType": a.Type, "IsPrimaryId": a.PrimaryID, "IsSecured": a.Secured, "DisplayName": labelProperty(a.DisplayName, language), "Description": labelProperty(a.Description, language)}
	switch cast {
	case stringAttributeCast, memoAttributeCast:
		row["MaxLength"] = a.StringMaxLength
		row["Format"], row["FormatName"] = stringFormatProperties(a.StringFormatName)
	case booleanAttributeCast:
		row["DefaultValue"] = a.BooleanDefault
	case dateTimeAttributeCast:
		row["DateTimeBehavior"], row["Format"] = a.DateTimeBehavior, a.DateTimeFormat
		row["MinSupportedValue"], row["MaxSupportedValue"] = a.DateTimeMinSupported, a.DateTimeMaxSupported
		row["CanChangeDateTimeBehavior"] = a.DateTimeCanChange
	case moneyAttributeCast:
		row["MinValue"], row["MaxValue"], row["Precision"] = a.MoneyMinValue, a.MoneyMaxValue, a.MoneyPrecision
		row["PrecisionSource"], row["IsBaseCurrency"] = a.MoneyPrecisionSource, a.MoneyIsBaseCurrency
	case doubleAttributeCast:
		row["MinValue"], row["MaxValue"], row["Precision"] = a.DoubleMinValue, a.DoubleMaxValue, a.DoublePrecision
	case decimalAttributeCast:
		row["MinValue"], row["MaxValue"], row["Precision"] = a.DecimalMinValue, a.DecimalMaxValue, a.DecimalPrecision
	case bigIntAttributeCast:
		row["MinValue"], row["MaxValue"] = a.BigIntMinValue, a.BigIntMaxValue
	case integerAttributeCast:
		row["MinValue"], row["MaxValue"], row["Format"] = a.IntegerMinValue, a.IntegerMaxValue, a.IntegerFormat
	case lookupAttributeCast:
		targets := a.LookupTargets
		if targets == nil {
			targets = []string{}
		}
		row["Targets"] = targets
	}
	return row
}

// Store only the modern format name, deriving the legacy compatibility
// value according to Microsoft's documented retrieval behavior.
type stringFormatName struct{ Value string }

func stringFormatProperties(name *string) (*string, *stringFormatName) {
	if name == nil {
		return nil, nil
	}
	legacy := *name
	switch legacy {
	case "Phone", "Json", "RichText":
		legacy = "Text"
	}
	return &legacy, &stringFormatName{Value: *name}
}

// Called only after normal bearer authentication and active local provisioning.
func (s *server) serveMetadata(w http.ResponseWriter, r *http.Request, path string, userLanguage int) {
	if r.Method != http.MethodGet {
		unsupported(w, http.MethodGet)
		return
	}
	parts := strings.Split(path, "/")
	key, ok := metadataKey(parts[0], entityDefinitionsSet)
	if !ok {
		problem(w, 400, "Invalid entity metadata key.")
		return
	}
	if len(parts) == 2 && key != "" {
		if parts[1] == entityKeysSet || strings.HasPrefix(parts[1], entityKeysSet+"(") {
			s.serveEntityKeys(w, r, key, parts[1], userLanguage)
			return
		}
		if name, direction := relationshipSegment(parts[1]); name != "" {
			s.serveRelationshipMetadata(w, r, key, parts[1], name, direction)
			return
		}
	}
	var attrKey, cast, optionNav string
	scope := tableCollection
	switch {
	case len(parts) == 1:
		if key != "" {
			scope = keyedTable
		}
	case (len(parts) >= 2 && len(parts) <= 4) && key != "":
		attrKey, ok = metadataKey(parts[1], "Attributes")
		if !ok {
			problem(w, 404, "Metadata resource not found.")
			return
		}
		if len(parts) >= 3 {
			cast = parts[2]
			if !supportedAttributeCast(cast) {
				problem(w, 404, "Metadata type not found.")
				return
			}
		}
		scope = attributeCollection
		if attrKey != "" {
			scope = keyedAttribute
		}
		if len(parts) == 4 {
			optionNav = parts[3]
			if attrKey == "" || !validOptionNavigation(cast, optionNav) {
				problem(w, 404, "Metadata resource not found.")
				return
			}
			scope = attributeOptionSet
		}
	default:
		problem(w, 404, "Metadata resource not found.")
		return
	}
	query, ok := parseMetadataQuery(r.URL.RawQuery, scope, cast)
	if !ok {
		problem(w, 400, "Unsupported or invalid metadata query option.")
		return
	}
	query.labels.userLanguage = userLanguage
	if s.catalog == nil {
		problem(w, 501, "Metadata catalog unavailable.")
		return
	}
	tables, err := s.catalog.Tables(r.Context(), metadataLookup(key, query.logicalName))
	if err != nil {
		operationProblem(w, err)
		return
	}
	if key != "" && len(tables) == 0 {
		problem(w, 404, "Metadata resource not found.")
		return
	}
	contextURL := "$metadata#" + entityDefinitionsSet
	if len(parts) == 1 {
		keyRows, ok := s.expandedEntityKeys(w, r, tables, query)
		if !ok {
			return
		}
		out := make([]map[string]any, 0, len(tables))
		for _, t := range tables {
			if query.optimisticConcurrency != nil && t.OptimisticConcurrency != *query.optimisticConcurrency {
				continue
			}
			row := metadataProjection(tableProperties(t, query.labels), query.selected)
			if !s.addTableExpansions(w, r, row, t.ID, query) {
				return
			}
			if keyRows != nil {
				row[entityKeysSet] = keyRows[t.ID]
			}
			out = append(out, row)
		}
		replyMetadata(w, contextURL, key != "", out)
		return
	}
	tableID := tables[0].ID
	if optionNav != "" {
		s.serveAttributeOptionSet(w, r, tableID, attrKey, query, optionNav)
		return
	}
	out, err := s.metadataAttributes(r, tableID, attrKey, query)
	if err != nil {
		operationProblem(w, err)
		return
	}
	contextURL += "(" + tableID + ")/Attributes"
	if cast != "" {
		contextURL += "/" + cast
	}
	replyMetadata(w, contextURL, attrKey != "", out)
}

func metadataLookup(key, nameFilter string) string {
	if key != "" {
		return key
	}
	return nameFilter
}

func (s *server) metadataAttributes(r *http.Request, tableID, key string, query metadataQuery) ([]map[string]any, error) {
	attrs, err := s.catalog.Attributes(r.Context(), tableID, metadataLookup(key, query.logicalName))
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(attrs))
	for _, a := range attrs {
		if !matchesAttributeCast(query.cast, a) {
			continue
		}
		if query.attributeType != "" && a.Type != query.attributeType {
			continue
		}
		if query.attributeTypeName != "" {
			name := attributeTypeDisplayName(a)
			if name == nil || name.Value != query.attributeTypeName {
				continue
			}
		}
		if query.entityLogicalName != "" && a.EntityLogicalName != query.entityLogicalName {
			continue
		}
		if query.primaryName != nil && a.PrimaryName != *query.primaryName ||
			query.primaryID != nil && a.PrimaryID != *query.primaryID ||
			query.secured != nil && a.Secured != *query.secured {
			continue
		}
		if query.requiredLevel != "" && (a.RequiredLevel == nil || a.RequiredLevel.Value != query.requiredLevel) {
			continue
		}
		if query.stringFormat != "" || query.stringFormatName != "" {
			legacy, modern := stringFormatProperties(a.StringFormatName)
			if legacy == nil || modern == nil ||
				(query.stringFormat != "" && *legacy != query.stringFormat) ||
				(query.stringFormatName != "" && modern.Value != query.stringFormatName) {
				continue
			}
		}
		if query.dateTimeBehavior != "" && (a.DateTimeBehavior == nil || a.DateTimeBehavior.Value != query.dateTimeBehavior) ||
			query.dateTimeFormat != "" && (a.DateTimeFormat == nil || *a.DateTimeFormat != query.dateTimeFormat) ||
			query.dateTimeCanChange != nil && (a.DateTimeCanChange == nil || a.DateTimeCanChange.Value != *query.dateTimeCanChange) {
			continue
		}
		if query.moneyPrecision != nil && (a.MoneyPrecision == nil || *a.MoneyPrecision != *query.moneyPrecision) ||
			query.moneyPrecisionSource != nil && (a.MoneyPrecisionSource == nil || *a.MoneyPrecisionSource != *query.moneyPrecisionSource) ||
			query.moneyIsBaseCurrency != nil && (a.MoneyIsBaseCurrency == nil || *a.MoneyIsBaseCurrency != *query.moneyIsBaseCurrency) {
			continue
		}
		if query.booleanDefault != nil && (a.BooleanDefault == nil || *query.booleanDefault != *a.BooleanDefault) {
			continue
		}
		row := metadataProjection(attributeProperties(a, query.labels, query.cast), query.selected)
		if query.booleanOptionExpand {
			options := booleanOptionProperties(a.BooleanOptions, query.labels)
			if options == nil {
				row["OptionSet"] = nil
			} else {
				row["OptionSet"] = metadataProjection(options, query.booleanOptionSelect)
			}
		}

		for name, optionsOnly := range query.choiceExpands {
			choice := choiceProperties(attributeChoice(a), query.labels, true)
			if choice != nil && optionsOnly {
				choice = metadataProjection(choice, map[string]bool{"MetadataId": true, "Options": true})
			}
			row[name] = choice
		}
		out = append(out, row)
	}
	return out, nil
}

func booleanOptionProperties(c *catalog.BooleanOptionSet, language labelSelection) map[string]any {
	if c == nil {
		return nil
	}
	type option struct {
		Value int32
		Label metadataLabel
	}
	return map[string]any{"MetadataId": c.ID, "Name": c.Name, "IsGlobal": false, "OptionSetType": "Boolean",
		"FalseOption": option{Value: 0, Label: labelProperty(c.FalseLabel, language)},
		"TrueOption":  option{Value: 1, Label: labelProperty(c.TrueLabel, language)}}
}

func choiceProperties(c *catalog.ChoiceSet, language labelSelection, concrete bool) map[string]any {
	if c == nil {
		return nil
	}
	row := map[string]any{"MetadataId": c.ID, "Name": c.Name, "IsGlobal": c.IsGlobal, "OptionSetType": "Picklist"}
	if !concrete {
		return row
	}
	type option struct {
		Value int32
		Label metadataLabel
	}
	options := make([]option, 0, len(c.Options))
	for _, o := range c.Options {
		options = append(options, option{Value: o.Value, Label: labelProperty(o.Label, language)})
	}
	row["Options"] = options
	return row
}

func replyMetadata(w http.ResponseWriter, contextURL string, keyed bool, rows []map[string]any) {
	if !keyed {
		jsonReply(w, 200, map[string]any{"@odata.context": contextURL, "value": rows})
		return
	}
	if len(rows) == 0 {
		problem(w, 404, "Metadata resource not found.")
		return
	}
	rows[0]["@odata.context"] = contextURL + "/$entity"
	jsonReply(w, 200, rows[0])
}
