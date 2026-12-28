package security

// ReadScope is the union of independent, applicable Read grants. SQL callers
// can use it to restrict rows before counts, ordering and pagination. An
// owner-team-only grant must never lend its scope to another team or record
// owned by the caller. Shared permits matching operation-specific sharing
// facts, but never by itself supplies a table privilege.
type ReadScope struct {
	Granted, Global, Own, Shared      bool
	LocalUnits, DeepUnits, OwnerTeams []string
}

func ScopeForRead(p Principal, entity string) ReadScope {
	var s ReadScope
	if p.ID == "" || entity == "" {
		return s
	}
	if p.Admin {
		return ReadScope{Granted: true, Global: true}
	}
	local, deep, teams := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, g := range p.Grants {
		if !applies(p, g, entity, "read") {
			continue
		}
		s.Granted = true
		if g.Depth == "global" {
			return ReadScope{Granted: true, Global: true}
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
			s.Shared = true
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
