package security

// RowScope is the union of independent, applicable operation grants. SQL callers
// can use it to restrict rows before counts, ordering and pagination. An
// owner-team-only grant must never lend its scope to another team or record
// owned by the caller. ShareOperation identifies the exact operation-specific sharing
// facts, but never by itself supplies a table privilege.
type RowScope struct {
	Granted, Global, Own              bool
	ShareOperation                    string
	LocalUnits, DeepUnits, OwnerTeams []string
}

func ScopeForRead(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "read", true)
}

// Ordinary Delete scope cannot derive privileges from a share. It is also
// the conservative delegation scope for DeleteAccess grants.
func ScopeForDelete(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "delete", false)
}

// ScopeForSharedDelete consumes only an exact tracked Delete fact, after
// the store has established a separately opted-in safe physical delete route.
func ScopeForSharedDelete(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "delete", true)
}

// Assignment and other non-scalar write dependencies remain scoped
// to ordinary Write grants. A scalar share cannot authorize them.
func ScopeForWrite(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "write", false)
}

// ScopeForScalarWrite permits exact Write shares only on opted-in scalar
// update paths. The ordinary table-level Write grant is still required.
func ScopeForScalarWrite(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "write", true)
}

// Assignment needs an independent Assign row scope; a Read share
// cannot supply it. The mutation separately requires Read and Write.
func ScopeForAssign(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "assign", false)
}

// ScopeForSharedAssign is used only for the independently opted-in
// tracked owner assignment path. Ordinary Read and nonshared Write
// dependencies still apply, and it must never authorize delegation.
func ScopeForSharedAssign(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "assign", true)
}

// Ordinary directional scopes never derive rights from shares.
// A Read or scalar Write share cannot supply Append or AppendTo.
func ScopeForAppend(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "append", false)
}

func ScopeForAppendTo(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "appendto", false)
}

// Shared directional scopes are confined to separately opted-in tracked
// relationship endpoints. Neither implies the other or ordinary Write.
func ScopeForSharedAppend(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "append", true)
}

func ScopeForSharedAppendTo(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "appendto", true)
}

// Sharing needs an independent Share scope, never a read-share-derived
// Share entitlement. The mutation separately checks source Read.
func ScopeForShare(p Principal, entity string) RowScope {
	return scopeForOperation(p, entity, "share", false)
}

func scopeForOperation(p Principal, entity, operation string, allowShares bool) RowScope {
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
			if allowShares {
				s.ShareOperation = operation
			}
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
