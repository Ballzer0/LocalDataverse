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

// Resolve only the GUIDs already returned in the authorized source page.
// Both source ownership type and source-field visibility matter: a
// systemuser with the same UUID as a team must never acquire its label,
// and a denied ownerid is not inferred from another ownership property.
func addTeamOwnershipFormattedValues(ctx context.Context, tx pgx.Tx, p security.Principal, projected []customColumn, rows []records.Record, ownerTypes []string) error {
	var ownerProjected, teamProjected bool
	for _, c := range projected {
		if !c.isOwnershipProperty() {
			continue
		}
		ownerProjected = ownerProjected || c.name == "ownerid"
		teamProjected = teamProjected || c.name == "owningteam"
	}
	if !ownerProjected && !teamProjected {
		return nil
	}
	if ownerProjected && len(ownerTypes) < len(rows) {
		return fmt.Errorf("missing projected owner type")
	}
	type annotation struct {
		row       int
		field, id string
	}
	ids := make(map[string]bool)
	var wanted []annotation
	for i, row := range rows {
		for _, candidate := range []struct {
			field    string
			eligible bool
		}{
			{"_ownerid_value", ownerProjected && ownerTypes[i] == "team"},
			{"_owningteam_value", teamProjected},
		} {
			if !candidate.eligible || row.Values[candidate.field].IsNull() {
				continue
			}
			id, ok := row.Values[candidate.field].Text()
			if !ok || !validCustomGUID(id) {
				return fmt.Errorf("invalid projected team ownership GUID")
			}
			ids[id] = true
			wanted = append(wanted, annotation{i, candidate.field, id})
		}
	}
	if len(ids) == 0 {
		return nil
	}
	labels, err := readTeamDirectoryNames(ctx, tx, p, ids)
	if err != nil {
		return err
	}
	for _, a := range wanted {
		if name, ok := labels[a.id]; ok {
			if rows[a.row].Formatted == nil {
				rows[a.row].Formatted = make(map[string]string)
			}
			rows[a.row].Formatted[a.field] = name
		}
	}
	return nil
}

// The directory's exact migration-owned opt-in and independent table
// and primary-name field authorization are shared with its direct reads.
// One bounded set-oriented query per source page, in the same snapshot.
func readTeamDirectoryNames(ctx context.Context, tx pgx.Tx, p security.Principal, ids map[string]bool) (map[string]string, error) {
	route, enabled, err := loadTeamDirectory(ctx, tx, p, "teams")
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
