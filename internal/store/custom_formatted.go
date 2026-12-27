package store

import (
	"context"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5"
)

type choiceLabelKey struct {
	name  string
	value int32
}

func formatChoiceKey(column customColumn, value records.Scalar) (choiceLabelKey, bool) {
	key := choiceLabelKey{name: column.name}
	switch column.kind {
	case "Picklist":
		n, ok := value.Integer()
		key.value = n
		return key, ok
	case "Boolean":
		flag, ok := value.Boolean()
		if flag {
			key.value = 1
		}
		return key, ok
	default:
		return key, false
	}
}

// Only already-authorized projected fields and actually returned row values
// can request a label. Fetch distinct value/column pairs once per page in the
// same read snapshot, never all choices in the catalog or target row names.
func addChoiceFormattedValues(ctx context.Context, tx pgx.Tx, tableID string, projected []customColumn, rows []records.Record) error {
	columns := make([]customColumn, 0)
	for _, column := range projected {
		if column.kind == "Picklist" || column.kind == "Boolean" {
			columns = append(columns, column)
		}
	}
	wanted := make(map[choiceLabelKey]bool)
	for _, row := range rows {
		for _, column := range columns {
			if key, ok := formatChoiceKey(column, row.Values[column.wireName()]); ok {
				wanted[key] = true
			}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	names, values := make([]string, 0, len(wanted)), make([]int32, 0, len(wanted))
	for key := range wanted {
		names, values = append(names, key.name), append(values, key.value)
	}
	found, err := tx.Query(ctx, `WITH requested AS (
		SELECT * FROM unnest($2::text[], $3::integer[]) AS x(name,value)
	)
	SELECT a.logical_name, r.value, o.label
	FROM requested r JOIN catalog_attributes a ON a.table_id=$1::uuid AND a.logical_name=r.name
	JOIN catalog_choice_options o ON o.choice_id=`+choiceDefinitionSQL+` AND o.value=r.value
	WHERE a.attribute_type='Picklist'
	UNION ALL
	SELECT a.logical_name, r.value, CASE WHEN r.value=1 THEN b.true_label ELSE b.false_label END
	FROM requested r JOIN catalog_attributes a ON a.table_id=$1::uuid AND a.logical_name=r.name
	JOIN catalog_boolean_options b ON b.attribute_id=a.id
	WHERE a.attribute_type='Boolean' AND r.value IN (0,1)`, tableID, names, values)
	if err != nil {
		return err
	}
	defer found.Close()
	labels := make(map[choiceLabelKey]string)
	for found.Next() {
		var key choiceLabelKey
		var translations []catalog.LocalizedLabel
		if err := found.Scan(&key.name, &key.value, &translations); err != nil {
			return err
		}
		if !wanted[key] {
			return fmt.Errorf("unexpected formatted choice label")
		}
		// Match the existing metadata UserLocalizedLabel policy until
		// per-user Dataverse language settings exist. Do not guess a
		// translation or expose the wrong locale when the label is absent.
		for _, label := range translations {
			if label.LanguageCode != catalog.DefaultUserLanguage {
				continue
			}
			if _, duplicate := labels[key]; duplicate {
				return fmt.Errorf("ambiguous formatted choice label")
			}
			labels[key] = label.Label
		}
	}
	if err := found.Err(); err != nil {
		return err
	}
	for i := range rows {
		for _, column := range columns {
			key, ok := formatChoiceKey(column, rows[i].Values[column.wireName()])
			if !ok {
				continue
			}
			if label, exists := labels[key]; exists {
				if rows[i].Formatted == nil {
					rows[i].Formatted = make(map[string]string)
				}
				rows[i].Formatted[column.wireName()] = label
			}
		}
	}
	return nil
}
