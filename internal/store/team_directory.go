package store

import (
	"context"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// The directory is deliberately not a record_data route. Its native SQL
// projection contains only the two supported Dataverse properties, never
// Entra claims, membership, role assignments or private policy columns.
const teamDirectorySource = " FROM (SELECT id AS teamid,name FROM ONLY public.group_teams) AS " + customRecordSource

// Both the service model and execution validate the same fixed migration
// metadata. Incompatible or overlapping native routes fail closed.
const teamDirectoryValidSQL = `NOT EXISTS(SELECT 1 FROM catalog_record_routes r WHERE r.table_id=t.id)
    AND (SELECT count(*) FROM catalog_attributes a WHERE a.table_id=t.id)=2
    AND EXISTS(SELECT 1 FROM catalog_attributes a WHERE a.table_id=t.id
        AND a.logical_name='teamid' AND a.attribute_type='Uniqueidentifier'
        AND a.is_primary_id AND NOT a.is_secured)
    AND EXISTS(SELECT 1 FROM catalog_attributes a WHERE a.table_id=t.id
        AND a.logical_name='name' AND a.attribute_type='String' AND NOT a.is_primary_id)
    AND NOT EXISTS(SELECT 1 FROM catalog_attributes a WHERE a.table_id=t.id
        AND (a.allow_custom_create OR a.allow_custom_update OR a.allow_lookup_property_read
             OR a.allow_multiselect_read OR a.allow_ownership_property_read))`

// No caller-supplied relation/field mapping is ever used here. Only direct
// reads use this loader; alternate addresses and navigation retain their
// existing native-route requirements.
func loadTeamDirectory(ctx context.Context, tx pgx.Tx, p security.Principal, entitySet string) (customRoute, bool, error) {
	if entitySet != "teams" {
		return customRoute{}, false, nil
	}
	var route customRoute
	var valid bool
	err := tx.QueryRow(ctx, `SELECT t.id::text,`+teamDirectoryValidSQL+`
        FROM catalog_tables t WHERE t.allow_team_directory_read`).Scan(&route.tableID, &valid)
	if err == pgx.ErrNoRows {
		return customRoute{}, false, nil
	}
	if err != nil {
		return customRoute{}, true, err
	}
	if !security.Can(p, "teams", "read", security.Record{OrganizationOwned: true}) {
		return customRoute{}, true, records.ErrForbidden
	}
	if !valid {
		return customRoute{}, true, fmt.Errorf("invalid team directory catalog")
	}
	route.primary = "teamid"
	route.teamDirectory = true
	return route, true, nil
}

func appendTeamDirectoryReadSet(ctx context.Context, tx pgx.Tx, sets []records.ReadSet) ([]records.ReadSet, error) {
	var enabled bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_tables t
        WHERE t.allow_team_directory_read AND `+teamDirectoryValidSQL+`)`).Scan(&enabled)
	if err != nil || !enabled {
		return sets, err
	}
	return append(sets, records.ReadSet{
		EntitySet: "teams", LogicalName: "team", PrimaryKey: "teamid",
		Properties: []records.ReadProperty{
			{Name: "teamid", Kind: "Uniqueidentifier", ReadOnly: true},
			{Name: "name", Kind: "String", ReadOnly: true},
		},
	}), nil
}
