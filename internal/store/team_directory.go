package store

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// The fixed team projection includes no Entra claims, membership, role
// assignments or private policy columns. Also used by owner-name lookup.
const teamDirectorySource = " FROM (SELECT id AS teamid,name FROM ONLY public.group_teams) AS " + customRecordSource

// The directory's exact migration-owned opt-in and independent table
// and primary-name field authorization are shared with its direct reads.
// One bounded set-oriented query per source page, in the same snapshot.
func readTeamDirectoryNames(ctx context.Context, tx pgx.Tx, p security.Principal, ids map[string]bool) (map[string]string, error) {
	route, enabled, err := loadDirectory(ctx, tx, p, "teams")
	if errors.Is(err, records.ErrForbidden) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, nil
	}
	var secured bool
	if err = tx.QueryRow(ctx, `SELECT is_secured FROM catalog_attributes WHERE table_id=$1::uuid AND logical_name='name'`, route.tableID).Scan(&secured); err != nil {
		return nil, err
	}
	if !security.CanField(p, "teams", "name", "read", secured) {
		return nil, nil
	}
	result, err := tx.Query(ctx, "SELECT teamid::text,name"+teamDirectorySource+" WHERE teamid=ANY($1::uuid[])", slices.Sorted(maps.Keys(ids)))
	if err != nil {
		return nil, err
	}
	defer result.Close()
	out := make(map[string]string)
	for result.Next() {
		var id, name string
		if err = result.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, result.Err()
}
