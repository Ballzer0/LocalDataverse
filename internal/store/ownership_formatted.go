package store

import (
	"context"
	"fmt"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// Resolve only the GUIDs already returned in the authorized source page.
// Both source ownership type and source-field visibility matter. Separate
// target batches prevent a same-UUID user or team from supplying the other
// identity's name, even when one directory grant is absent.
func addOwnershipFormattedValues(ctx context.Context, tx pgx.Tx, p security.Principal, projected []customColumn, rows []records.Record, ownerTypes []string) error {
	type annotation struct {
		row       int
		field, id string
	}
	type nameBatch struct {
		ids    map[string]bool
		wanted []annotation
	}
	batches := make(map[string]*nameBatch)
	for _, column := range projected {
		if !column.isOwnershipProperty() {
			continue
		}
		if column.name == "ownerid" && len(ownerTypes) < len(rows) {
			return fmt.Errorf("missing projected owner type")
		}
		wire := column.wireName()
		for i, row := range rows {
			value := row.Values[wire]
			if value.IsNull() {
				continue
			}
			var set string
			switch column.name {
			case "ownerid":
				switch ownerTypes[i] {
				case "team":
					set = "teams"
				case "systemuser":
					set = "systemusers"
				default:
					return fmt.Errorf("invalid projected owner type")
				}
			case "owningteam":
				set = "teams"
			case "owninguser":
				set = "systemusers"
			case "owningbusinessunit":
				set = "businessunits"
			default:
				continue
			}
			id, ok := value.Text()
			if !ok || !validCustomGUID(id) {
				return fmt.Errorf("invalid projected ownership GUID")
			}
			batch := batches[set]
			if batch == nil {
				batch = &nameBatch{ids: make(map[string]bool)}
				batches[set] = batch
			}
			batch.ids[id] = true
			batch.wanted = append(batch.wanted, annotation{i, wire, id})
		}
	}
	// At most one bounded set query per actual target kind and page;
	// neither an unauthorized field nor a lookahead row enters a batch.
	for _, set := range []string{"teams", "systemusers", "businessunits"} {
		batch := batches[set]
		if batch == nil {
			continue
		}
		labels, err := readDirectoryNames(ctx, tx, p, set, batch.ids)
		if err != nil {
			return err
		}
		for _, a := range batch.wanted {
			if name, ok := labels[a.id]; ok {
				if rows[a.row].Formatted == nil {
					rows[a.row].Formatted = make(map[string]string)
				}
				rows[a.row].Formatted[a.field] = name
			}
		}
	}
	return nil
}
