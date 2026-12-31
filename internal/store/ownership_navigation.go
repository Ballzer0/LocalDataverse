package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

func owningNavigationTarget(name string) string {
	switch name {
	case "owninguser":
		return "systemusers"
	case "owningteam":
		return "teams"
	case "owningbusinessunit":
		return "businessunits"
	default:
		return ""
	}
}

// Exact single-valued ownership navigation is not a generic FK mapping.
// The source is a private tracked ownership fact; the target is the
// separately enabled fixed directory. This same query controls execution,
// CSDL and associated-navigation annotations. Polymorphic ownerid needs
// the inherited principal model and remains out of this slice.
const ownershipNavigationMappings = `SELECT s.entity_set_name,a.logical_name,t.entity_set_name,t.logical_name,t.primary_id
    FROM catalog_attributes a JOIN catalog_tables s ON s.id=a.table_id
    JOIN catalog_lookup_targets l ON l.attribute_id=a.id JOIN catalog_tables t ON t.id=l.target_table_id
    WHERE a.allow_ownership_navigation_read AND a.allow_ownership_property_read
      AND ` + ownershipPropertyValidSQL + `
      AND ((a.logical_name='owninguser' AND t.allow_user_directory_read)
        OR (a.logical_name='owningteam' AND t.allow_team_directory_read)
        OR (a.logical_name='owningbusinessunit' AND t.allow_bu_directory_read))
      AND ` + directoryValidSQL

type ownershipNavigation struct {
	source, name, target, logical, primary string
}

func scanOwnershipNavigation(row pgx.CollectableRow) (n ownershipNavigation, err error) {
	err = row.Scan(&n.source, &n.name, &n.target, &n.logical, &n.primary)
	if err == nil {
		spec := directoryFor(n.target)
		if !spec.enabled() || owningNavigationTarget(n.name) != n.target || spec.logical != n.logical || spec.primary != n.primary {
			err = fmt.Errorf("invalid ownership navigation mapping")
		}
	}
	return
}

// Only read paths call this function. Resolve the authorized source's
// canonical key and exactly its projected GUID before requesting target
// data. Even a null lookup requires independent target Read and a valid
// projection. No owner identity is inferred from a request or directory.
func readOwnershipNavigation(ctx context.Context, tx pgx.Tx, p security.Principal, source customRoute, address records.RecordReference, name string, selected map[string]bool, collectionOnly bool) (records.RelatedRecord, bool, error) {
	var out records.RelatedRecord
	if !source.ownedRead || owningNavigationTarget(name) == "" {
		return out, false, nil
	}
	matches, err := tx.Query(ctx, ownershipNavigationMappings+` AND a.table_id=$1::uuid AND a.logical_name=$2`, source.tableID, name)
	if err != nil {
		return out, true, err
	}
	n, err := pgx.CollectExactlyOneRow(matches, scanOwnershipNavigation)
	if errors.Is(err, pgx.ErrNoRows) {
		var reserved bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_attributes WHERE table_id=$1::uuid AND logical_name=$2 AND allow_ownership_property_read)`, source.tableID, name).Scan(&reserved); err != nil {
			return out, true, err
		}
		if reserved {
			return out, true, records.ErrNotFound
		}
		return out, false, nil
	}
	if err != nil {
		return out, true, err
	}
	if collectionOnly {
		return out, true, records.ErrInvalidNavigationQuery
	}
	var alternate *resolvedAlternateKey
	if address.Alternate != nil {
		resolved, err := resolveAlternateReadKey(ctx, tx, p, source, address.EntitySet, address.Alternate)
		if err != nil {
			return out, true, err
		}
		alternate = &resolved
	}
	wire := "_" + n.name + "_value"
	// A navigation request authorizes a specific source lookup, not
	// incidental source formatted labels or other annotation queries.
	sourceCtx := records.WithAnnotations(ctx, records.AnnotationOptions{})
	page, err := readCustomRouteByKey(sourceCtx, tx, p, source, address.EntitySet, address.ID, alternate, map[string]bool{wire: true}, records.PageRequest{}, nil)
	if err != nil {
		return out, true, err
	}
	row := page.Rows[0]
	value, visible := row.Values[wire]
	if !visible {
		return out, true, records.ErrForbidden
	}
	id, ok := row.Values[source.primary].Text()
	if !ok || !validCustomGUID(id) {
		return out, true, fmt.Errorf("invalid ownership navigation source identity")
	}
	out.SourceID = id
	out.EntitySet = n.target
	target, enabled, err := loadDirectory(ctx, tx, p, n.target)
	if err != nil {
		return records.RelatedRecord{}, true, err
	}
	if !enabled {
		return records.RelatedRecord{}, true, records.ErrNotFound
	}
	if value.IsNull() {
		columns, err := loadCustomColumns(ctx, tx, target.tableID)
		if err != nil {
			return records.RelatedRecord{}, true, err
		}
		if _, _, err = customProjection(p, n.target, target.primary, columns, selected); err != nil {
			return records.RelatedRecord{}, true, err
		}
		return out, true, nil
	}
	targetID, ok := value.Text()
	if !ok || !validCustomGUID(targetID) {
		return records.RelatedRecord{}, true, fmt.Errorf("invalid ownership navigation target")
	}
	targetPage, err := readCustomRoute(ctx, tx, p, target, n.target, targetID, selected, records.PageRequest{}, nil)
	if err != nil {
		return records.RelatedRecord{}, true, err
	}
	out.Record = &targetPage.Rows[0]
	return out, true, nil
}

func addOwnershipNavigationBindings(ctx context.Context, tx pgx.Tx, sets []records.ReadSet) error {
	bySet := make(map[string]*records.ReadSet, len(sets))
	for i := range sets {
		bySet[sets[i].EntitySet] = &sets[i]
	}
	rows, err := tx.Query(ctx, ownershipNavigationMappings+` ORDER BY s.entity_set_name,a.logical_name`)
	if err != nil {
		return err
	}
	mappings, err := pgx.CollectRows(rows, scanOwnershipNavigation)
	if err != nil {
		return err
	}
	for _, n := range mappings {
		src, dst := bySet[n.source], bySet[n.target]
		if src == nil || dst == nil {
			continue
		}
		wire := "_" + n.name + "_value"
		for _, prop := range src.Properties {
			if prop.Name == wire && prop.Kind == ownershipPropertyKind && prop.ReadOnly {
				src.Navigation = append(src.Navigation, records.ReadNavigation{Name: n.name, TargetSet: n.target, TargetLogicalName: n.logical, LookupProperty: wire, TargetPrimaryKey: n.primary})
				break
			}
		}
	}
	return nil
}

// Associated-navigation identities are metadata, not target name or
// target row data. They are added only for a returned non-null authorized
// source property with a valid advertised navigation mapping.
func addOwnershipNavigationAnnotations(ctx context.Context, tx pgx.Tx, source customRoute, projected []customColumn, rows []records.Record) error {
	if !source.ownedRead || len(rows) == 0 {
		return nil
	}
	var names []string
	for _, c := range projected {
		if c.isOwnershipProperty() && owningNavigationTarget(c.name) != "" {
			names = append(names, c.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	mapped, err := tx.Query(ctx, ownershipNavigationMappings+` AND a.table_id=$1::uuid AND a.logical_name=ANY($2::text[])`, source.tableID, names)
	if err != nil {
		return err
	}
	mappings, err := pgx.CollectRows(mapped, scanOwnershipNavigation)
	if err != nil {
		return err
	}
	for _, n := range mappings {
		wire := "_" + n.name + "_value"
		for i := range rows {
			if rows[i].Values[wire].IsNull() {
				continue
			}
			if rows[i].LookupIdentities == nil {
				rows[i].LookupIdentities = make(map[string]records.LookupIdentity)
			}
			identity := rows[i].LookupIdentities[wire]
			identity.Navigation = n.name
			rows[i].LookupIdentities[wire] = identity
		}
	}
	return nil
}
