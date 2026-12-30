package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

const userDirectorySource = " FROM (SELECT id AS systemuserid,directory_fullname AS fullname FROM ONLY public.principals) AS " + customRecordSource

// Only this closed set of code-defined projections may read identity
// storage. No physical relation, SQL expression or flag is taken from
// a request or editable catalog column.
type directorySpec struct {
	entitySet, logical, primary, name, flag, source string
}

func directoryFor(set string) directorySpec {
	switch set {
	case "teams":
		return directorySpec{entitySet: "teams", logical: "team", primary: "teamid", name: "name", flag: "allow_team_directory_read", source: teamDirectorySource}
	case "systemusers":
		return directorySpec{entitySet: "systemusers", logical: "systemuser", primary: "systemuserid", name: "fullname", flag: "allow_user_directory_read", source: userDirectorySource}
	default:
		return directorySpec{}
	}
}

func (d directorySpec) enabled() bool { return d.entitySet != "" }

// Both service model and execution validate the same fixed migration
// metadata. Values $1 and $2 are the descriptor's primary and name.
const directoryValidSQL = `NOT EXISTS(SELECT 1 FROM catalog_record_routes r WHERE r.table_id=t.id)
    AND (SELECT count(*) FROM catalog_attributes a WHERE a.table_id=t.id)=2
    AND EXISTS(SELECT 1 FROM catalog_attributes a WHERE a.table_id=t.id
        AND a.logical_name=$1 AND a.attribute_type='Uniqueidentifier'
        AND a.is_primary_id AND NOT a.is_secured)
    AND EXISTS(SELECT 1 FROM catalog_attributes a WHERE a.table_id=t.id
        AND a.logical_name=$2 AND a.attribute_type='String' AND NOT a.is_primary_id)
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
	var valid bool
	err := tx.QueryRow(ctx, `SELECT t.id::text,`+directoryValidSQL+`
        FROM catalog_tables t WHERE t.`+spec.flag, spec.primary, spec.name).Scan(&route.tableID, &valid)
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
	route.directory = spec
	return route, true, nil
}

func appendDirectoryReadSets(ctx context.Context, tx pgx.Tx, sets []records.ReadSet) ([]records.ReadSet, error) {
	for _, entitySet := range []string{"teams", "systemusers"} {
		spec := directoryFor(entitySet)
		var enabled bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_tables t
            WHERE t.`+spec.flag+` AND `+directoryValidSQL+`)`, spec.primary, spec.name).Scan(&enabled)
		if err != nil {
			return nil, err
		}
		if !enabled {
			continue
		}
		sets = append(sets, records.ReadSet{
			EntitySet: spec.entitySet, LogicalName: spec.logical, PrimaryKey: spec.primary,
			Properties: []records.ReadProperty{
				{Name: spec.primary, Kind: "Uniqueidentifier", ReadOnly: true},
				{Name: spec.name, Kind: "String", ReadOnly: true},
			},
		})
	}
	return sets, nil
}
