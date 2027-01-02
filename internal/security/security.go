// Package security evaluates platform-local privileges. Callers must authenticate,
// load trusted assignments, and construct record scope for the requested operation.
package security

import "slices"

type Principal struct {
	ID           string
	UILanguageID int
	Teams        []string
	Grants       []Grant
	Fields       []FieldGrant
	Admin        bool
}
type Grant struct {
	Entity, Operation, Depth, BusinessUnit, Team string
	DirectBasic                                  bool
}

// FieldGrant is a pre-resolved active field-profile grant (direct or via team).
type FieldGrant struct{ Entity, Field, Operation string }

// Shared is operation-specific and must be evaluated by the caller against active principals.
type Record struct {
	OwnerID, OwnerTeam, BusinessUnit string
	Ancestors                        []string
	Shared                           bool
	OrganizationOwned                bool
}

func operationValid(op string) bool {
	switch op {
	case "create", "read", "write", "delete", "append", "appendto", "assign", "share":
		return true
	}
	return false
}

func applies(p Principal, g Grant, entity, op string) bool {
	if g.Entity != entity || g.Operation != op || (g.Team != "" && !slices.Contains(p.Teams, g.Team)) {
		return false
	}
	return validGrantDepth(g)
}

func validGrantDepth(g Grant) bool {
	switch g.Depth {
	case "basic", "global":
		return true
	case "local", "deep":
		return g.BusinessUnit != ""
	}
	return false
}

func HasPrivilege(p Principal, entity, op string) bool {
	if p.ID == "" || entity == "" || !operationValid(op) {
		return false
	}
	if p.Admin {
		return true
	}
	for _, g := range p.Grants {
		if applies(p, g, entity, op) {
			return true
		}
	}
	return false
}

func Can(p Principal, entity, op string, rec Record) bool {
	if p.ID == "" || entity == "" || !operationValid(op) {
		return false
	}
	if p.Admin {
		return true
	}
	for _, g := range p.Grants {
		if !applies(p, g, entity, op) {
			continue
		}
		if g.Depth == "global" {
			return true
		}
		if rec.OrganizationOwned {
			continue
		}
		if g.Depth == "local" && g.BusinessUnit == rec.BusinessUnit {
			return true
		}
		if g.Depth == "deep" && (g.BusinessUnit == rec.BusinessUnit || slices.Contains(rec.Ancestors, g.BusinessUnit)) {
			return true
		}
		if rec.Shared && op != "create" && (g.Team == "" || g.DirectBasic) {
			return true
		}
		if rec.OwnerID == p.ID && (g.Team == "" || g.DirectBasic) {
			return true
		}
		if rec.OwnerTeam != "" && slices.Contains(p.Teams, rec.OwnerTeam) && (g.Team == "" || g.Team == rec.OwnerTeam) {
			return true
		}
	}
	return false
}

// CanAssignTeamOwnership checks the recipient's own role eligibility,
// not any hypothetical authenticated principal or member's user grants.
// The caller must resolve the active registry identity and only its roles.
func CanAssignTeamOwnership(team, entity string, grants []Grant, admin bool) bool {
	return TeamHasPrivilege(team, entity, "read", grants, admin)
}

// TeamHasPrivilege checks only the specified team’s independently proven roles.
func TeamHasPrivilege(team, entity, operation string, grants []Grant, admin bool) bool {
	if team == "" || entity == "" || (operation != "read" && operation != "write" && operation != "delete" && operation != "assign" && operation != "append" && operation != "appendto") {
		return false
	}
	if admin {
		return true
	}
	for _, g := range grants {
		if g.Team == team && g.Entity == entity && g.Operation == operation && validGrantDepth(g) {
			return true
		}
	}
	return false
}

// CanField evaluates field-level access only; also call Can for the record.
func CanField(p Principal, entity, field, op string, secured bool) bool {
	if p.ID == "" || entity == "" || field == "" || (op != "read" && op != "write" && op != "create") {
		return false
	}
	if p.Admin || !secured {
		return true
	}
	for _, g := range p.Fields {
		if g.Entity == entity && g.Field == field && g.Operation == op {
			return true
		}
	}
	return false
}
