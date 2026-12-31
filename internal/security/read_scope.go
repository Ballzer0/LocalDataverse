package security

// RowScope is the union of independent, applicable operation grants. SQL callers
// can use it to restrict rows before counts, ordering and pagination. An
// owner-team-only grant must never lend its scope to another team or record
// owned by the caller. Shared permits matching operation-specific sharing
// facts, but never by itself supplies a table privilege.
type RowScope struct {
	Granted, Global, Own, Shared      bool
	LocalUnits, DeepUnits, OwnerTeams []string
}

func ScopeForRead(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "read")
}

// Delete has no share facts yet. A read share must never become a delete
// grant, even when the caller separately holds table-level Delete.
func ScopeForDelete(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "delete")
}

// Write shares are not modeled yet. Read shares cannot authorize changes.
func ScopeForWrite(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "write")
}

// Assignment needs an independent Assign row scope; a Read share
// cannot supply it. The mutation separately requires Read and Write.
func ScopeForAssign(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "assign")
}

// Sharing needs an independent Share scope, never a read-share-derived
// Share entitlement. The mutation separately checks source Read.
func ScopeForShare(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "share")
}

func scopeForOperation(p Principal, entity, operation string) RowScope {
	var s RowScope
	if p.ID == "" || entity == "" {
		return s
	}
	if p.Admin {
		return RowScope{Granted: true, Global: true}
	}
	local, deep, teams := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, g := range p.Grants {
		if !applies(p, g, entity, operation) {
			continue
		}
		s.Granted = true
		if g.Depth == "global" {
			return RowScope{Granted: true, Global: true}
		}
		if g.Depth == "local" && !local[g.BusinessUnit] {
			s.LocalUnits = append(s.LocalUnits, g.BusinessUnit)
			local[g.BusinessUnit] = true
		}
		if g.Depth == "deep" && !deep[g.BusinessUnit] {
			s.DeepUnits = append(s.DeepUnits, g.BusinessUnit)
			deep[g.BusinessUnit] = true
		}
		if g.Team == "" || g.DirectBasic {
			s.Own = true
			s.Shared = operation == "read"
		}
		for _, team := range p.Teams {
			if team != "" && (g.Team == "" || g.Team == team) && !teams[team] {
				s.OwnerTeams = append(s.OwnerTeams, team)
				teams[team] = true
			}
		}
	}
	return s
}
