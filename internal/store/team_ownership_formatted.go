package store

import (
	"context"
	"fmt"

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
