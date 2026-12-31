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

func isOwnershipNavigation(name string) bool {
	return name == "ownerid" || owningNavigationTarget(name) != ""
}

// One logical navigation per attribute. The polymorphic case has two
// exact Targets but one base type and no fixed target entity set. Both
// directories must expose the inherited key before the route is enabled.
// The same predicates control execution, CSDL and identity annotations.
const ownershipNavigationMappings = `SELECT s.entity_set_name,a.logical_name,n.target_set,n.logical_name,n.primary_id
    FROM catalog_attributes a JOIN catalog_tables s ON s.id=a.table_id
    JOIN LATERAL (
        SELECT t.entity_set_name AS target_set,t.logical_name,t.primary_id
        FROM catalog_lookup_targets l JOIN catalog_tables t ON t.id=l.target_table_id
        WHERE l.attribute_id=a.id
          AND ((a.logical_name='owninguser' AND t.allow_user_directory_read)
            OR (a.logical_name='owningteam' AND t.allow_team_directory_read)
            OR (a.logical_name='owningbusinessunit' AND t.allow_bu_directory_read))
          AND ` + directoryValidSQL + `
        UNION ALL
        SELECT '','principal','ownerid'
        WHERE a.logical_name='ownerid' AND (
            SELECT count(*) FROM catalog_lookup_targets l JOIN catalog_tables t ON t.id=l.target_table_id
            WHERE l.attribute_id=a.id AND t.allow_principal_directory_key
              AND (t.allow_user_directory_read OR t.allow_team_directory_read)
              AND ` + directoryValidSQL + `)=2
    ) n ON true
    WHERE a.allow_ownership_navigation_read AND a.allow_ownership_property_read
      AND ` + ownershipPropertyValidSQL

type ownershipNavigation struct {
	source, name, target, logical, primary string
}

func scanOwnershipNavigation(row pgx.CollectableRow) (n ownershipNavigation, err error) {
	err = row.Scan(&n.source, &n.name, &n.target, &n.logical, &n.primary)
	if err == nil {
		if n.name == "ownerid" {
			if n.target != "" || n.logical != "principal" || n.primary != "ownerid" {
				err = fmt.Errorf("invalid polymorphic owner mapping")
			}
			return
		}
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
	if !source.ownedRead || !isOwnershipNavigation(name) {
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
	// For ownerid only, retain the source's authorized logical type
	// from the private ownership discriminator. It is not an independent
	// directory lookup and is never guessed from the GUID.
	sourceCtx := records.WithAnnotations(ctx, records.AnnotationOptions{LookupLogicalName: n.name == "ownerid"})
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
	targetSet := n.target
	if n.name == "ownerid" {
		switch row.LookupIdentities[wire].LogicalName {
		case "systemuser":
			targetSet = "systemusers"
		case "team":
			targetSet = "teams"
		default:
			return records.RelatedRecord{}, true, fmt.Errorf("invalid polymorphic owner identity")
		}
		out.DerivedLogicalName = row.LookupIdentities[wire].LogicalName
	}
	out.EntitySet = targetSet
	target, enabled, err := loadDirectory(ctx, tx, p, targetSet)
	if err != nil {
		return records.RelatedRecord{}, true, err
	}
	if !enabled || (n.name == "ownerid" && !target.directory.principalKey) {
		return records.RelatedRecord{}, true, records.ErrNotFound
	}
	if value.IsNull() {
		columns, err := readRouteColumns(ctx, tx, target)
		if err != nil {
			return records.RelatedRecord{}, true, err
		}
		if _, _, err = customProjection(p, targetSet, target.primary, columns, selected); err != nil {
			return records.RelatedRecord{}, true, err
		}
		return out, true, nil
	}
	targetID, ok := value.Text()
	if !ok || !validCustomGUID(targetID) {
		return records.RelatedRecord{}, true, fmt.Errorf("invalid ownership navigation target")
	}
	targetPage, err := readCustomRoute(ctx, tx, p, target, targetSet, targetID, selected, records.PageRequest{}, nil)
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
		src := bySet[n.source]
		if src == nil {
			continue
		}
		key := n.primary
		if n.name == "ownerid" {
			user, team := bySet["systemusers"], bySet["teams"]
			if user == nil || team == nil || !user.InheritedPrincipalKey || !team.InheritedPrincipalKey {
				continue
			}
		} else {
			dst := bySet[n.target]
			if dst == nil {
				continue
			}
			key = dst.PrimaryKey
		}
		wire := "_" + n.name + "_value"
		for _, prop := range src.Properties {
			if prop.Name == wire && prop.Kind == ownershipPropertyKind && prop.ReadOnly {
				src.Navigation = append(src.Navigation, records.ReadNavigation{Name: n.name, TargetSet: n.target, TargetLogicalName: n.logical, LookupProperty: wire, TargetPrimaryKey: key})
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
		if c.isOwnershipProperty() && isOwnershipNavigation(c.name) {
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
