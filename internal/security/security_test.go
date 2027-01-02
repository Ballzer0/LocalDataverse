package security

import "testing"

func TestRecordAuthorization(t *testing.T) {
	own := Record{OwnerID: "u", BusinessUnit: "west"}
	sibling := Record{OwnerID: "other", BusinessUnit: "east"}
	sameBU := Record{OwnerID: "other", BusinessUnit: "west"}
	descendant := Record{OwnerID: "other", BusinessUnit: "west-child", Ancestors: []string{"west", "root"}}
	team := Record{OwnerTeam: "t", BusinessUnit: "west"}
	org := Record{OrganizationOwned: true, BusinessUnit: "west"}
	shared := Record{OwnerID: "other", BusinessUnit: "east", Shared: true}
	basic := Grant{Entity: "accounts", Operation: "read", Depth: "basic", BusinessUnit: "west"}
	local := basic
	local.Depth = "local"
	deep := basic
	deep.Depth = "deep"
	global := basic
	global.Depth = "global"
	teamBasic := basic
	teamBasic.Team = "t"
	directBasic := teamBasic
	directBasic.DirectBasic = true
	invalid := basic
	invalid.Depth = "everything"
	noBU := deep
	noBU.BusinessUnit = ""
	writeGlobal := global
	writeGlobal.Operation = "write"
	cases := []struct {
		name   string
		grants []Grant
		teams  []string
		rec    Record
		want   bool
	}{
		{"deny without role", nil, nil, own, false},
		{"basic own", []Grant{basic}, nil, own, true},
		{"basic sibling", []Grant{basic}, nil, sibling, false},
		{"basic same BU", []Grant{basic}, nil, sameBU, false},
		{"basic share", []Grant{basic}, nil, shared, true},
		{"share without privilege", nil, nil, shared, false},
		{"share with unrelated privilege", []Grant{writeGlobal}, nil, shared, false},
		{"local same BU", []Grant{local}, nil, sameBU, true},
		{"local child", []Grant{local}, nil, descendant, false},
		{"deep child", []Grant{deep}, nil, descendant, true},
		{"deep unrelated BU", []Grant{deep}, nil, sibling, false},
		{"global unrelated BU", []Grant{global}, nil, sibling, true},
		{"organization rejects local", []Grant{local}, nil, org, false},
		{"organization accepts global", []Grant{global}, nil, org, true},
		{"team basic team record", []Grant{teamBasic}, []string{"t"}, team, true},
		{"team role without membership", []Grant{teamBasic}, nil, team, false},
		{"team only no direct ownership", []Grant{teamBasic}, []string{"t"}, own, false},
		{"team directs basic ownership", []Grant{directBasic}, []string{"t"}, own, true},
		{"no access via nonmember granting team", []Grant{teamBasic}, []string{"other"}, Record{OwnerTeam: "other"}, false},
		{"no borrowing ownership from unrelated group", []Grant{teamBasic}, []string{"other", "t"}, Record{OwnerTeam: "other"}, false},
		{"no borrowing scope from different operation", []Grant{basic, writeGlobal}, nil, sibling, false},
		{"invalid depth", []Grant{invalid}, nil, own, false},
		{"missing assigned BU", []Grant{noBU}, nil, own, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := Principal{ID: "u", Teams: tc.teams, Grants: tc.grants}
			if got := Can(p, "accounts", "read", tc.rec); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPrivilegeAndAdministrator(t *testing.T) {
	p := Principal{ID: "u", Grants: []Grant{{Entity: "accounts", Operation: "append", Depth: "basic", Team: "t"}}}
	if HasPrivilege(p, "accounts", "append") {
		t.Fatal("nonmember granted privilege")
	}
	p.Teams = []string{"t"}
	if !HasPrivilege(p, "accounts", "append") || HasPrivilege(p, "accounts", "appendto") || HasPrivilege(p, "contacts", "append") {
		t.Fatal("privilege is context-specific")
	}
	for _, op := range []string{"create", "read", "write", "delete", "append", "appendto", "assign", "share"} {
		if !Can(Principal{ID: "admin", Admin: true}, "contacts", op, Record{OrganizationOwned: true}) {
			t.Errorf("local administrator denied %s", op)
		}
	}
	if Can(Principal{Admin: true}, "contacts", "read", Record{}) || Can(Principal{ID: "admin", Admin: true}, "contacts", "unknown", Record{}) {
		t.Fatal("administrator bypassed missing principal or unknown operation")
	}
}

func TestFieldProfileIsAdditional(t *testing.T) {
	p := Principal{ID: "u", Fields: []FieldGrant{{Entity: "accounts", Field: "secret", Operation: "read"}}}
	if !CanField(p, "accounts", "secret", "read", true) || CanField(p, "accounts", "secret", "write", true) || CanField(p, "contacts", "secret", "read", true) {
		t.Fatal("field grant not correctly scoped")
	}
	if Can(p, "accounts", "read", Record{OwnerID: "u"}) {
		t.Fatal("field grant authorized whole record")
	}
	if !CanField(p, "accounts", "public", "read", false) || !CanField(Principal{ID: "admin", Admin: true}, "accounts", "secret", "write", true) {
		t.Fatal("unsecured or authorized administrator field access denied")
	}
}

func TestCombinedChecksDoNotBorrowAnotherRole(t *testing.T) {
	p := Principal{
		ID: "u",
		Grants: []Grant{
			{Entity: "accounts", Operation: "create", Depth: "basic"},
			{Entity: "contacts", Operation: "read", Depth: "global"},
			{Entity: "accounts", Operation: "read", Depth: "local", BusinessUnit: "north"},
			{Entity: "accounts", Operation: "write", Depth: "local", BusinessUnit: "south"},
		},
	}
	south := Record{OwnerID: "other", BusinessUnit: "south"}
	if Can(p, "accounts", "read", south) || !Can(p, "accounts", "write", south) {
		t.Fatal("cross-role/operation scope mixing")
	}
	south.Shared = true
	if Can(p, "accounts", "create", south) {
		t.Fatal("record share did not convey Create")
	}
	if Can(p, "Accounts", "read", Record{OwnerID: "u", BusinessUnit: "north"}) {
		t.Fatal("entity names must match exactly")
	}
}

func TestTeamAssignmentEligibility(t *testing.T) {
	basic := Grant{Team: "actual", Entity: "rows", Operation: "read", Depth: "basic"}
	invalid := basic
	invalid.Depth = "invalid"
	wrongTeam := basic
	wrongTeam.Team = "local-collision"
	wrongOperation := basic
	wrongOperation.Operation = "write"
	noUnit := basic
	noUnit.Depth = "local"
	for _, tc := range []struct {
		team, entity string
		grants       []Grant
		admin, want  bool
	}{
		{"actual", "rows", []Grant{basic}, false, true},
		{"actual", "rows", []Grant{wrongTeam, invalid, wrongOperation, noUnit}, false, false},
		{"actual", "rows", nil, false, false},
		{"actual", "rows", nil, true, true},
		{"", "rows", nil, true, false},
		{"actual", "", nil, true, false},
		{"actual", "other", []Grant{basic}, false, false},
	} {
		if got := CanAssignTeamOwnership(tc.team, tc.entity, tc.grants, tc.admin); got != tc.want {
			t.Fatalf("team eligibility %+v got %v", tc, got)
		}
	}
}

func TestTeamDirectionalRecipientEligibility(t *testing.T) {
	for _, op := range []string{"append", "appendto"} {
		grant := Grant{Team: "mapped", Entity: "rows", Operation: op, Depth: "basic"}
		other := "append"
		if op == "append" {
			other = "appendto"
		}
		if !TeamHasPrivilege("mapped", "rows", op, []Grant{grant}, false) ||
			TeamHasPrivilege("mapped", "rows", other, []Grant{grant}, false) ||
			TeamHasPrivilege("collision", "rows", op, []Grant{grant}, false) ||
			TeamHasPrivilege("mapped", "other", op, []Grant{grant}, false) ||
			TeamHasPrivilege("mapped", "rows", "share", nil, true) {
			t.Fatalf("team directional privilege %s", op)
		}
	}
}
