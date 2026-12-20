package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomNavigator = (*Store)(nil)

type lookupRoute struct {
	column, targetSet string
	secured           bool
}

// The route and its CSDL declaration share these eligibility rules. The
// catalog can have two eligible lookups with the same navigation name;
// neither may claim the ambiguous path.
const lookupMappings = `WITH candidates AS (
	SELECT a.table_id,a.logical_name,a.is_secured,r.referencing_navigation,t.entity_set_name AS target_set,
		count(*) OVER (PARTITION BY a.table_id,r.referencing_navigation) AS matches
	FROM catalog_one_to_many_relationships r JOIN catalog_attributes a ON a.id=r.referencing_attribute_id
	JOIN catalog_tables t ON t.id=r.referenced_table_id
	WHERE r.allow_record_navigation AND a.attribute_type='Lookup' AND NOT a.is_primary_id
	  AND NOT EXISTS (SELECT 1 FROM catalog_lookup_targets l WHERE l.attribute_id=a.id AND l.target_table_id<>r.referenced_table_id)
	  AND NOT EXISTS (SELECT 1 FROM catalog_attributes p WHERE p.table_id=a.table_id
		AND p.logical_name=r.referencing_navigation AND p.attribute_type IN ('String','Uniqueidentifier'))
)
`

func loadLookupRoute(ctx context.Context, tx pgx.Tx, tableID, navigation string) (lookupRoute, error) {
	rows, err := tx.Query(ctx, lookupMappings+`SELECT logical_name,is_secured,target_set
		FROM candidates WHERE table_id=$1::uuid AND referencing_navigation=$2 AND matches=1`, tableID, navigation)
	if err != nil {
		return lookupRoute{}, err
	}
	result, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (l lookupRoute, e error) {
		e = row.Scan(&l.column, &l.secured, &l.targetSet)
		return
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return lookupRoute{}, records.ErrNotFound
	}
	if err != nil {
		return lookupRoute{}, err
	}
	if !recordIdentifier.MatchString(result.column) || !recordIdentifier.MatchString(result.targetSet) {
		return lookupRoute{}, fmt.Errorf("invalid record navigation mapping")
	}
	return result, nil
}

func addLookupBindings(ctx context.Context, tx pgx.Tx, sets []records.ReadSet) error {
	bySet := make(map[string]*records.ReadSet, len(sets))
	for i := range sets {
		bySet[sets[i].EntitySet] = &sets[i]
	}
	rows, err := tx.Query(ctx, lookupMappings+`SELECT s.entity_set_name,c.referencing_navigation,c.target_set,c.logical_name
		FROM candidates c JOIN catalog_tables s ON s.id=c.table_id
		WHERE c.matches=1 ORDER BY c.referencing_navigation COLLATE "C"`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var source, name, target, column string
		if err := rows.Scan(&source, &name, &target, &column); err != nil {
			return err
		}
		src, dst := bySet[source], bySet[target]
		if src == nil || dst == nil || !recordIdentifier.MatchString(column) || column == src.PrimaryKey {
			continue
		}
		src.Navigation = append(src.Navigation, records.ReadNavigation{
			Name: name, TargetSet: target, TargetLogicalName: dst.LogicalName,
		})
	}
	return rows.Err()
}

func (s *Store) CustomRelatedRecord(ctx context.Context, p security.Principal, entitySet, id, navigation string, selected map[string]bool) (records.RelatedRecord, error) {
	var out records.RelatedRecord
	if id == "" {
		return out, records.ErrNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	source, err := loadCustomRoute(ctx, tx, p, entitySet, "read")
	if err != nil {
		return out, err
	}
	lookup, err := loadLookupRoute(ctx, tx, source.tableID, navigation)
	if err != nil {
		return out, err
	}
	if !security.CanField(p, entitySet, lookup.column, "read", lookup.secured) {
		return out, records.ErrForbidden
	}
	target, err := loadCustomRoute(ctx, tx, p, lookup.targetSet, "read")
	if err != nil {
		return out, err
	}
	if err := validateCustomPrimary(ctx, tx, source); err != nil {
		return out, err
	}
	if err := validateCustomPrimary(ctx, tx, target); err != nil {
		return out, err
	}
	if lookup.column == source.primary {
		return out, fmt.Errorf("invalid record navigation lookup key")
	}
	rel := pgx.Identifier{"record_data", source.relation}.Sanitize()
	column := pgx.Identifier{lookup.column}.Sanitize()
	key := pgx.Identifier{source.primary}.Sanitize()
	rows, err := tx.Query(ctx, "SELECT "+column+"::uuid::text FROM "+rel+" WHERE "+key+"=$1::uuid LIMIT 2", id)
	if err != nil {
		return out, err
	}
	parent, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (v *string, e error) {
		e = row.Scan(&v)
		return
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, records.ErrNotFound
	}
	if err != nil {
		return out, err
	}
	out.EntitySet = lookup.targetSet
	if parent != nil {
		page, err := readCustomRoute(ctx, tx, p, target, lookup.targetSet, *parent, selected, records.PageRequest{})
		if err != nil {
			return records.RelatedRecord{}, err
		}
		out.Values = page.Rows[0]
	}
	if err := tx.Commit(ctx); err != nil {
		return records.RelatedRecord{}, err
	}
	return out, nil
}
