package api

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

var (
	attributeTypeNameFilter    = regexp.MustCompile(`^AttributeTypeName/Value +eq +'([A-Za-z]+)'$`)
	attributeEntityFilter      = regexp.MustCompile(`^EntityLogicalName +eq +'([a-z][a-z0-9_]*)'$`)
	attributeFlagFilter        = regexp.MustCompile(`^(IsPrimaryName|IsPrimaryId|IsSecured) +eq +(true|false)$`)
	dateTimeBehaviorFilter     = regexp.MustCompile(`^DateTimeBehavior/Value +eq +'(UserLocal|DateOnly|TimeZoneIndependent)'$`)
	dateTimeFormatFilter       = regexp.MustCompile(`^Format +eq +Microsoft\.Dynamics\.CRM\.DateTimeFormat'(DateOnly|DateAndTime)'$`)
	dateTimeCanChangeFilter    = regexp.MustCompile(`^CanChangeDateTimeBehavior/Value +eq +(true|false)$`)
	moneyPrecisionFilter       = regexp.MustCompile(`^Precision +eq +([0-4])$`)
	moneyPrecisionSourceFilter = regexp.MustCompile(`^PrecisionSource +eq +([0-2])$`)
	moneyBaseCurrencyFilter    = regexp.MustCompile(`^IsBaseCurrency +eq +(true|false)$`)
	booleanDefaultFilter       = regexp.MustCompile(`^DefaultValue +eq +(true|false)$`)
	stringFormatFilter         = regexp.MustCompile(`^Format +eq +Microsoft\.Dynamics\.CRM\.StringFormat'(Email|Text|TextArea|Url|TickerSymbol|PhoneticGuide|VersionNumber|Phone|Json|RichText)'$`)
	stringFormatNameFilter     = regexp.MustCompile(`^FormatName/Value +eq +'(Text|Email|TextArea|Url|TickerSymbol|VersionNumber|Phone|Json|RichText)'$`)

	requiredLevelFilter         = regexp.MustCompile(`^RequiredLevel/Value +eq +Microsoft\.Dynamics\.CRM\.AttributeRequiredLevel'(None|SystemRequired|ApplicationRequired|Recommended)'$`)
	optimisticConcurrencyFilter = regexp.MustCompile("^IsOptimisticConcurrencyEnabled +eq +(true|false)$")
	logicalNameFilter           = regexp.MustCompile("^LogicalName +eq +'([a-z][a-z0-9_]*)'$")
	attributeTypeFilter         = regexp.MustCompile(`^AttributeType +eq +Microsoft\.Dynamics\.CRM\.AttributeTypeCode'([A-Za-z]+)'$`)
)

type metadataScope uint8

const (
	tableCollection metadataScope = iota
	keyedTable
	attributeCollection
	keyedAttribute
	expandedAttributes
	globalChoices
	relationshipCollection
	keyedRelationship
	entityKeyCollection
	keyedEntityKey
	attributeOptionSet
)

type metadataQuery struct {
	selected                                 map[string]bool
	cast                                     string
	labels                                   labelSelection
	logicalName                              string
	schemaName                               string
	relationshipEntity1, relationshipEntity2 string
	attributeType                            string
	attributeTypeName                        string
	entityLogicalName                        string
	primaryName, primaryID, secured          *bool
	requiredLevel                            string
	stringFormat                             string
	stringFormatName                         string
	dateTimeBehavior                         string
	dateTimeFormat                           string
	dateTimeCanChange                        *bool
	moneyPrecision, moneyPrecisionSource     *int32
	moneyIsBaseCurrency                      *bool
	optimisticConcurrency                    *bool
	tableExpands                             []tableExpand
	booleanDefault                           *bool
	booleanOptionExpand                      bool
	booleanOptionSelect                      map[string]bool
	choiceExpands                            map[string]bool // true requests only Options and the key
}

// Decode only the outer query string. The inner Attribute options have already
// been decoded and use OData's semicolon delimiter, not form encoding.
func parseMetadataQuery(raw string, scope metadataScope, cast string) (metadataQuery, bool) {
	return parseMetadataOptions(raw, "&", scope, true, cast)
}

func parseMetadataOptions(raw, delimiter string, scope metadataScope, decode bool, cast string) (metadataQuery, bool) {
	out := metadataQuery{cast: cast}
	if raw == "" {
		return out, true
	}
	isRelationship := scope == relationshipCollection || scope == keyedRelationship
	isEntityKey := scope == entityKeyCollection || scope == keyedEntityKey
	isAttribute := scope == attributeCollection || scope == keyedAttribute || scope == expandedAttributes
	sample := tableProperties(catalog.Table{}, labelSelection{})
	if isRelationship {
		sample = relationshipProperties(catalog.Relationship{}, cast)
	} else if isEntityKey {
		sample = entityKeyProperties(catalog.EntityKey{}, labelSelection{})
	} else if isAttribute {
		sample = attributeProperties(catalog.Attribute{}, labelSelection{}, cast)
	} else if scope == attributeOptionSet {
		if cast == booleanAttributeCast {
			sample = booleanOptionProperties(&catalog.BooleanOptionSet{}, labelSelection{})
		} else {
			sample = choiceProperties(&catalog.ChoiceSet{}, labelSelection{}, true)
		}
	} else if scope == globalChoices {
		sample = choiceProperties(&catalog.ChoiceSet{}, labelSelection{}, cast != "")
	}
	seen := map[string]bool{}
	for _, option := range strings.Split(raw, delimiter) {
		key, value, ok := strings.Cut(option, "=")
		if !ok {
			return metadataQuery{}, false
		}
		if decode {
			var err error
			key, err = url.QueryUnescape(key)
			if err != nil {
				return metadataQuery{}, false
			}
			value, err = url.QueryUnescape(value)
			if err != nil {
				return metadataQuery{}, false
			}
		}
		if seen[key] {
			return metadataQuery{}, false
		}
		seen[key] = true
		switch key {
		case "$select":
			out.selected = map[string]bool{}
			for _, k := range strings.Split(value, ",") {
				k = strings.TrimSpace(k)
				if _, exists := sample[k]; !exists || out.selected[k] {
					return metadataQuery{}, false
				}
				out.selected[k] = true
			}
			out.selected["MetadataId"] = true
		case "LabelLanguages":
			n, err := strconv.Atoi(value)
			if isRelationship || !decode || err != nil || n < 1000 || n > 99999 || strconv.Itoa(n) != value {
				return metadataQuery{}, false
			}
			out.labels.filter = n
		case "$filter":
			if isRelationship {
				if scope != relationshipCollection {
					return metadataQuery{}, false
				}
				if m := schemaNameFilter.FindStringSubmatch(value); m != nil {
					out.schemaName = m[1]
				} else if m := relationshipEntityFilter.FindStringSubmatch(value); cast == oneToManyRelationshipCast && m != nil {
					if m[1] == "ReferencedEntity" {
						out.relationshipEntity1 = m[2]
					} else {
						out.relationshipEntity2 = m[2]
					}
				} else if m := manyRelationshipEntityFilter.FindStringSubmatch(value); cast == manyToManyRelationshipCast && m != nil {
					if m[1] == "Entity1LogicalName" {
						out.relationshipEntity1 = m[2]
					} else {
						out.relationshipEntity2 = m[2]
					}
				} else {
					return metadataQuery{}, false
				}
				continue
			}
			if scope == keyedTable || scope == keyedAttribute || scope == globalChoices || scope == keyedEntityKey || scope == attributeOptionSet {
				return metadataQuery{}, false
			}
			if m := schemaNameFilter.FindStringSubmatch(value); isEntityKey && m != nil {
				out.schemaName = m[1]
			} else if m := logicalNameFilter.FindStringSubmatch(value); m != nil {
				out.logicalName = m[1]
			} else if m := attributeTypeFilter.FindStringSubmatch(value); isAttribute && m != nil && knownAttributeType(m[1]) {
				out.attributeType = m[1]
			} else if m := attributeTypeNameFilter.FindStringSubmatch(value); isAttribute && m != nil && knownAttributeTypeName(m[1]) {
				out.attributeTypeName = m[1]
			} else if m := attributeEntityFilter.FindStringSubmatch(value); isAttribute && m != nil {
				out.entityLogicalName = m[1]
			} else if m := attributeFlagFilter.FindStringSubmatch(value); isAttribute && m != nil {
				flag := m[2] == "true"
				switch m[1] {
				case "IsPrimaryName":
					out.primaryName = &flag
				case "IsPrimaryId":
					out.primaryID = &flag
				case "IsSecured":
					out.secured = &flag
				}
			} else if m := stringFormatFilter.FindStringSubmatch(value); isAttribute && (cast == stringAttributeCast || cast == memoAttributeCast) && m != nil {
				out.stringFormat = m[1]
			} else if m := stringFormatNameFilter.FindStringSubmatch(value); isAttribute && (cast == stringAttributeCast || cast == memoAttributeCast) && m != nil {
				out.stringFormatName = m[1]
			} else if m := dateTimeBehaviorFilter.FindStringSubmatch(value); isAttribute && cast == dateTimeAttributeCast && m != nil {
				out.dateTimeBehavior = m[1]
			} else if m := dateTimeFormatFilter.FindStringSubmatch(value); isAttribute && cast == dateTimeAttributeCast && m != nil {
				out.dateTimeFormat = m[1]
			} else if m := dateTimeCanChangeFilter.FindStringSubmatch(value); isAttribute && cast == dateTimeAttributeCast && m != nil {
				flag := m[1] == "true"
				out.dateTimeCanChange = &flag
			} else if m := moneyPrecisionFilter.FindStringSubmatch(value); isAttribute && cast == moneyAttributeCast && m != nil {
				n, _ := strconv.Atoi(m[1])
				precision := int32(n)
				out.moneyPrecision = &precision
			} else if m := moneyPrecisionSourceFilter.FindStringSubmatch(value); isAttribute && cast == moneyAttributeCast && m != nil {
				n, _ := strconv.Atoi(m[1])
				source := int32(n)
				out.moneyPrecisionSource = &source
			} else if m := moneyBaseCurrencyFilter.FindStringSubmatch(value); isAttribute && cast == moneyAttributeCast && m != nil {
				flag := m[1] == "true"
				out.moneyIsBaseCurrency = &flag
			} else if m := booleanDefaultFilter.FindStringSubmatch(value); isAttribute && cast == booleanAttributeCast && m != nil {
				enabled := m[1] == "true"
				out.booleanDefault = &enabled
			} else if m := requiredLevelFilter.FindStringSubmatch(value); isAttribute && m != nil {
				out.requiredLevel = m[1]
			} else if m := optimisticConcurrencyFilter.FindStringSubmatch(value); scope == tableCollection && m != nil {
				enabled := m[1] == "true"
				out.optimisticConcurrency = &enabled
			} else {
				return metadataQuery{}, false
			}
		case "$expand":
			if isAttribute && cast == booleanAttributeCast {
				out.booleanOptionSelect, ok = parseBooleanOptionExpand(value)
				if !ok {
					return metadataQuery{}, false
				}
				out.booleanOptionExpand = true
				continue
			}
			if isAttribute && cast == picklistAttributeCast {
				out.choiceExpands, ok = parseChoiceExpands(value)
				if !ok {
					return metadataQuery{}, false
				}
				continue
			}
			if scope != keyedTable && scope != tableCollection {
				return metadataQuery{}, false
			}
			out.tableExpands, ok = parseTableExpands(value)
			if !ok {
				return metadataQuery{}, false
			}
			if scope == tableCollection && (len(out.tableExpands) != 1 || out.tableExpands[0].name != entityKeysSet) {
				return metadataQuery{}, false
			}
		default:
			return metadataQuery{}, false
		}
	}
	return out, true
}

func parseChoiceExpands(value string) (map[string]bool, bool) {
	out := map[string]bool{}
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		name := strings.TrimSuffix(item, "($select=Options)")
		if name != "OptionSet" && name != "GlobalOptionSet" {
			return nil, false
		}
		if _, duplicate := out[name]; duplicate {
			return nil, false
		}
		out[name] = name != item
	}
	return out, true
}

// Boolean metadata exposes a local two-option set; global option sets
// and arbitrary nested navigation queries are not implemented.
func parseBooleanOptionExpand(value string) (map[string]bool, bool) {
	value = strings.TrimSpace(value)
	if value == "OptionSet" {
		return nil, true
	}
	inner, ok := strings.CutPrefix(value, "OptionSet($select=")
	if !ok {
		return nil, false
	}
	inner, ok = strings.CutSuffix(inner, ")")
	if !ok {
		return nil, false
	}
	sample := booleanOptionProperties(&catalog.BooleanOptionSet{}, labelSelection{})
	selected := map[string]bool{}
	for _, part := range strings.Split(inner, ",") {
		field := strings.TrimSpace(part)
		if _, exists := sample[field]; !exists || selected[field] {
			return nil, false
		}
		selected[field] = true
	}
	selected["MetadataId"] = true
	return selected, true
}
