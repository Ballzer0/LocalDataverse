package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

func testOwnedUserReadShare(t *testing.T, ctx context.Context, operator, runtime *Store, bu, row string) {
	t.Helper()
	const recipient = "7a0a4321-cb72-42c8-9c03-dbafa4123039"
	const recRole = "lifecycle-share-recipient"
	const absent = "7a0a4321-cb72-42c8-9c03-dbafa4123099"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO principals(id,business_unit) VALUES($1,$2)`, recipient, bu)
	exec(`INSERT INTO roles(id) VALUES($1)`, recRole)
	exec(`INSERT INTO principal_roles VALUES($1,$2)`, recipient, recRole)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3`, lifecycleTableID, row, recipient)
		exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=false WHERE table_id=$1`, lifecycleTableID)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='share'`, lifecycleRole, lifecycleSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1`, recRole)
		exec(`DELETE FROM principal_roles WHERE role_id=$1`, recRole)
		exec(`DELETE FROM roles WHERE id=$1`, recRole)
		exec(`DELETE FROM principals WHERE id=$1`, recipient)
	}()
	principal := func(id string) security.Principal {
		t.Helper()
		var groups []string
		if id == lifecycleReaderID {
			groups = []string{"7a0a4321-cb72-42c8-9c03-dbafa4123033"}
		}
		p, err := runtime.Principal(ctx, id, groups)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	source := records.RecordReference{EntitySet: lifecycleSet, ID: row}
	to := records.RecordReference{EntitySet: "systemusers", ID: recipient}
	m := records.CustomMutation{GrantShare: &records.ShareGrant{Rights: records.ShareRead, ShareTarget: records.ShareTarget{Source: source, Recipient: to}}}
	apply := func(p security.Principal, ch ...records.CustomMutation) error {
		t.Helper()
		_, _, err := runtime.ApplyCustomMutations(ctx, p, ch)
		return err
	}
	expect := func(got, want error) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Fatalf("share error %v, want %v", got, want)
		}
	}
	count := func(want int) {
		t.Helper()
		var actual int
		err := operator.pool.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3`, lifecycleTableID, row, recipient).Scan(&actual)
		if err != nil || actual != want {
			t.Fatalf("shares %d, want %d: %v", actual, want, err)
		}
	}
	var generation string
	if err := operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, row).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	probeHelper := func(table, id, gen, user string) {
		t.Helper()
		var granted bool
		err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.grant_owned_user_read_share($1,$2,$3,$4)`, table, id, gen, user).Scan(&granted)
		if err != nil || granted {
			t.Fatalf("narrow helper accepted mismatched identity %t %v", granted, err)
		}
	}
	expect(apply(principal(lifecycleReaderID), m), records.ErrNotFound)
	probeHelper(lifecycleTableID, row, generation, recipient)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=true WHERE table_id=$1`, lifecycleTableID)
	expect(apply(principal(lifecycleReaderID), m), records.ErrForbidden)
	exec(`INSERT INTO role_grants VALUES($1,$2,'share','basic')`, lifecycleRole, lifecycleSet)
	p := principal(lifecycleReaderID)
	noRead := p
	noRead.Grants = nil
	for _, grant := range p.Grants {
		if grant.Entity != lifecycleSet || grant.Operation != "read" {
			noRead.Grants = append(noRead.Grants, grant)
		}
	}
	expect(apply(noRead, m), records.ErrForbidden)
	noDirectory := p
	noDirectory.Grants = nil
	for _, grant := range p.Grants {
		if grant.Entity != "systemusers" || grant.Operation != "read" {
			noDirectory.Grants = append(noDirectory.Grants, grant)
		}
	}
	expect(apply(p, m), records.ErrForbidden) // no recipient Read
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic'),($1,$2,'write','basic'),($1,$2,'share','basic'),($1,'systemusers','read','global')`, recRole, lifecycleSet)
	rec := principal(recipient)
	expect(apply(noDirectory, m), records.ErrForbidden)
	wrongKind := records.CustomMutation{GrantShare: &records.ShareGrant{Rights: records.ShareRead, ShareTarget: records.ShareTarget{Source: source, Recipient: records.RecordReference{EntitySet: "teams", ID: recipient}}}}
	expect(apply(p, wrongKind), records.ErrNotFound) // team route opt-in is independent
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID)
	exec(`UPDATE record_data.runtime_lifecycle_rows SET note='private share fixture' WHERE id=$1`, row)
	if _, err := runtime.CustomRecord(ctx, rec, lifecycleSet, row, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("unshared row visible: %v", err)
	}
	probeHelper(lifecycleTableID, row, absent, recipient)
	probeHelper(absent, row, generation, recipient)
	probeHelper(lifecycleTableID, row, generation, absent)
	exec(`UPDATE principals SET active=false WHERE id=$1`, recipient)
	expect(apply(p, m), records.ErrForbidden)
	probeHelper(lifecycleTableID, row, generation, recipient)
	exec(`UPDATE principals SET active=true WHERE id=$1`, recipient)
	bad := records.CustomMutation{GrantShare: &records.ShareGrant{Rights: records.ShareRead, ShareTarget: records.ShareTarget{Source: records.RecordReference{EntitySet: lifecycleSet, ID: absent}, Recipient: to}}}
	expect(apply(p, m, bad), records.ErrNotFound)
	count(0)
	// Strong source rights are independent; actual recipient Read does
	// not permit sharing the row back under a Basic.Share grant.
	expect(apply(rec, m), records.ErrNotFound)
	// Union validation rejects attempts to hide a second operation.
	combined := m
	combined.Delete = &records.RecordDelete{Source: source}
	expect(apply(p, combined), records.ErrInvalidUpdate)
	// Concurrent exact same grants must converge on a single share.
	start := make(chan struct{})
	out := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, _, err := runtime.ApplyCustomMutations(ctx, p, []records.CustomMutation{m})
			out <- err
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		expect(<-out, nil)
	}
	count(1)
	shared, err := runtime.CustomRecord(ctx, rec, lifecycleSet, row, nil)
	if err != nil {
		t.Fatalf("recipient could not read shared row %v", err)
	}
	if _, present := shared.Values["note"]; present {
		t.Fatal("read share disclosed independently secured field")
	}
	expect(apply(rec, m), records.ErrNotFound)
	expect(runtime.UpdateCustomRecord(ctx, rec, lifecycleSet, row, records.RecordUpdate{Fields: map[string]records.Scalar{"title": records.TextValue("not authorized")}, ConditionalPatch: true}, nil), records.ErrNotFound)
	// No direct read entitlement is manufactured when roles are revoked.
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, recRole, lifecycleSet)
	if _, err := runtime.CustomRecord(ctx, principal(recipient), lifecycleSet, row, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("revoked read privilege retained via share %v", err)
	}
	count(1)
	// The record and its generation are still unchanged.
	var actual string
	if err := operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, row).Scan(&actual); err != nil || actual != generation {
		t.Fatalf("share changed incarnation %s %v", actual, err)
	}
	// Delete/recreate the exact GUID. The former generation cannot be
	// resurrected by a delayed privileged helper call, even after the
	// recipient gets its ordinary table privilege back.
	exec(`DELETE FROM record_data.runtime_lifecycle_rows WHERE id=$1`, row)
	count(0)
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) VALUES($1,'legacy',$2,$3)`, row, lifecycleReaderID, bu)
	probeHelper(lifecycleTableID, row, generation, recipient)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, recRole, lifecycleSet)
	if _, err := runtime.CustomRecord(ctx, principal(recipient), lifecycleSet, row, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("reused GUID inherited share %v", err)
	}
	count(0)
}

func testOwnedTeamReadShare(t *testing.T, ctx context.Context, operator, runtime *Store, bu, row, team, group, sourceGroup string) {
	t.Helper()
	const member = "7a0a4321-cb72-42c8-9c03-dbafa4123040"
	const role = "lifecycle-team-share-member"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO principals(id,business_unit) VALUES($1,$2),($3,$2)`, member, bu, team)
	exec(`INSERT INTO roles(id) VALUES($1)`, role)
	exec(`INSERT INTO principal_roles VALUES($1,$2),($3,$2)`, member, role, team)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic'),($1,$2,'write','basic')`, role, lifecycleSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'share','basic')`, lifecycleRole, lifecycleSet)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3`, lifecycleTableID, row, team)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_team_read=false WHERE table_id=$1`, lifecycleTableID)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='share'`, lifecycleRole, lifecycleSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1`, role)
		exec(`DELETE FROM principal_roles WHERE role_id=$1`, role)
		exec(`DELETE FROM roles WHERE id=$1`, role)
		exec(`DELETE FROM principals WHERE id IN ($1,$2)`, member, team)
		exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID)
	}()
	source, err := runtime.Principal(ctx, lifecycleReaderID, []string{sourceGroup})
	if err != nil {
		t.Fatal(err)
	}
	m := records.CustomMutation{GrantShare: &records.ShareGrant{Rights: records.ShareRead, ShareTarget: records.ShareTarget{Source: records.RecordReference{EntitySet: lifecycleSet, ID: row}, Recipient: records.RecordReference{EntitySet: "teams", ID: team}}}}
	apply := func(want error) {
		t.Helper()
		_, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{m})
		if !errors.Is(err, want) {
			t.Fatalf("team share %v want %v", err, want)
		}
	}
	apply(records.ErrNotFound)
	var generation string
	if err := operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, row).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	// Actual restricted service cannot create a share for a stale generation,
	// nonexistent local team (including the raw Entra ID) or disabled route.
	probe := func(gen, recipient string) {
		t.Helper()
		var granted bool
		if err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.grant_owned_team_read_share($1,$2,$3,$4)`, lifecycleTableID, row, gen, recipient).Scan(&granted); err != nil || granted {
			t.Fatalf("invalid helper share %t %v", granted, err)
		}
	}
	probe(generation, team) // disabled route despite otherwise valid tuple
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_team_read=true WHERE table_id=$1`, lifecycleTableID)
	probe(member, team)
	probe(generation, group)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, team)
	probe(generation, team)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, team)
	// Source is owned by the caller. Group-only Basic does not grant
	// personal ownership scope, so enable validated direct-Basic inheritance.
	exec(`UPDATE group_roles SET direct_basic=true WHERE group_id=$1 AND role_id=$2`, sourceGroup, lifecycleRole)
	defer exec(`UPDATE group_roles SET direct_basic=false WHERE group_id=$1 AND role_id=$2`, sourceGroup, lifecycleRole)
	source, err = runtime.Principal(ctx, lifecycleReaderID, []string{sourceGroup})
	if err != nil {
		t.Fatal(err)
	}
	read := func(groups []string, want error) {
		t.Helper()
		p, err := runtime.Principal(ctx, member, groups)
		if err != nil {
			t.Fatal(err)
		}
		_, err = runtime.CustomRecord(ctx, p, lifecycleSet, row, nil)
		if !errors.Is(err, want) {
			t.Fatalf("member share read %v want %v", err, want)
		}
	}
	read([]string{group}, records.ErrNotFound)
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID)
	exec(`UPDATE record_data.runtime_lifecycle_rows SET note='team share private fixture' WHERE id=$1`, row)
	bad := m
	bad.GrantShare = &records.ShareGrant{Rights: records.ShareRead, ShareTarget: records.ShareTarget{Source: records.RecordReference{EntitySet: lifecycleSet, ID: member}, Recipient: m.GrantShare.Recipient}}
	if _, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{m, bad}); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("failed team share changeset %v", err)
	}
	read([]string{group}, records.ErrNotFound)
	apply(nil)
	apply(nil)
	read([]string{group}, nil)
	read(nil, records.ErrNotFound)
	read([]string{team}, records.ErrNotFound)
	var count int
	if err := operator.pool.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND grantee_is_team AND operation='read' AND lifecycle_generation=$4`, lifecycleTableID, row, team, generation).Scan(&count); err != nil || count != 1 {
		t.Fatalf("team share count %d %v", count, err)
	}
	// A systemuser with the exact same GUID is not the team grantee.
	collision, err := runtime.Principal(ctx, team, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.CustomRecord(ctx, collision, lifecycleSet, row, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("same-GUID user inherited team share %v", err)
	}
	p, err := runtime.Principal(ctx, member, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	shared, err := runtime.CustomRecord(ctx, p, lifecycleSet, row, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := shared.Values["note"]; present {
		t.Fatal("team share exposed independently secured field")
	}
	if err = runtime.UpdateCustomRecord(ctx, p, lifecycleSet, row, records.RecordUpdate{ConditionalPatch: true, Fields: map[string]records.Scalar{"title": records.TextValue("denied")}}, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("team share write %v", err)
	}

	rev := records.CustomMutation{RevokeShare: &m.GrantShare.ShareTarget}
	revoke := func(ch ...records.CustomMutation) error {
		t.Helper()
		_, _, err := runtime.ApplyCustomMutations(ctx, source, ch)
		return err
	}
	if err := revoke(rev); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("disabled revoke %v", err)
	}
	var revoked bool
	if err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.revoke_owned_read_share($1,$2,$3,$4,true)`, lifecycleTableID, row, generation, team).Scan(&revoked); err != nil || revoked {
		t.Fatalf("disabled direct helper revoke %t %v", revoked, err)
	}
	read([]string{group}, nil)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_team_read=false,allow_owned_revoke_read=true WHERE table_id=$1`, lifecycleTableID)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_revoke_read=false WHERE table_id=$1`, lifecycleTableID)
	// A stale generation cannot delete the live share and an absent
	// exact fact is a successful no-op without a read-access oracle.
	if err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.revoke_owned_read_share($1,$2,$3,$4,true)`, lifecycleTableID, row, member, team).Scan(&revoked); err != nil || revoked {
		t.Fatalf("stale revoke %t %v", revoked, err)
	}
	read([]string{group}, nil)
	if err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.revoke_owned_read_share($1,$2,$3,$4,false)`, lifecycleTableID, row, generation, team).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("wrong-kind no-op %t %v", revoked, err)
	}
	read([]string{group}, nil)
	both := m
	both.RevokeShare = &m.GrantShare.ShareTarget
	if err := revoke(both); !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatalf("combined grant/revoke %v", err)
	}
	badRevoke := records.CustomMutation{RevokeShare: &bad.GrantShare.ShareTarget}
	if err := revoke(rev, badRevoke); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("revocation rollback %v", err)
	}
	read([]string{group}, nil)
	// Even when the group is disabled and no recipient privilege can
	// be checked, remove the old share without disturbing its user twin.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,false,'read',true,$4)`, lifecycleTableID, row, team, generation)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, team)
	// Concurrent revokes against one real share converge, including
	// retries after a conflicting PostgreSQL snapshot.
	start := make(chan struct{})
	out := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{rev})
			out <- err
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-out; err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, team)
	read([]string{group}, records.ErrNotFound)
	if _, err = runtime.CustomRecord(ctx, collision, lifecycleSet, row, nil); err != nil {
		t.Fatalf("user twin lost unrelated share %v", err)
	}
	// Source and generation remain unchanged.
	var after string
	if err := operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, row).Scan(&after); err != nil || after != generation {
		t.Fatalf("revoke changed source identity %s %v", after, err)
	}

	// Write shares are migration-controlled facts, not generic runtime
	// DML. Verify authorization under the actual restricted service.
	exec(`UPDATE catalog_record_routes SET allow_owned_write_shares=true WHERE table_id=$1`, lifecycleTableID)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id IN ($3,$4) AND operation='write'`, lifecycleTableID, row, member, team)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_write=false,allow_owned_write_shares=false WHERE table_id=$1`, lifecycleTableID)
	}()
	writeShare := func(recipient string, asTeam bool) {
		t.Helper()
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,$4,'write',true,$5)`, lifecycleTableID, row, recipient, asTeam, generation)
	}
	update := func(who security.Principal, title string, want error) {
		t.Helper()
		err := runtime.UpdateCustomRecord(ctx, who, lifecycleSet, row, records.RecordUpdate{ConditionalPatch: true, Fields: map[string]records.Scalar{"title": records.TextValue(title)}}, nil)
		if !errors.Is(err, want) {
			t.Fatalf("write share update %v want %v", err, want)
		}
	}
	// Exercise exact helper denial and issuance under the restricted runtime role.
	probeWrite := func(gen, recipient string, team bool, want bool) {
		t.Helper()
		var got bool
		if err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.grant_owned_write_share($1,$2,$3,$4,$5)`, lifecycleTableID, row, gen, recipient, team).Scan(&got); err != nil || got != want {
			t.Fatalf("write grant helper %v want %v: %v", got, want, err)
		}
	}
	probeWrite(generation, member, false, false)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_write=true WHERE table_id=$1`, lifecycleTableID)
	probeWrite(member, member, false, false)
	probeWrite(generation, group, true, false)
	exec(`UPDATE principals SET active=false WHERE id=$1`, member)
	probeWrite(generation, member, false, false)
	exec(`UPDATE principals SET active=true WHERE id=$1`, member)
	// The application must check the grantor and recipient roles, not just
	// rely on the SQL helper's narrow capability. Source is caller-owned.
	writeGrant := records.CustomMutation{GrantShare: &records.ShareGrant{ShareTarget: records.ShareTarget{Source: m.GrantShare.Source, Recipient: records.RecordReference{EntitySet: "systemusers", ID: member}}, Rights: records.ShareWrite}}
	for _, invalid := range []records.ShareRights{0, 64, records.ShareRead | 64} {
		bad := writeGrant
		bad.GrantShare = &records.ShareGrant{ShareTarget: writeGrant.GrantShare.ShareTarget, Rights: invalid}
		if _, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{bad}); !errors.Is(err, records.ErrInvalidUpdate) {
			t.Fatalf("invalid grant rights %d: %v", invalid, err)
		}
	}
	// Two simultaneous grants to the same recipient converge rather than
	// creating duplicate facts, even with repeatable-read retries.
	startWrite := make(chan struct{})
	writes := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-startWrite
			_, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{writeGrant})
			writes <- err
		}()
	}
	close(startWrite)
	for i := 0; i < 2; i++ {
		if err := <-writes; err != nil {
			t.Fatalf("restricted Write issuance: %v", err)
		}
	}
	probeWrite(generation, member, false, true)
	direct, err := runtime.Principal(ctx, member, nil)
	if err != nil {
		t.Fatal(err)
	}
	update(direct, "direct-write-without-read", nil)
	read(nil, records.ErrNotFound)
	// The fixture's composite alternate key includes the secured note,
	// so the valid alternate-key Read-intersection case lives in the
	// HTTP replay. Here verify the actual restricted service field gate.
	if err := runtime.UpdateCustomRecord(ctx, direct, lifecycleSet, row, records.RecordUpdate{Fields: map[string]records.Scalar{"note": records.TextValue("denied")}}, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("secured field via Write share %v", err)
	}
	// Revoke exact direct Write even without a Read fact; the team's
	// user twin Read share on the same record remains untouched.
	directRev := records.CustomMutation{RevokeShare: &records.ShareTarget{Source: m.GrantShare.Source, Recipient: records.RecordReference{EntitySet: "systemusers", ID: member}}}
	// Establish an authorized Write snapshot before independent RevokeAccess.
	// Revoke changes no physical record column, but a stale mutation must
	// conflict with its exact tracked identity before it can commit.
	staleWrite, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer staleWrite.Rollback(ctx)
	var staleCount int
	if err = staleWrite.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='write' AND NOT grantee_is_team`, lifecycleTableID, row, member).Scan(&staleCount); err != nil || staleCount != 1 {
		t.Fatalf("stale Write snapshot %d %v", staleCount, err)
	}
	if err := revoke(directRev); err != nil {
		t.Fatal(err)
	}
	staleChange := records.RecordUpdate{ConditionalPatch: true, Fields: map[string]records.Scalar{"title": records.TextValue("stale-write-must-fail")}}
	if _, err = updateCustomRecordInTx(ctx, staleWrite, direct, lifecycleSet, row, nil, staleChange, nil); !customSerializationFailure(err) {
		t.Fatalf("stale scalar write after revoke must serialize: %v", err)
	}
	if err = staleWrite.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	update(direct, "must-not-write", records.ErrNotFound)
	var preservedTitle string
	if err = operator.pool.QueryRow(ctx, `SELECT title FROM record_data.runtime_lifecycle_rows WHERE id=$1`, row).Scan(&preservedTitle); err != nil || preservedTitle != "direct-write-without-read" {
		t.Fatalf("stale update changed row %q %v", preservedTitle, err)
	}
	// Assignment has independent ordinary Write/Assign scope but may
	// depend on a source Read share. Prove it also conflicts if that
	// exact Read share is revoked after the transaction began.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'assign','global'),($1,'systemusers','read','global'),($1,'systemusers','appendto','global')`, role, lifecycleSet)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, row, member, generation)
	assignee, err := runtime.Principal(ctx, member, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.CustomRecord(ctx, assignee, lifecycleSet, row, nil); err != nil {
		t.Fatalf("assignment source Read fixture %v", err)
	}
	staleAssign, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer staleAssign.Rollback(ctx)
	if err = staleAssign.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='read' AND NOT grantee_is_team`, lifecycleTableID, row, member).Scan(&staleCount); err != nil || staleCount != 1 {
		t.Fatalf("stale assignment snapshot %d %v", staleCount, err)
	}
	if err := revoke(directRev); err != nil {
		t.Fatal(err)
	}
	assignment := records.RecordUpdate{ConditionalPatch: true, References: map[string]*records.RecordReference{"ownerid": {EntitySet: "systemusers", ID: member}}}
	if _, err = updateCustomRecordInTx(ctx, staleAssign, assignee, lifecycleSet, row, nil, assignment, nil); !customSerializationFailure(err) {
		t.Fatalf("stale assignment after Read revoke must serialize: %v", err)
	}
	if err = staleAssign.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runtime.UpdateCustomRecord(ctx, assignee, lifecycleSet, row, assignment, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("fresh assignment after Read revoke %v", err)
	}
	var owner, currentGeneration string
	if err = operator.pool.QueryRow(ctx, `SELECT r._ldv_owner_id::text,i.generation_id::text FROM record_data.runtime_lifecycle_rows r JOIN ldv_internal.custom_record_identities i ON i.table_id=$1 AND i.record_id=r.id WHERE r.id=$2`, lifecycleTableID, row).Scan(&owner, &currentGeneration); err != nil || owner != source.ID || currentGeneration != generation {
		t.Fatalf("stale assignment changed identity %s %s %v", owner, currentGeneration, err)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND (entity='systemusers' OR (entity=$2 AND operation='assign'))`, role, lifecycleSet)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
	writeShare(team, true)
	p, err = runtime.Principal(ctx, member, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	update(p, "mapped-write", nil)
	update(direct, "must-not-write", records.ErrNotFound)
	// A systemuser with the same GUID as the grantee team still lacks Write.
	update(collision, "must-not-write", records.ErrNotFound)
	if err := revoke(rev); err != nil {
		t.Fatal(err)
	}
	update(p, "must-not-write", records.ErrNotFound)
	var title string
	if err := operator.pool.QueryRow(ctx, `SELECT title FROM record_data.runtime_lifecycle_rows WHERE id=$1`, row).Scan(&title); err != nil || title != "mapped-write" {
		t.Fatalf("wrong final write share row %s %v", title, err)
	}
	if _, err := runtime.CustomRecord(ctx, collision, lifecycleSet, row, nil); err != nil {
		t.Fatalf("user twin Read lost %v", err)
	}
	// Restricted runtime ModifyAccess should replace only the target kind,
	// not a same-GUID user's unrelated Read fact.
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_team_read=true WHERE table_id=$1`, lifecycleTableID)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_grant_team_read=false WHERE table_id=$1`, lifecycleTableID)
	modify := records.CustomMutation{ModifyShare: &records.ShareGrant{ShareTarget: m.GrantShare.ShareTarget, Rights: records.ShareRead}}
	applyModify := func(want error) {
		t.Helper()
		_, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{modify})
		if !errors.Is(err, want) {
			t.Fatalf("restricted ModifyAccess: %v want %v", err, want)
		}
	}
	writeShare(team, true)
	applyModify(records.ErrNotFound)
	exec(`UPDATE catalog_record_routes SET allow_owned_modify_share=true WHERE table_id=$1`, lifecycleTableID)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_modify_share=false WHERE table_id=$1`, lifecycleTableID)
	probePrune := func(gen, recipient string, isTeam, keepRead, keepWrite bool) {
		t.Helper()
		var got bool
		if err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.prune_owned_share($1,$2,$3,$4,$5,$6,$7)`, lifecycleTableID, row, gen, recipient, isTeam, keepRead, keepWrite).Scan(&got); err != nil || got {
			t.Fatalf("invalid prune %t %v", got, err)
		}
	}
	probePrune(member, team, true, true, false)      // stale generation
	probePrune(generation, group, true, true, false) // wrong local identity
	probePrune(generation, team, true, false, false) // zero mask
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, team)
	probePrune(generation, team, true, true, false)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, team)
	update(p, "before-replacement", nil)
	// A stale changeset can have already updated another authorized row
	// before ModifyAccess replaces its Write grant with Read. The second
	// mutation must abort the whole transaction, not commit either row.
	const otherRow = "7a0a4321-cb72-42c8-9c03-dbafa4123050"
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) VALUES($1,'before-stale-changeset',$2,$3)`, otherRow, member, bu)
	defer exec(`DELETE FROM record_data.runtime_lifecycle_rows WHERE id=$1`, otherRow)
	staleBatch, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer staleBatch.Rollback(ctx)
	firstChange := records.RecordUpdate{ConditionalPatch: true, Fields: map[string]records.Scalar{"title": records.TextValue("first-stale-member")}}
	if _, err = updateCustomRecordInTx(ctx, staleBatch, p, lifecycleSet, otherRow, nil, firstChange, nil); err != nil {
		t.Fatalf("authorized first stale changeset member %v", err)
	}
	applyModify(nil)
	if _, err = updateCustomRecordInTx(ctx, staleBatch, p, lifecycleSet, row, nil, staleChange, nil); !customSerializationFailure(err) {
		t.Fatalf("stale Write after replacement must serialize: %v", err)
	}
	// SQLSTATE 40001 aborts the transaction; even an attempted commit
	// cannot persist the already successful first member.
	if err = staleBatch.Commit(ctx); !errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Fatalf("aborted changeset commit %v", err)
	}
	var batchTitle, sourceTitle string
	if err = operator.pool.QueryRow(ctx, `SELECT (SELECT title FROM record_data.runtime_lifecycle_rows WHERE id=$1),(SELECT title FROM record_data.runtime_lifecycle_rows WHERE id=$2)`, otherRow, row).Scan(&batchTitle, &sourceTitle); err != nil || batchTitle != "before-stale-changeset" || sourceTitle != "before-replacement" {
		t.Fatalf("stale changeset persisted %s %s %v", batchTitle, sourceTitle, err)
	}
	update(p, "must-not-write", records.ErrNotFound)
	writeShare(team, true)
	// Two concurrent identical replacements must leave precisely Read.
	startModify := make(chan struct{})
	finishModify := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-startModify
			_, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{modify})
			finishModify <- err
		}()
	}
	close(startModify)
	for i := 0; i < 2; i++ {
		if err := <-finishModify; err != nil {
			t.Fatalf("concurrent modify %v", err)
		}
	}
	read([]string{group}, nil)
	update(p, "must-not-write", records.ErrNotFound)
	// Establish an old RR snapshot while this exact recipient has Read
	// only, then grant Write in another transaction. Replacing with Read
	// in the stale snapshot must not silently retain the new Write fact.
	stale, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback(ctx)
	var oldCount int
	if err = stale.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND grantee_is_team`, lifecycleTableID, row, team).Scan(&oldCount); err != nil || oldCount != 1 {
		t.Fatalf("stale snapshot %d %v", oldCount, err)
	}
	teamWrite := records.CustomMutation{GrantShare: &records.ShareGrant{ShareTarget: m.GrantShare.ShareTarget, Rights: records.ShareWrite}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{teamWrite}); err != nil {
		t.Fatalf("concurrent grant %v", err)
	}
	if err = changeOwnedShare(ctx, stale, source, modify.ModifyShare.ShareTarget, records.ShareRead, shareModify); !customSerializationFailure(err) {
		t.Fatalf("stale replacement must serialize: %v", err)
	}
	if err = stale.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	applyModify(nil)
	update(p, "must-not-write", records.ErrNotFound)
	read(nil, records.ErrNotFound)
	if _, err := runtime.CustomRecord(ctx, collision, lifecycleSet, row, nil); err != nil {
		t.Fatalf("modify affected user twin %v", err)
	}
	if err := revoke(rev); err != nil {
		t.Fatal(err)
	}
	applyModify(records.ErrNotFound)

	testTrackedDeleteShareRuntime(t, ctx, operator, runtime, source, member, team, group, sourceGroup, row)
	testTrackedAssignShareRuntime(t, ctx, operator, runtime, source, member, team, group, row)
	testOwnedManyToManyWriteRuntime(t, ctx, operator, runtime, source, member, team, group, sourceGroup, row)

}
