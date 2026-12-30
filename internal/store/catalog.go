package store

import (
	"context"
	"fmt"
	"github.com/Ballzer0/LocalDataverse/internal/decimal"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

var _ catalog.Reader = (*Store)(nil)

func (s *Store) Tables(ctx context.Context, key string) ([]catalog.Table, error) {
	// This is a capability, not an access grant. Derive it from the
	// migration-owned route and the same physical check used on record IO.
	// Invalid/missing configuration is not advertised; unrelated metadata
	// remains available, while attempts to use the broken route fail closed.
	rows, err := s.pool.Query(ctx, `SELECT tbl.id::text,tbl.logical_name,tbl.schema_name,tbl.entity_set_name,tbl.primary_id,tbl.primary_name,tbl.ownership,tbl.logical_collection_name,tbl.display_name,tbl.description,
		CASE WHEN ((route.emit_version AND tbl.ownership='OrganizationOwned') OR (route.allow_owned_version AND tbl.ownership='UserOwned' AND route.allow_owned_read AND route.allow_owned_lifecycle))
			AND tbl.entity_set_name<>'accounts'
			AND tbl.entity_set_name ~ '^[a-z][a-z0-9_]{0,62}$'
			AND tbl.logical_name ~ '^[a-z][a-z0-9_]{0,62}$'
			AND tbl.primary_id ~ '^[a-z][a-z0-9_]{0,62}$'
			AND EXISTS (SELECT 1 FROM catalog_attributes pk WHERE pk.table_id=tbl.id
				AND pk.logical_name=tbl.primary_id AND pk.attribute_type='Uniqueidentifier'
				AND pk.is_primary_id AND NOT pk.is_secured)
		THEN CASE WHEN route.allow_owned_version THEN `+ownedReadConfigurationSQL("route.relation_name", "tbl.primary_id")+` ELSE `+nativeRecordTableSQL("route.relation_name", "tbl.primary_id")+` AND `+versionConfigurationSQL("route.relation_name")+` END ELSE false END
		FROM catalog_tables tbl LEFT JOIN catalog_record_routes route ON route.table_id=tbl.id
		WHERE $1='' OR tbl.logical_name=$1 OR tbl.id::text=$1 ORDER BY tbl.logical_name`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]catalog.Table, 0)
	for rows.Next() {
		var t catalog.Table
		if err := rows.Scan(&t.ID, &t.LogicalName, &t.SchemaName, &t.EntitySetName, &t.PrimaryID, &t.PrimaryName, &t.Ownership, &t.LogicalCollectionName, &t.DisplayName, &t.Description, &t.OptimisticConcurrency); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) Attributes(ctx context.Context, tableID, key string) ([]catalog.Attribute, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id::text,a.logical_name,a.schema_name,a.attribute_type,t.logical_name,a.logical_name=t.primary_name,a.virtual_attribute_type_name,a.is_primary_id,a.is_secured,a.display_name,a.description,a.string_max_length,a.string_format_name,a.integer_min_value,a.integer_max_value,a.bigint_min_value,a.bigint_max_value,a.decimal_min_value::text,a.decimal_max_value::text,a.decimal_precision,a.double_min_value,a.double_max_value,a.double_precision,a.money_min_value,a.money_max_value,a.money_precision,a.money_precision_source,a.money_is_base_currency,a.integer_format,a.boolean_default_value,
            CASE WHEN a.datetime_behavior IS NOT NULL THEN jsonb_build_object('Value',a.datetime_behavior) END,
            a.datetime_format,a.datetime_min_supported_value,a.datetime_max_supported_value,
            CASE WHEN a.datetime_can_change_value IS NOT NULL THEN jsonb_build_object(
                'Value',a.datetime_can_change_value,'CanBeChanged',a.datetime_can_change_can_be_changed,
                'ManagedPropertyLogicalName',a.datetime_can_change_managed_property_name) END,
            (SELECT jsonb_build_object('ID',b.id,'Name',b.name,'FalseLabel',b.false_label,'TrueLabel',b.true_label)
                FROM catalog_boolean_options b WHERE b.attribute_id=a.id),
            CASE WHEN a.required_level IS NOT NULL THEN jsonb_build_object(
                'Value',a.required_level,'CanBeChanged',a.required_level_can_be_changed,
                'ManagedPropertyLogicalName',a.required_level_managed_property_name) END,
			ARRAY(SELECT t.logical_name FROM catalog_lookup_targets l JOIN catalog_tables t ON t.id=l.target_table_id
				WHERE l.attribute_id=a.id ORDER BY t.logical_name COLLATE "C"),
			(SELECT `+choiceJSON+` FROM catalog_choices c WHERE c.attribute_id=a.id),
			(SELECT `+choiceJSON+` FROM catalog_choices c WHERE c.id=a.global_choice_id)
		FROM catalog_attributes a JOIN catalog_tables t ON t.id=a.table_id WHERE a.table_id=$1::uuid AND ($2='' OR a.logical_name=$2 OR a.id::text=$2) ORDER BY a.logical_name`, tableID, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]catalog.Attribute, 0)
	for rows.Next() {
		var a catalog.Attribute
		var decMin, decMax *string
		if err := rows.Scan(&a.ID, &a.LogicalName, &a.SchemaName, &a.Type, &a.EntityLogicalName, &a.PrimaryName, &a.VirtualTypeName, &a.PrimaryID, &a.Secured, &a.DisplayName, &a.Description, &a.StringMaxLength, &a.StringFormatName, &a.IntegerMinValue, &a.IntegerMaxValue, &a.BigIntMinValue, &a.BigIntMaxValue, &decMin, &decMax, &a.DecimalPrecision, &a.DoubleMinValue, &a.DoubleMaxValue, &a.DoublePrecision, &a.MoneyMinValue, &a.MoneyMaxValue, &a.MoneyPrecision, &a.MoneyPrecisionSource, &a.MoneyIsBaseCurrency, &a.IntegerFormat, &a.BooleanDefault, &a.DateTimeBehavior, &a.DateTimeFormat, &a.DateTimeMinSupported, &a.DateTimeMaxSupported, &a.DateTimeCanChange, &a.BooleanOptions, &a.RequiredLevel, &a.LookupTargets, &a.LocalChoice, &a.GlobalChoice); err != nil {
			return nil, err
		}
		var err error
		a.DecimalMinValue, err = nullableDecimal(decMin)
		if err != nil {
			return nil, err
		}
		a.DecimalMaxValue, err = nullableDecimal(decMax)
		if err != nil {
			return nil, err
		}
		if a.DateTimeMinSupported != nil {
			utc := a.DateTimeMinSupported.UTC()
			a.DateTimeMinSupported = &utc
		}
		if a.DateTimeMaxSupported != nil {
			utc := a.DateTimeMaxSupported.UTC()
			a.DateTimeMaxSupported = &utc
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const choiceJSON = `jsonb_build_object('ID',c.id,'Name',c.name,'IsGlobal',c.is_global,'Options',
	COALESCE((SELECT jsonb_agg(jsonb_build_object('Value',o.value,'Label',o.label) ORDER BY o.position)
		FROM catalog_choice_options o WHERE o.choice_id=c.id),'[]'::jsonb))`

func (s *Store) GlobalChoices(ctx context.Context, key string) ([]catalog.ChoiceSet, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+choiceJSON+` FROM catalog_choices c
		WHERE c.is_global AND ($1='' OR c.name=$1 OR c.id::text=$1) ORDER BY c.name COLLATE "C"`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]catalog.ChoiceSet, 0)
	for rows.Next() {
		var choice catalog.ChoiceSet
		if err := rows.Scan(&choice); err != nil {
			return nil, err
		}
		out = append(out, choice)
	}
	return out, rows.Err()
}

func nullableDecimal(raw *string) (*decimal.Value, error) {
	if raw == nil {
		return nil, nil
	}
	v, ok := decimal.Parse(*raw)
	if !ok || !v.FitsDataverse() {
		return nil, fmt.Errorf("invalid Decimal metadata bound")
	}
	return &v, nil
}
