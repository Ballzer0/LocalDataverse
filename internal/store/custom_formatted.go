package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5"
)

type choiceLabelKey struct {
	name  string
	value int32
}

// choiceLabelKeys retains the order of a decoded multi-select value and
// uses the column name to distinguish independent choice definitions.
func choiceLabelKeys(column customColumn, value records.Scalar) []choiceLabelKey {
	switch column.kind {
	case "Picklist":
		if n, ok := value.Integer(); ok {
			return []choiceLabelKey{{name: column.name, value: n}}
		}
	case "Boolean":
		if flag, ok := value.Boolean(); ok {
			var n int32
			if flag {
				n = 1
			}
			return []choiceLabelKey{{name: column.name, value: n}}
		}
	case "MultiSelect":
		if values, ok := value.MultiSelectOptions(); ok {
			keys := make([]choiceLabelKey, len(values))
			for i, n := range values {
				keys[i] = choiceLabelKey{name: column.name, value: n}
			}
			return keys
		}
	}
	return nil
}

// A retired option or missing translation has no reliable label. Do not
// fabricate a partial list that could misrepresent the selected options.
func formattedChoiceLabels(keys []choiceLabelKey, labels map[choiceLabelKey]string) (string, bool) {
	if len(keys) == 0 {
		return "", false
	}
	parts := make([]string, len(keys))
	for i, key := range keys {
		label, exists := labels[key]
		if !exists {
			return "", false
		}
		parts[i] = label
	}
	return strings.Join(parts, "; "), true
}

// Only already-authorized projected fields and actually returned row values
// can request a label. Fetch distinct value/column pairs once per page in the
// same read snapshot, never all choices in the catalog or target row names.
func addChoiceFormattedValues(ctx context.Context, tx pgx.Tx, tableID string, userLanguage int, projected []customColumn, rows []records.Record) error {
	columns := make([]customColumn, 0)
	for _, column := range projected {
		if column.kind == "Picklist" || column.kind == "Boolean" || column.kind == "MultiSelect" {
			columns = append(columns, column)
		}
	}
	wanted := make(map[choiceLabelKey]bool)
	for _, row := range rows {
		for _, column := range columns {
			for _, key := range choiceLabelKeys(column, row.Values[column.wireName()]) {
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
	WHERE a.attribute_type='Picklist' OR (a.attribute_type='Virtual' AND a.allow_multiselect_read
	  AND a.virtual_attribute_type_name='MultiSelectPicklistType')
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
		label, err := catalog.UserLabel(translations, userLanguage)
		if err != nil {
			return err
		}
		if label != nil {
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
			keys := choiceLabelKeys(column, rows[i].Values[column.wireName()])
			if label, exists := formattedChoiceLabels(keys, labels); exists {
				if rows[i].Formatted == nil {
					rows[i].Formatted = make(map[string]string)
				}
				rows[i].Formatted[column.wireName()] = label
			}
		}
	}
	return nil
}
