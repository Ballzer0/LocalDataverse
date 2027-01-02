package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.CustomMemberReader = (*Store)(nil)
var _ records.CustomExpander = (*Store)(nil)

type lookupRoute struct {
	column, targetSet, forwardNavigation                   string
	bridge, bridgeSource, bridgeTarget                     string
	secured, reverse, writable, creatable, reverseWritable bool
	many, ownedNavigation, ownedWritable, ownedReplace     bool
}

// The route and its CSDL declaration share these eligibility rules. The
// catalog can have two eligible lookups with the same navigation name;
// neither may claim the ambiguous path.
const lookupMappings = `WITH ordinary AS (
	SELECT a.table_id,a.logical_name,a.is_secured,r.referenced_table_id,
		r.referencing_navigation,r.referenced_navigation,r.allow_record_navigation,r.allow_reverse_navigation,r.allow_reference_write,r.allow_reference_create,r.allow_reverse_reference_write,r.allow_owned_forward_read,r.allow_owned_reverse_read,r.allow_owned_forward_write,r.allow_owned_forward_replace,r.allow_owned_reverse_write
	FROM catalog_one_to_many_relationships r JOIN catalog_attributes a ON a.id=r.referencing_attribute_id
	WHERE (r.allow_record_navigation OR r.allow_reverse_navigation) AND a.attribute_type='Lookup' AND NOT a.is_primary_id AND NOT a.allow_ownership_property_read
	  AND NOT EXISTS (SELECT 1 FROM catalog_lookup_targets l WHERE l.attribute_id=a.id AND l.target_table_id<>r.referenced_table_id)
), directions AS (
	SELECT table_id AS source_id,referenced_table_id AS target_id,logical_name,is_secured,
		referencing_navigation AS navigation,false AS reverse,allow_reference_write AS writable,allow_reference_create AS creatable,false AS reverse_writable,referencing_navigation AS forward_navigation,
		false AS many,'' AS bridge,'' AS bridge_source,'' AS bridge_target,allow_owned_forward_read AS owned_navigation,allow_owned_forward_write AS owned_writable,allow_owned_forward_replace AS owned_replace FROM ordinary WHERE allow_record_navigation
	UNION ALL
	SELECT referenced_table_id,table_id,logical_name,is_secured,referenced_navigation,true,false,false,allow_reverse_reference_write,referencing_navigation,false,'','','',allow_owned_reverse_read,allow_owned_reverse_write,false
		FROM ordinary WHERE allow_reverse_navigation
	UNION ALL
	SELECT entity1_table_id,entity2_table_id,'',false,entity1_navigation,true,false,false,allow_reference_write,'',true,
		intersect_entity_name,entity1_intersect_attribute,entity2_intersect_attribute,allow_owned_read,allow_owned_reference_write,false
		FROM catalog_many_to_many_relationships r WHERE allow_record_navigation
		AND NOT EXISTS (SELECT 1 FROM catalog_record_routes rr WHERE rr.relation_name=r.intersect_entity_name)
	UNION ALL
	SELECT entity2_table_id,entity1_table_id,'',false,entity2_navigation,true,false,false,allow_reference_write,'',true,
		intersect_entity_name,entity2_intersect_attribute,entity1_intersect_attribute,allow_owned_read,allow_owned_reference_write,false
		FROM catalog_many_to_many_relationships r WHERE allow_record_navigation
		AND NOT EXISTS (SELECT 1 FROM catalog_record_routes rr WHERE rr.relation_name=r.intersect_entity_name)
), candidates AS (
	SELECT d.*,t.entity_set_name AS target_set,count(*) OVER (PARTITION BY d.source_id,d.navigation) AS matches
	FROM directions d JOIN catalog_tables t ON t.id=d.target_id
	WHERE NOT EXISTS (SELECT 1 FROM catalog_attributes p WHERE p.table_id=d.source_id
		AND p.logical_name=d.navigation AND (p.attribute_type IN ` + customScalarKindsSQL + ` OR p.allow_multiselect_read OR p.allow_ownership_property_read))
)
`

func loadLookupRoute(ctx context.Context, tx pgx.Tx, tableID, navigation string) (lookupRoute, error) {
	rows, err := tx.Query(ctx, lookupMappings+`SELECT logical_name,is_secured,target_set,reverse,writable,creatable,reverse_writable,forward_navigation,many,bridge,bridge_source,bridge_target,owned_navigation,owned_writable,owned_replace
		FROM candidates WHERE source_id=$1::uuid AND navigation=$2 AND matches=1`, tableID, navigation)
	if err != nil {
		return lookupRoute{}, err
	}
	result, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (l lookupRoute, e error) {
		e = row.Scan(&l.column, &l.secured, &l.targetSet, &l.reverse, &l.writable, &l.creatable, &l.reverseWritable, &l.forwardNavigation, &l.many, &l.bridge, &l.bridgeSource, &l.bridgeTarget, &l.ownedNavigation, &l.ownedWritable, &l.ownedReplace)
		return
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return lookupRoute{}, records.ErrNotFound
	}
	if err != nil {
		return lookupRoute{}, err
	}
	if !recordIdentifier.MatchString(result.targetSet) || (!result.many && !recordIdentifier.MatchString(result.column)) ||
		(result.many && !validBridgeNames(result.bridge, result.bridgeSource, result.bridgeTarget)) {
		return lookupRoute{}, fmt.Errorf("invalid record navigation mapping")
	}
	return result, nil
}

func addLookupBindings(ctx context.Context, tx pgx.Tx, sets []records.ReadSet) error {
	bySet := make(map[string]*records.ReadSet, len(sets))
	for i := range sets {
		bySet[sets[i].EntitySet] = &sets[i]
	}
	rows, err := tx.Query(ctx, lookupMappings+`SELECT s.entity_set_name,c.navigation,c.target_set,c.logical_name,c.reverse,c.many,c.bridge,c.bridge_source,c.bridge_target
		FROM candidates c JOIN catalog_tables s ON s.id=c.source_id JOIN catalog_tables t ON t.id=c.target_id
		JOIN catalog_record_routes sr ON sr.table_id=s.id
		JOIN catalog_record_routes tr ON tr.table_id=t.id
		WHERE c.matches=1 AND (NOT c.many OR `+nativeBridgeTableSQL("c.bridge")+`) AND (
			(s.ownership='OrganizationOwned' AND t.ownership='OrganizationOwned') OR
			(c.owned_navigation AND (
				(c.many AND c.bridge<>sr.relation_name AND c.bridge<>tr.relation_name AND
					`+referenceForeignKeySQL("c.bridge", "c.bridge_source", "sr.relation_name", "s.primary_id")+` AND
					`+referenceForeignKeySQL("c.bridge", "c.bridge_target", "tr.relation_name", "t.primary_id")+`) OR
				(NOT c.many AND (
					(NOT c.reverse AND `+referenceForeignKeySQL("sr.relation_name", "c.logical_name", "tr.relation_name", "t.primary_id")+`) OR
					(c.reverse AND `+referenceForeignKeySQL("tr.relation_name", "c.logical_name", "sr.relation_name", "s.primary_id")+`)
				))
			))
		) ORDER BY c.navigation COLLATE "C"`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var source, name, target, column, bridge, bridgeSource, bridgeTarget string
		var reverse, many bool
		if err := rows.Scan(&source, &name, &target, &column, &reverse, &many, &bridge, &bridgeSource, &bridgeTarget); err != nil {
			return err
		}
		src, dst := bySet[source], bySet[target]
		if src == nil || dst == nil || (!many && !recordIdentifier.MatchString(column)) ||
			(many && !validBridgeNames(bridge, bridgeSource, bridgeTarget)) {
			continue
		}
		lookupOwner := src
		if reverse {
			lookupOwner = dst
		}
		if !many && column == lookupOwner.PrimaryKey {
			continue
		}
		nav := records.ReadNavigation{Name: name, TargetSet: target, TargetLogicalName: dst.LogicalName, Collection: reverse}
		if !reverse && !many {
			alias := "_" + column + "_value"
			for _, prop := range src.Properties {
				if prop.Kind == "LookupValue" && prop.Name == alias {
					nav.LookupProperty = alias
					nav.TargetPrimaryKey = dst.PrimaryKey
					break
				}
			}
		}
		src.Navigation = append(src.Navigation, nav)
	}
	return rows.Err()
}

func (s *Store) CustomRecordMember(ctx context.Context, p security.Principal, address records.RecordReference, name string, selected map[string]bool, pageRequest records.PageRequest, collectionOnly bool) (records.RecordMember, error) {
	var out records.RecordMember
	if address.EntitySet == "" || !validReferenceIdentity(address) {
		return out, records.ErrInvalidUpdate
	}
	if address.Alternate != nil && pageRequest.After != "" {
		return out, records.ErrInvalidContinuation
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	source, directory, err := loadDirectory(ctx, tx, p, address.EntitySet)
	if err == nil && !directory {
		source, err = loadCustomRouteMode(ctx, tx, p, address.EntitySet, "read", true)
	}
	if err == nil && directory && (address.Alternate != nil || (name != source.directory.primary && name != source.directory.name && !(source.directory.principalKey && name == "ownerid"))) {
		return out, records.ErrNotFound
	}
	if err != nil {
		return out, err
	}
	if related, handled, err := readOwnershipNavigation(ctx, tx, p, source, address, name, selected, collectionOnly); handled {
		if err != nil {
			return out, err
		}
		if err = tx.Commit(ctx); err != nil {
			return out, err
		}
		out.Related = &related
		return out, nil
	}
	// Resolve by migration-owned metadata first, not by the success or
	// failure of a field projection. This also reserves denied and null
	// scalar properties against colliding navigation names.
	var structural bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_attributes
        WHERE table_id=$1::uuid AND logical_name=$2 AND (attribute_type IN `+customScalarKindsSQL+` OR allow_multiselect_read OR allow_ownership_property_read))`, source.tableID, name).Scan(&structural)
	if err != nil {
		return out, err
	}
	if (structural && recordIdentifier.MatchString(name)) || lookupWireName.MatchString(name) || (source.directory.principalKey && name == "ownerid") {
		if collectionOnly || selected != nil || pageRequest.Top >= 0 || pageRequest.Filter != nil || len(pageRequest.Order) > 0 || pageRequest.Count || pageRequest.After != "" {
			return out, records.ErrInvalidNavigationQuery
		}
		property, err := readStructuralProperty(ctx, tx, p, source, address, name)
		if err != nil {
			return out, err
		}
		out.Property = &property
	} else {
		related, err := readRelatedRecord(ctx, tx, p, source, address, name, selected, pageRequest, collectionOnly)
		if err != nil {
			return out, err
		}
		out.Related = &related
	}
	if err := tx.Commit(ctx); err != nil {
		return records.RecordMember{}, err
	}
	return out, nil
}

// Use the existing projection and alternate-key resolver, in the same
// transaction as member classification. No SQL identifier is taken from
// the URL, and omission cannot be confused with a stored null.
func readStructuralProperty(ctx context.Context, tx pgx.Tx, p security.Principal, source customRoute, address records.RecordReference, name string) (records.StructuralProperty, error) {
	var out records.StructuralProperty
	var alternate *resolvedAlternateKey
	if address.Alternate != nil {
		resolved, err := resolveAlternateReadKey(ctx, tx, p, source, address.EntitySet, address.Alternate)
		if err != nil {
			return out, err
		}
		alternate = &resolved
	}
	page, err := readCustomRouteByKey(ctx, tx, p, source, address.EntitySet, address.ID, alternate, map[string]bool{name: true}, records.PageRequest{}, nil)
	if errors.Is(err, records.ErrInvalidProjection) {
		return out, records.ErrNotFound
	}
	if err != nil {
		return out, err
	}
	row := page.Rows[0]
	value, ok := row.Values[name]
	if !ok {
		return out, records.ErrNotFound
	}
	id, ok := row.Values[source.primary].Text()
	if !ok || !validCustomGUID(id) {
		return out, fmt.Errorf("invalid structural property identity")
	}
	return records.StructuralProperty{SourceID: id, Value: value}, nil
}

func (s *Store) CustomExpandedRecord(ctx context.Context, p security.Principal, address records.RecordReference, selected map[string]bool, expands []records.RecordExpansion, pageSize int) (records.ExpandedRecord, error) {
	var out records.ExpandedRecord
	if address.EntitySet == "" || !validReferenceIdentity(address) {
		return out, records.ErrInvalidNavigationQuery
	}
	pageRequest := records.PageRequest{Top: -1, PageSize: pageSize}
	if len(expands) < 1 || len(expands) > records.MaxRecordExpansions || !validCustomPage(pageRequest) {
		return out, records.ErrInvalidNavigationQuery
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	source, err := loadCustomRouteMode(ctx, tx, p, address.EntitySet, "read", true)
	if err != nil {
		return out, err
	}
	var alternate *resolvedAlternateKey
	if address.Alternate != nil {
		resolved, err := resolveAlternateReadKey(ctx, tx, p, source, address.EntitySet, address.Alternate)
		if err != nil {
			return out, err
		}
		alternate = &resolved
	}
	// The parent projection and its GUID are obtained together, using
	// the same read-only snapshot as every related record.
	page, err := readCustomRouteByKey(ctx, tx, p, source, address.EntitySet, address.ID, alternate, selected, records.PageRequest{}, nil)
	if err != nil {
		return out, err
	}
	primary, ok := page.Rows[0].Values[source.primary].Text()
	if !ok || !validCustomGUID(primary) {
		return out, fmt.Errorf("invalid expanded record identity")
	}
	canonical := records.RecordReference{EntitySet: address.EntitySet, ID: primary}
	related := make(map[string]records.RelatedRecord, len(expands))
	for _, expand := range expands {
		if _, duplicate := related[expand.Name]; duplicate {
			return out, records.ErrInvalidNavigationQuery
		}
		page := pageRequest
		page.Top, page.Filter, page.Order = expand.Top, expand.Filter, expand.Order
		value, err := readRelatedRecord(ctx, tx, p, source, canonical, expand.Name, expand.Selected, page, page.Top >= 0 || page.Filter != nil || page.Order != nil)
		if err != nil {
			return out, err
		}
		related[expand.Name] = value
	}
	if err := tx.Commit(ctx); err != nil {
		return out, err
	}
	return records.ExpandedRecord{SourceID: canonical.ID, Record: page.Rows[0], Related: related}, nil
}

// The direct navigation and expansion paths resolve the same relationship,
// grants, and target projection. Expansion passes the parent's transaction so
// neither member of the response can come from a different record snapshot.
func readRelatedRecord(ctx context.Context, tx pgx.Tx, p security.Principal, source customRoute, address records.RecordReference, navigation string, selected map[string]bool, pageRequest records.PageRequest, collectionOnly bool) (records.RelatedRecord, error) {
	var out records.RelatedRecord
	if related, handled, err := readOwnershipNavigation(ctx, tx, p, source, address, navigation, selected, collectionOnly); handled {
		return related, err
	}
	lookup, err := loadLookupRoute(ctx, tx, source.tableID, navigation)
	if err != nil {
		return out, err
	}
	// Ordinary directions have independent opt-ins; a private N:N
	// bridge has one opt-in for its two collection directions.
	allowOwnedNavigation := lookup.ownedNavigation
	if source.ownedRead && !allowOwnedNavigation {
		return out, records.ErrNotFound
	}
	lookupSet := address.EntitySet
	if !lookup.reverse && collectionOnly {
		return out, records.ErrInvalidNavigationQuery
	}
	if lookup.reverse {
		lookupSet = lookup.targetSet
	}
	if !lookup.many && !security.CanField(p, lookupSet, lookup.column, "read", lookup.secured) {
		return out, records.ErrForbidden
	}
	target, err := loadCustomRouteMode(ctx, tx, p, lookup.targetSet, "read", allowOwnedNavigation)
	if err != nil {
		return out, err
	}
	if err := validateCustomPrimary(ctx, tx, source); err != nil {
		return out, err
	}
	if err := validateCustomPrimary(ctx, tx, target); err != nil {
		return out, err
	}
	lookupOwner := source
	if lookup.reverse {
		lookupOwner = target
	}
	if !lookup.many && lookup.column == lookupOwner.primary {
		return out, fmt.Errorf("invalid record navigation lookup key")
	}
	if source.ownedRead || target.ownedRead {
		if !allowOwnedNavigation {
			return out, records.ErrNotFound
		}
		if !lookup.many {
			// In reverse navigation the FK belongs to the collection's
			// child table, not the parent used to address the collection.
			fkTarget := target
			if lookup.reverse {
				fkTarget = source
			}
			if err := validateReferenceForeignKey(ctx, tx, lookupOwner, lookup, fkTarget); err != nil {
				return out, err
			}
		}
	}
	if lookup.many {
		if err := validateManyToManyBridge(ctx, tx, lookup, source, target); err != nil {
			return out, err
		}
	}
	id := address.ID
	if address.Alternate != nil {
		// The source and related record are read from one repeatable-read
		// snapshot, after both table grants and lookup access are checked.
		alternate, err := resolveAlternateReadKey(ctx, tx, p, source, address.EntitySet, address.Alternate)
		if err != nil {
			return out, err
		}
		matched, err := readCustomRouteByKey(ctx, tx, p, source, address.EntitySet, "", &alternate, map[string]bool{source.primary: true}, records.PageRequest{}, nil)
		if err != nil {
			return out, err
		}
		key, ok := matched.Rows[0].Values[source.primary].Text()
		if !ok || !validCustomGUID(key) {
			return out, fmt.Errorf("invalid alternate record identity")
		}
		id = key
	}
	out.SourceID = id
	rel := pgx.Identifier{"record_data", source.relation}.Sanitize()
	if lookup.reverse {
		if !validCustomPage(pageRequest) {
			return out, records.ErrListLimit
		}
		key := pgx.Identifier{source.primary}.Sanitize()
		args := []any{id}
		where := key + "=$1::uuid"
		if source.ownedRead {
			where += " AND " + ownedReadPredicate(p, address.EntitySet, source, &args)
		}
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM "+rel+" AS "+customRecordSource+" WHERE "+where+")", args...).Scan(&exists); err != nil {
			return out, err
		}
		if !exists {
			return out, records.ErrNotFound
		}
		constraint := &relatedConstraint{column: lookup.column, parentID: id, ownedScope: source.ownedRead || target.ownedRead}
		if lookup.many {
			constraint.bridge, constraint.bridgeSource, constraint.bridgeTarget = lookup.bridge, lookup.bridgeSource, lookup.bridgeTarget
		}
		page, err := readCustomRoute(ctx, tx, p, target, lookup.targetSet, "", selected, pageRequest, constraint)
		if err != nil {
			return out, err
		}
		return records.RelatedRecord{SourceID: id, EntitySet: lookup.targetSet, Collection: &page}, nil
	}
	column := pgx.Identifier{lookup.column}.Sanitize()
	key := pgx.Identifier{source.primary}.Sanitize()
	// Scope the source lookup itself, even after a keyed expansion or
	// alternate-key resolution. A denied source with a null lookup is
	// not the same as an authorized null. Scope the target separately
	// through the normal row projection in this same snapshot.
	args := []any{id}
	where := key + "=$1::uuid"
	if source.ownedRead {
		where += " AND " + ownedReadPredicate(p, address.EntitySet, source, &args)
	}
	rows, err := tx.Query(ctx, "SELECT "+column+"::uuid::text FROM "+rel+" AS "+customRecordSource+" WHERE "+where+" LIMIT 2", args...)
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
		page, err := readCustomRoute(ctx, tx, p, target, lookup.targetSet, *parent, selected, records.PageRequest{}, nil)
		if err != nil {
			return records.RelatedRecord{}, err
		}
		out.Record = &page.Rows[0]
	}
	if parent == nil && selected != nil {
		columns, err := loadCustomColumns(ctx, tx, target.tableID)
		if err != nil {
			return out, err
		}
		if _, _, err := customProjection(p, lookup.targetSet, target.primary, columns, selected); err != nil {
			return out, err
		}
	}
	return out, nil
}
