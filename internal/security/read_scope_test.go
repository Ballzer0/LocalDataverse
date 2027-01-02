package security

import (
	"slices"
	"testing"
)

// Can is the existing per-record policy oracle; the new set-oriented scope
// must agree on every record before compiling it to SQL.
func TestRowScopesMatchPerRecordPolicy(t *testing.T) {
	var grants []Grant
	for _, depth := range []string{"basic", "local", "deep", "global", "invalid"} {
		for _, team := range []string{"", "a", "b", "nonmember"} {
			for _, direct := range []bool{false, true} {
				for _, bu := range []string{"", "west", "east"} {
					grants = append(grants, Grant{Entity: "rows", Operation: "read", Depth: depth, Team: team, DirectBasic: direct, BusinessUnit: bu})
				}
			}
		}
	}
	records := []Record{{OrganizationOwned: true}}
	for _, owner := range []string{"u", "other", ""} {
		for _, team := range []string{"", "a", "b", "nonmember"} {
			for _, bu := range []string{"west", "east", "child", "outside"} {
				r := Record{OwnerID: owner, OwnerTeam: team, BusinessUnit: bu}
				if bu == "child" {
					r.Ancestors = []string{"west"}
				}
				records = append(records, r)
				r.Shared = true
				records = append(records, r)
			}
		}
	}
	allowed := func(p Principal, s RowScope, r Record) bool {
		if !s.Granted {
			return false
		}
		if s.Global {
			return true
		}
		if r.OrganizationOwned {
			return false
		}
		if s.ShareOperation != "" && r.Shared || s.Own && r.OwnerID == p.ID || slices.Contains(s.OwnerTeams, r.OwnerTeam) || slices.Contains(s.LocalUnits, r.BusinessUnit) || slices.Contains(s.DeepUnits, r.BusinessUnit) {
			return true
		}
		for _, bu := range r.Ancestors {
			if slices.Contains(s.DeepUnits, bu) {
				return true
			}
		}
		return false
	}
	matrix := func(p Principal) {
		t.Helper()
		for _, operation := range []string{"read", "delete", "write", "assign", "append", "appendto"} {
			s := ScopeForRead(p, "rows")
			if operation == "delete" {
				s = ScopeForDelete(p, "rows")
			} else if operation == "write" {
				s = ScopeForWrite(p, "rows")
			} else if operation == "assign" {
				s = ScopeForAssign(p, "rows")
			} else if operation == "append" {
				s = ScopeForAppend(p, "rows")
			} else if operation == "appendto" {
				s = ScopeForAppendTo(p, "rows")
			}
			if s.Granted != HasPrivilege(p, "rows", operation) {
				t.Fatalf("grant mismatch: %+v", p)
			}
			for _, r := range records {
				if operation != "read" {
					r.Shared = false
				}
				if allowed(p, s, r) != Can(p, "rows", operation, r) {
					t.Fatalf("scope mismatch p=%+v r=%+v scope=%+v", p, r, s)
				}
			}
		}
	}
	for i, g := range grants {
		matrix(Principal{ID: "u", Teams: []string{"a", "b"}, Grants: []Grant{g, {Entity: "other", Operation: "read", Depth: "global"}, {Entity: "rows", Operation: "write", Depth: "global"}}})
		matrix(Principal{ID: "u", Teams: []string{"a"}, Grants: []Grant{g, grants[(i+17)%len(grants)]}})
		d := g
		d.Operation = "delete"
		matrix(Principal{ID: "u", Teams: []string{"a", "b"}, Grants: []Grant{g, d, {Entity: "rows", Operation: "read", Depth: "global"}}})
		w := g
		w.Operation = "write"
		matrix(Principal{ID: "u", Teams: []string{"a", "b"}, Grants: []Grant{g, w, {Entity: "rows", Operation: "read", Depth: "global"}}})
		a := g
		a.Operation = "assign"
		matrix(Principal{ID: "u", Teams: []string{"a", "b"}, Grants: []Grant{a, {Entity: "rows", Operation: "read", Depth: "global"}, {Entity: "rows", Operation: "write", Depth: "global"}}})
		for _, op := range []string{"append", "appendto"} {
			d := g
			d.Operation = op
			matrix(Principal{ID: "u", Teams: []string{"a", "b"}, Grants: []Grant{d, {Entity: "rows", Operation: "read", Depth: "global"}, {Entity: "rows", Operation: "write", Depth: "global"}}})
		}

	}
	matrix(Principal{ID: "u", Admin: true})
	matrix(Principal{Admin: true})
	matrix(Principal{ID: "u"})
}

// The scalar-only scope can consume a matching Write fact, never one
// for Read. Team-only Basic retains its existing conservative semantics.
func TestScalarWriteShareScope(t *testing.T) {
	for _, tc := range []struct {
		team                 string
		direct, member, want bool
	}{
		{"", false, false, true}, {"t", false, true, false}, {"t", true, true, true}, {"t", true, false, false},
	} {
		p := Principal{ID: "u", Grants: []Grant{{Entity: "rows", Operation: "write", Depth: "basic", Team: tc.team, DirectBasic: tc.direct}}}
		if tc.member {
			p.Teams = []string{"t"}
		}
		got := ScopeForScalarWrite(p, "rows")
		if (got.ShareOperation == "write") != tc.want || got.ShareOperation == "read" || ScopeForWrite(p, "rows").ShareOperation != "" || ScopeForRead(p, "rows").ShareOperation != "" {
			t.Fatalf("invalid share scope %+v %+v", tc, got)
		}
	}
}

func TestTrackedDeleteShareScope(t *testing.T) {
	for _, tc := range []struct {
		team                 string
		direct, member, want bool
	}{
		{"", false, false, true}, {"t", false, true, false}, {"t", true, true, true}, {"t", true, false, false},
	} {
		p := Principal{ID: "u", Grants: []Grant{{Entity: "rows", Operation: "delete", Depth: "basic", Team: tc.team, DirectBasic: tc.direct}}}
		if tc.member {
			p.Teams = []string{"t"}
		}
		got := ScopeForSharedDelete(p, "rows")
		if (got.ShareOperation == "delete") != tc.want || ScopeForDelete(p, "rows").ShareOperation != "" || ScopeForScalarWrite(p, "rows").ShareOperation != "" || ScopeForRead(p, "rows").ShareOperation != "" {
			t.Fatalf("invalid Delete share scope %+v %+v", tc, got)
		}
	}
}

func TestTrackedAssignShareScope(t *testing.T) {
	for _, tc := range []struct {
		team                 string
		direct, member, want bool
	}{
		{"", false, false, true}, {"t", false, true, false}, {"t", true, true, true}, {"t", true, false, false},
	} {
		p := Principal{ID: "u", Grants: []Grant{{Entity: "rows", Operation: "assign", Depth: "basic", Team: tc.team, DirectBasic: tc.direct}}}
		if tc.member {
			p.Teams = []string{"t"}
		}
		got := ScopeForSharedAssign(p, "rows")
		if (got.ShareOperation == "assign") != tc.want || ScopeForAssign(p, "rows").ShareOperation != "" || ScopeForScalarWrite(p, "rows").ShareOperation != "" || ScopeForRead(p, "rows").ShareOperation != "" || ScopeForShare(p, "rows").ShareOperation != "" {
			t.Fatalf("invalid Assign share scope %+v %+v", tc, got)
		}
	}
}

func TestTrackedDirectionalShareScopes(t *testing.T) {
	for _, op := range []string{"append", "appendto"} {
		for _, tc := range []struct {
			team                 string
			direct, member, want bool
		}{{"", false, false, true}, {"t", false, true, false}, {"t", true, true, true}, {"t", true, false, false}} {
			p := Principal{ID: "u", Grants: []Grant{{Entity: "rows", Operation: op, Depth: "basic", Team: tc.team, DirectBasic: tc.direct}}}
			if tc.member {
				p.Teams = []string{"t"}
			}
			a, b := ScopeForSharedAppend(p, "rows"), ScopeForSharedAppendTo(p, "rows")
			got, other := a, b
			if op == "appendto" {
				got, other = b, a
			}
			if (got.ShareOperation == op) != tc.want || other.ShareOperation != "" || ScopeForAppend(p, "rows").ShareOperation != "" || ScopeForAppendTo(p, "rows").ShareOperation != "" || ScopeForWrite(p, "rows").ShareOperation != "" {
				t.Fatalf("scope %s %+v %+v %+v", op, tc, got, other)
			}
		}
	}
}
