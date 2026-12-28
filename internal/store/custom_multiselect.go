package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Only an explicitly enabled multi-select attribute with an actual choice
// definition and native int4[] column is eligible for record projection.
// Shared by CSDL and execution; a malformed enabled route fails closed.
const multiSelectReadValidSQL = `a.allow_multiselect_read AND a.attribute_type='Virtual'
 AND a.virtual_attribute_type_name='MultiSelectPicklistType' AND NOT a.is_primary_id
 AND ` + choiceDefinitionSQL + ` IS NOT NULL AND EXISTS (
    SELECT 1 FROM catalog_record_routes r
    JOIN pg_catalog.pg_namespace n ON n.nspname='record_data'
    JOIN pg_catalog.pg_class c ON c.relnamespace=n.oid AND c.relname=r.relation_name
    JOIN pg_catalog.pg_attribute col ON col.attrelid=c.oid
    WHERE r.table_id=a.table_id AND col.attname=a.logical_name
        AND col.atttypid='pg_catalog._int4'::regtype AND col.attnum>0 AND NOT col.attisdropped
 )`

func multiSelectReadValue(array pgtype.Array[pgtype.Int4]) (records.Scalar, error) {
	if !array.Valid {
		return records.Scalar{}, nil
	}
	if len(array.Elements) > records.MaxMultiSelectValues || (len(array.Elements) > 0 &&
		(len(array.Dims) != 1 || array.Dims[0].LowerBound != 1 || int(array.Dims[0].Length) != len(array.Elements))) {
		return records.Scalar{}, fmt.Errorf("invalid stored multi-select dimensions")
	}
	values := make([]int32, len(array.Elements))
	for i, e := range array.Elements {
		if !e.Valid {
			return records.Scalar{}, fmt.Errorf("invalid null multi-select element")
		}
		values[i] = e.Int32
	}
	value, ok := records.MultiSelectValue(values)
	if !ok {
		return records.Scalar{}, fmt.Errorf("invalid stored multi-select values")
	}
	return value, nil
}

// parseMultiSelectWrite accepts the documented JSON string format, with
// optional ASCII spaces around decimal tokens. Empty text is not a clear
// operation: clients must use JSON null. Bound before splitting.
func parseMultiSelectWrite(raw string) ([]int32, bool) {
	if len(raw) == 0 || strings.Count(raw, ",") >= records.MaxMultiSelectValues {
		return nil, false
	}
	parts := strings.Split(raw, ",")
	seen := make(map[int32]bool, len(parts))
	values := make([]int32, 0, len(parts))
	for _, part := range parts {
		part = strings.Trim(part, " ")
		n, err := strconv.ParseInt(part, 10, 32)
		if err != nil || strconv.FormatInt(n, 10) != part || seen[int32(n)] {
			return nil, false
		}
		seen[int32(n)] = true
		values = append(values, int32(n))
	}
	return values, true
}

// Lock exactly the selected live options in deterministic numeric order.
// No binding is emitted until every member belongs to the same definition.
func requireMultiSelectOptions(ctx context.Context, tx pgx.Tx, choiceID string, values []int32) error {
	rows, err := tx.Query(ctx, `SELECT value FROM catalog_choice_options
 WHERE choice_id=$1::uuid AND value=ANY($2::integer[]) ORDER BY value FOR KEY SHARE`, choiceID, values)
	if err != nil {
		return err
	}
	matched, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return err
	}
	if len(matched) != len(values) {
		return records.ErrInvalidUpdate
	}
	return nil
}

// multiSelectMembershipSQL is reached only after source field read permission
// and physical route validation. The bound operand is a single Int32, not SQL
// text or a substring. Null and malformed arrays produce unknown for either
// operator, including when the enclosing filter negates it. Legacy empty
// arrays are valid, with no selected values.
func multiSelectMembershipSQL(c customColumn, match records.ComparisonFilter, op records.FilterOperator, placeholder string, args *[]any) (string, error) {
	if c.kind != "MultiSelect" || match.Kind != records.IntegerLiteral ||
		(op != records.FilterContainValues && op != records.FilterDoesNotContainValues) {
		return "", records.ErrInvalidFilter
	}
	n, err := strconv.ParseInt(match.Value, 10, 32)
	if err != nil || strconv.FormatInt(n, 10) != match.Value {
		return "", records.ErrInvalidFilter
	}
	column := pgx.Identifier{customRecordSource, c.name}.Sanitize()
	*args = append(*args, []int32{int32(n)})
	predicate := column + " @> " + placeholder + "::integer[]"
	if op == records.FilterDoesNotContainValues {
		predicate = "NOT (" + predicate + ")"
	}
	// Count distinct non-null members only for bounded, one-dimensional arrays.
	// CASE avoids scanning very large or malformed operator-supplied arrays.
	return fmt.Sprintf(`CASE WHEN cardinality(%[1]s)=0 THEN %[2]s
		WHEN cardinality(%[1]s) BETWEEN 1 AND %[3]d AND array_ndims(%[1]s)=1 AND array_lower(%[1]s,1)=1 THEN
			CASE WHEN (SELECT count(DISTINCT option_value) FROM unnest(%[1]s) AS selected_option(option_value))=cardinality(%[1]s)
				THEN %[2]s END
		END`, column, predicate, records.MaxMultiSelectValues), nil
}
