package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

const teamDirectorySource = " FROM (SELECT id AS teamid,id AS ownerid,name FROM ONLY public.group_teams) AS " + customRecordSource

const buDirectorySource = " FROM (SELECT id AS businessunitid,directory_name AS name FROM ONLY public.business_units) AS " + customRecordSource

const userDirectorySource = " FROM (SELECT id AS systemuserid,id AS ownerid,directory_fullname AS fullname FROM ONLY public.principals) AS " + customRecordSource

// Only this closed set of code-defined projections may read identity
// storage. No physical relation, SQL expression or flag is taken from
// a request or editable catalog column.
type directorySpec struct {
	entitySet, logical, primary, name, flag, source string
	principalKey                                    bool
}

func directoryFor(set string) directorySpec {
	switch set {
	case "teams":
		return directorySpec{entitySet: "teams", logical: "team", primary: "teamid", name: "name", flag: "allow_team_directory_read", source: teamDirectorySource}
	case "systemusers":
		return directorySpec{entitySet: "systemusers", logical: "systemuser", primary: "systemuserid", name: "fullname", flag: "allow_user_directory_read", source: userDirectorySource}
	case "businessunits":
		return directorySpec{entitySet: "businessunits", logical: "businessunit", primary: "businessunitid", name: "name", flag: "allow_bu_directory_read", source: buDirectorySource}
	default:
		return directorySpec{}
	}
}

func (d directorySpec) enabled() bool { return d.entitySet != "" }

// Both service model and execution validate the same fixed migration
// metadata. Each directory opt-in constrains the exact table identity.
const directoryValidSQL = `(NOT t.allow_principal_directory_key OR NOT EXISTS(
        SELECT 1 FROM catalog_tables b JOIN catalog_record_routes r ON r.table_id=b.id WHERE b.logical_name='principal'))
    AND NOT EXISTS(SELECT 1 FROM catalog_record_routes r WHERE r.table_id=t.id)
    AND (SELECT count(*) FROM catalog_attributes a WHERE a.table_id=t.id)=2
    AND EXISTS(SELECT 1 FROM catalog_attributes a WHERE a.table_id=t.id
        AND a.logical_name=t.primary_id AND a.attribute_type='Uniqueidentifier'
        AND a.is_primary_id AND NOT a.is_secured)
    AND EXISTS(SELECT 1 FROM catalog_attributes a WHERE a.table_id=t.id
        AND a.logical_name=t.primary_name AND a.attribute_type='String' AND NOT a.is_primary_id)
    AND NOT EXISTS(SELECT 1 FROM catalog_attributes a WHERE a.table_id=t.id
        AND (a.allow_custom_create OR a.allow_custom_update OR a.allow_lookup_property_read
             OR a.allow_multiselect_read OR a.allow_ownership_property_read))`

// Only direct reads use this loader; alternate addresses, expanded
// navigation and mutations retain their independent native-route gates.
func loadDirectory(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet string) (customRoute, bool, error) {
	spec := directoryFor(entitySet)
	if !spec.enabled() {
		return customRoute{}, false, nil
	}
	var route customRoute
	var valid, principalKey bool
	err := tx.QueryRow(ctx, `SELECT t.id::text,t.allow_principal_directory_key,`+directoryValidSQL+`
        FROM catalog_tables t WHERE t.`+spec.flag).Scan(&route.tableID, &principalKey, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return customRoute{}, false, nil
	}
	if err != nil {
		return customRoute{}, true, err
	}
	if !security.Can(p, spec.entitySet, "read", security.Record{OrganizationOwned: true}) {
		return customRoute{}, true, records.ErrForbidden
	}
	if !valid {
		return customRoute{}, true, fmt.Errorf("invalid identity directory catalog")
	}
	route.primary = spec.primary
	spec.principalKey = principalKey
	if principalKey {
		route.primary = "ownerid"
	}
	route.directory = spec
	return route, true, nil
}

func appendDirectoryReadSets(ctx context.Context, tx pgx.Tx, sets []records.ReadSet) ([]records.ReadSet, error) {
	for _, entitySet := range []string{"teams", "systemusers", "businessunits"} {
		spec := directoryFor(entitySet)
		var principalKey bool
		err := tx.QueryRow(ctx, `SELECT t.allow_principal_directory_key FROM catalog_tables t
            WHERE t.`+spec.flag+` AND `+directoryValidSQL).Scan(&principalKey)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		set := records.ReadSet{
			EntitySet: spec.entitySet, LogicalName: spec.logical, PrimaryKey: spec.primary, IdentityDirectory: true,
			Properties: []records.ReadProperty{
				{Name: spec.primary, Kind: "Uniqueidentifier", ReadOnly: true},
				{Name: spec.name, Kind: "String", ReadOnly: true},
			},
		}
		if principalKey {
			set.InheritedPrincipalKey = true
			set.PrimaryKey = "ownerid"
			set.Properties = append(set.Properties, records.ReadProperty{Name: "ownerid", Kind: "Uniqueidentifier", ReadOnly: true})
		}
		sets = append(sets, set)
	}
	return sets, nil
}

// Extend only the validated fixed directory projection. The inherited
// key is not a catalog attribute or a second stored identity.
func readRouteColumns(ctx context.Context, tx pgx.Tx, route customRoute) ([]customColumn, error) {
	columns, err := loadCustomColumns(ctx, tx, route.tableID)
	if err != nil {
		return nil, err
	}
	if route.directory.principalKey {
		columns = append(columns, customColumn{name: "ownerid", kind: "Uniqueidentifier", primary: true})
	}
	return columns, nil
}

// Resolve names using only the fixed directory descriptors and the same
// catalog, table and field authorization as direct reads. Unknown directory
// names remain NULL and never become a guessed or empty annotation.
func readDirectoryNames(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet string, ids map[string]bool) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	route, enabled, err := loadDirectory(ctx, tx, p, entitySet)
	if errors.Is(err, records.ErrForbidden) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, nil
	}
	spec := route.directory
	var secured bool
	if err = tx.QueryRow(ctx, `SELECT is_secured FROM catalog_attributes WHERE table_id=$1::uuid AND logical_name=$2`, route.tableID, spec.name).Scan(&secured); err != nil {
		return nil, err
	}
	if !security.CanField(p, spec.entitySet, spec.name, "read", secured) {
		return nil, nil
	}
	// The physical source, key and name come exclusively from the
	// closed directory descriptor, not request or catalog strings.
	key := pgx.Identifier{spec.primary}.Sanitize()
	name := pgx.Identifier{spec.name}.Sanitize()
	result, err := tx.Query(ctx, "SELECT "+key+"::text,"+name+spec.source+" WHERE "+key+"=ANY($1::uuid[])", slices.Sorted(maps.Keys(ids)))
	if err != nil {
		return nil, err
	}
	defer result.Close()
	out := make(map[string]string)
	for result.Next() {
		var id string
		var label *string
		if err = result.Scan(&id, &label); err != nil {
			return nil, err
		}
		if label != nil {
			out[id] = *label
		}
	}
	return out, result.Err()
}
