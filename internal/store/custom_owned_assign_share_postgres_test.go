package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

func testTrackedAssignShareRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, source security.Principal, member, team, group, row string) {
	t.Helper()
	const id = "7a0a4321-cb72-42c8-9c03-dbafa4123051"
	const role = "lifecycle-team-share-member"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit)
		SELECT $1,'assign-share-ephemeral',_ldv_owner_id,_ldv_business_unit FROM record_data.runtime_lifecycle_rows WHERE id=$2`, id, row)
	defer exec(`DELETE FROM record_data.runtime_lifecycle_rows WHERE id=$1`, id)
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_shares=true,allow_owned_inspect_shares=true,allow_owned_inspect_principal=true WHERE table_id=$1`, lifecycleTableID)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, id)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_assign=false,allow_owned_assign_shares=false,allow_owned_inspect_shares=false,allow_owned_inspect_principal=false WHERE table_id=$1`, lifecycleTableID)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND (entity='systemusers' OR (entity=$2 AND operation='assign'))`, role, lifecycleSet)
	}()
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'assign','basic'),($1,'systemusers','read','global'),($1,'systemusers','appendto','global')`, role, lifecycleSet)
	var generation string
	if err := operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, id).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	seed := func(recipient string, team bool, op string) {
		t.Helper()
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,grantee_is_team,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,$4,$5,true,$6)`, lifecycleTableID, id, recipient, team, op, generation)
	}
	seed(member, false, "read")
	seed(team, true, "assign")
	target := records.RecordReference{EntitySet: lifecycleSet, ID: id}
	mapped, err := runtime.Principal(ctx, member, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	unmapped, err := runtime.Principal(ctx, member, nil)
	if err != nil {
		t.Fatal(err)
	}
	check := func(p security.Principal, want records.RecordAccessRights) {
		t.Helper()
		got, err := runtime.PrincipalAccess(ctx, p, p.ID, target)
		if err != nil || got != want {
			t.Fatalf("Assign inspection got %d want %d: %v", got, want, err)
		}
	}
	check(mapped, records.AccessRead|records.AccessWrite|records.AccessAssign)
	check(unmapped, records.AccessRead|records.AccessWrite)
	// Same-GUID local user has its own direct Read but cannot consume the
	// registered team's Assign fact.
	seed(team, false, "read")
	collision, err := runtime.Principal(ctx, team, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(collision, records.AccessRead|records.AccessWrite)
	exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND NOT grantee_is_team`, lifecycleTableID, id, team)
	got, err := runtime.SharedPrincipals(ctx, source, target)
	if err != nil || len(got) != 2 || got[0].ID != member || got[0].Rights != records.ShareRead || got[1].ID != team || got[1].Rights != records.ShareAssign {
		t.Fatalf("exact explicit Assign facts %+v %v", got, err)
	}
	rec := records.RecordReference{EntitySet: "teams", ID: team}
	mutation := records.CustomMutation{GrantShare: &records.ShareGrant{ShareTarget: records.ShareTarget{Source: target, Recipient: rec}, Rights: records.ShareAssign}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{mutation}); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("disabled issuance %v", err)
	}
	mutation.ModifyShare, mutation.GrantShare = mutation.GrantShare, nil
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{mutation}); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("disabled replacement %v", err)
	}
	assignment := records.RecordUpdate{ConditionalPatch: true, References: map[string]*records.RecordReference{"ownerid": {EntitySet: "systemusers", ID: member}}}
	if err = runtime.UpdateCustomRecord(ctx, unmapped, lifecycleSet, id, assignment, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("no membership consumed Assign %v", err)
	}
	// Keep independent Read and Write unchanged, revoke only the exact
	// Assign recipient after a repeatable-read snapshot was established.
	stale, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback(ctx)
	var count int
	if err = stale.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND operation='assign'`, lifecycleTableID, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("stale snapshot %d %v", count, err)
	}
	revoke := records.CustomMutation{RevokeShare: &records.ShareTarget{Source: target, Recipient: rec}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{revoke}); err != nil {
		t.Fatal(err)
	}
	if _, err = updateCustomRecordInTx(ctx, stale, mapped, lifecycleSet, id, nil, assignment, nil); !customSerializationFailure(err) {
		t.Fatalf("revoked stale Assign did not serialize %v", err)
	}
	if err = stale.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	check(mapped, records.AccessRead|records.AccessWrite)
	if err = runtime.UpdateCustomRecord(ctx, mapped, lifecycleSet, id, assignment, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("revoked Assign executed %v", err)
	}
	// Actual dedicated login cannot insert a stale/disabled/wrong-kind
	// fact through the narrow capability and cannot bypass source scope.
	probe := func(gen, who string, asTeam bool) {
		t.Helper()
		var granted bool
		if err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.grant_owned_assign_share($1,$2,$3,$4,$5)`, lifecycleTableID, id, gen, who, asTeam).Scan(&granted); err != nil || granted {
			t.Fatalf("invalid Assign helper %v %v", granted, err)
		}
	}
	probe(generation, member, false)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_assign=true WHERE table_id=$1`, lifecycleTableID)
	probe(member, member, false)
	probe(generation, group, true)
	exec(`UPDATE principals SET active=false WHERE id=$1`, member)
	probe(generation, member, false)
	exec(`UPDATE principals SET active=true WHERE id=$1`, member)
	directGrant := records.CustomMutation{GrantShare: &records.ShareGrant{ShareTarget: records.ShareTarget{Source: target, Recipient: records.RecordReference{EntitySet: "systemusers", ID: member}}, Rights: records.ShareAssign}}
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{directGrant})
			outcomes <- err
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-outcomes; err != nil {
			t.Fatalf("concurrent restricted Assign issuance %v", err)
		}
	}
	if err := operator.pool.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND operation='assign' AND grantee_id=$3 AND NOT grantee_is_team`, lifecycleTableID, id, member).Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate Assign facts %d %v", count, err)
	}
	check(unmapped, records.AccessRead|records.AccessWrite|records.AccessAssign)
	modifyGrant := records.CustomMutation{ModifyShare: &records.ShareGrant{ShareTarget: directGrant.GrantShare.ShareTarget, Rights: records.ShareAssign | records.ShareRead}}
	// Read issuance must be independently enabled to combine rights.
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=true WHERE table_id=$1`, lifecycleTableID)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_grant_user_read=false WHERE table_id=$1`, lifecycleTableID)
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{modifyGrant}); err != nil {
		t.Fatalf("restricted Assign replacement %v", err)
	}
	check(unmapped, records.AccessRead|records.AccessWrite|records.AccessAssign)
	if err = runtime.UpdateCustomRecord(ctx, unmapped, lifecycleSet, id, assignment, nil); err != nil {
		t.Fatalf("direct Assign consumption: %v", err)
	}
	var owner, after string
	if err = operator.pool.QueryRow(ctx, `SELECT r._ldv_owner_id::text,i.generation_id::text FROM record_data.runtime_lifecycle_rows r JOIN ldv_internal.custom_record_identities i ON i.table_id=$1 AND i.record_id=r.id WHERE r.id=$2`, lifecycleTableID, id).Scan(&owner, &after); err != nil || owner != member || after != generation {
		t.Fatalf("Assign changed wrong incarnation %s %s %v", owner, after, err)
	}
}
