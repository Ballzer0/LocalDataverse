package store

import (
	"regexp"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5"
)

// These properties are a projection of authoritative private ownership
// facts, not a caller-defined column mapping or an ordinary FK reference.
// Only a tracked route requiring registered team identities can expose
// them. The catalog targets must describe the exact platform identities.
const ownershipPropertyKind = "OwnershipValue"

const ownershipPropertyValidSQL = `EXISTS(
    SELECT 1 FROM catalog_record_routes r JOIN catalog_tables source ON source.id=r.table_id
    WHERE r.table_id=a.table_id AND source.ownership='UserOwned' AND r.allow_owned_read
      AND r.allow_owned_lifecycle AND r.require_registered_teams
      AND NOT a.is_primary_id AND NOT a.allow_custom_create AND NOT a.allow_custom_update
      AND NOT a.allow_lookup_property_read
      AND ((a.logical_name='ownerid' AND a.attribute_type='Owner') OR
           (a.logical_name IN ('owninguser','owningteam','owningbusinessunit') AND a.attribute_type='Lookup'))
      AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_class c
          JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
          JOIN pg_catalog.pg_attribute pa ON pa.attrelid=c.oid
          WHERE n.nspname='record_data' AND c.relname=r.relation_name AND pa.attname=a.logical_name
            AND pa.attnum>0 AND NOT pa.attisdropped)
      AND (ARRAY(SELECT t.logical_name FROM catalog_lookup_targets l JOIN catalog_tables t ON t.id=l.target_table_id
          WHERE l.attribute_id=a.id ORDER BY t.logical_name COLLATE "C")) =
          CASE a.logical_name WHEN 'ownerid' THEN ARRAY['systemuser','team']
            WHEN 'owninguser' THEN ARRAY['systemuser'] WHEN 'owningteam' THEN ARRAY['team']
            WHEN 'owningbusinessunit' THEN ARRAY['businessunit'] END
      AND NOT EXISTS(SELECT 1 FROM catalog_lookup_targets l JOIN catalog_tables t ON t.id=l.target_table_id
          WHERE l.attribute_id=a.id AND (t.logical_name,t.entity_set_name,t.primary_id) NOT IN
          (('systemuser','systemusers','systemuserid'),('team','teams','teamid'),('businessunit','businessunits','businessunitid')))
)`

var ownershipPropertyName = regexp.MustCompile(`^(ownerid|owninguser|owningteam|owningbusinessunit)$`)

func (c customColumn) isOwnershipProperty() bool {
	return c.kind == ownershipPropertyKind && ownershipPropertyName.MatchString(c.name)
}

// Native expression for projections and comparisons. No request value
// determines the physical ownership column or expression.
func (c customColumn) valueSQL() string {
	if c.kind != ownershipPropertyKind {
		return pgx.Identifier{c.name}.Sanitize()
	}
	user := pgx.Identifier{customRecordSource, "_ldv_owner_id"}.Sanitize()
	team := pgx.Identifier{customRecordSource, "_ldv_owner_team"}.Sanitize()
	switch c.name {
	case "ownerid":
		return "COALESCE(" + user + "," + team + ")"
	case "owninguser":
		return user
	case "owningteam":
		return team
	case "owningbusinessunit":
		return pgx.Identifier{customRecordSource, "_ldv_business_unit"}.Sanitize()
	default:
		// An impossible catalog kind/name pair cannot infer a column.
		return "NULL::uuid"
	}
}

func projectedOwnerDiscriminator(projected []customColumn, options records.AnnotationOptions) bool {
	if !options.LookupLogicalName && !options.Formatted {
		return false
	}
	for _, c := range projected {
		if c.isOwnershipProperty() && c.name == "ownerid" {
			return true
		}
	}
	return false
}

// Logical type is source lookup identity metadata, not a name or a
// navigation lookup. Only non-null authorized projected ownership values
// receive it. Display names and directory navigation have separate gates.
func addOwnershipLookupIdentities(row *records.Record, projected []customColumn, ownerType string) {
	for _, c := range projected {
		if !c.isOwnershipProperty() || row.Values[c.wireName()].IsNull() {
			continue
		}
		var logical string
		switch c.name {
		case "ownerid":
			logical = ownerType
		case "owninguser":
			logical = "systemuser"
		case "owningteam":
			logical = "team"
		case "owningbusinessunit":
			logical = "businessunit"
		}
		if logical != "" {
			if row.LookupIdentities == nil {
				row.LookupIdentities = make(map[string]records.LookupIdentity)
			}
			row.LookupIdentities[c.wireName()] = records.LookupIdentity{LogicalName: logical}
		}
	}
}
