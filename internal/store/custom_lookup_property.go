package store

import "regexp"

// Wire names are derived only from validated ordinary lookup logical names.
// They are not physical identifiers and never change the source field grant.
var lookupWireName = regexp.MustCompile(`^_[a-z][a-z0-9_]{0,62}_value$`)

func (c customColumn) wireName() string {
	if c.kind == "LookupValue" || c.isOwnershipProperty() {
		return "_" + c.name + "_value"
	}
	return c.name
}

// An opted-in lookup must be a single-target ordinary relationship between
// registered readable routes, with a validated UUID FK to the
// target's unsecured primary key. An arbitrary UUID column is not a lookup.
// This expression uses only the migration-owned attribute alias a; the same
// gate is used by record reads and CSDL. No caller or target-row data is read.
var lookupPropertyValidSQL = `EXISTS (
    SELECT 1 FROM catalog_one_to_many_relationships rel
    JOIN catalog_record_routes sr ON sr.table_id=a.table_id
    JOIN catalog_record_routes tr ON tr.table_id=rel.referenced_table_id
    JOIN catalog_tables st ON st.id=sr.table_id
    JOIN catalog_tables tt ON tt.id=tr.table_id
    JOIN catalog_attributes pk ON pk.table_id=tt.id AND pk.logical_name=tt.primary_id
    JOIN pg_catalog.pg_namespace ns ON ns.nspname='record_data'
    JOIN pg_catalog.pg_class src ON src.relnamespace=ns.oid AND src.relname=sr.relation_name
    JOIN pg_catalog.pg_class dst ON dst.relnamespace=ns.oid AND dst.relname=tr.relation_name
    JOIN pg_catalog.pg_attribute sa ON sa.attrelid=src.oid AND sa.attname=a.logical_name
    JOIN pg_catalog.pg_attribute da ON da.attrelid=dst.oid AND da.attname=tt.primary_id
    JOIN pg_catalog.pg_constraint fk ON fk.conrelid=src.oid AND fk.confrelid=dst.oid
    WHERE rel.referencing_attribute_id=a.id AND rel.allow_record_navigation
      AND a.attribute_type='Lookup' AND NOT a.is_primary_id
      AND a.logical_name ~ '^[a-z][a-z0-9_]{0,62}$'
      AND (
        (st.ownership='OrganizationOwned' AND NOT sr.allow_owned_read
          AND tt.ownership='OrganizationOwned' AND NOT tr.allow_owned_read
		  AND ` + nativeRecordTableSQL("sr.relation_name", "st.primary_id") + `
		  AND ` + nativeRecordTableSQL("tr.relation_name", "tt.primary_id") + `)
        OR (a.allow_owned_lookup_property_read AND rel.allow_owned_forward_read
          AND (sr.allow_owned_read OR tr.allow_owned_read)
          AND ` + lookupPropertyRouteSQL("st", "sr") + `
          AND ` + lookupPropertyRouteSQL("tt", "tr") + `)
      )
      AND pk.attribute_type='Uniqueidentifier' AND pk.is_primary_id AND NOT pk.is_secured
      AND (SELECT count(*) FROM catalog_lookup_targets l WHERE l.attribute_id=a.id)=1
      AND fk.contype='f' AND fk.convalidated AND fk.conkey=ARRAY[sa.attnum] AND fk.confkey=ARRAY[da.attnum]
      AND NOT sa.attisdropped AND NOT da.attisdropped AND sa.attgenerated=''
      AND sa.atttypid='pg_catalog.uuid'::regtype AND da.atttypid='pg_catalog.uuid'::regtype
)`

// Route validity is independent of caller grants. For an owned target the
// GUID is source field data, but its registered storage must be valid before
// advertising the property or authorizing any projected reference.
func lookupPropertyRouteSQL(table, route string) string {
	return "((" + table + ".ownership='OrganizationOwned' AND NOT " + route + ".allow_owned_read AND " + nativeRecordTableSQL(route+".relation_name", table+".primary_id") + ") OR (" +
		table + ".ownership='UserOwned' AND " + route + ".allow_owned_read AND " +
		ownedReadConfigurationSQL(route+".relation_name", table+".primary_id") + "))"
}
