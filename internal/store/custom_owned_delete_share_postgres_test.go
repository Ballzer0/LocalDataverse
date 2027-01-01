package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

func testTrackedDeleteShareRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, source security.Principal, member, team, group, sourceGroup, row string) {
	t.Helper()
	const id = "7a0a4321-cb72-42c8-9c03-dbafa4123049"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Source owns the disposable row; a same-BU recipient does not.
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) SELECT $1,'delete-share-ephemeral',_ldv_owner_id,_ldv_business_unit FROM record_data.runtime_lifecycle_rows WHERE id=$2`, id, row)
	defer exec(`DELETE FROM record_data.runtime_lifecycle_rows WHERE id=$1`, id)
	exec(`UPDATE catalog_record_routes SET allow_owned_delete=true,allow_owned_delete_shares=true WHERE table_id=$1`, lifecycleTableID)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, id)
		exec(`UPDATE catalog_record_routes SET allow_owned_grant_delete=false,allow_owned_delete_shares=false WHERE table_id=$1`, lifecycleTableID)
	}()
	exec(`INSERT INTO role_grants VALUES('lifecycle-team-share-member',$1,'delete','basic')`, lifecycleSet)
	defer exec(`DELETE FROM role_grants WHERE role_id='lifecycle-team-share-member' AND entity=$1 AND operation='delete'`, lifecycleSet)
	var generation string
	if err := operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, id).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	seed := func() {
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'delete',true,$4)`, lifecycleTableID, id, member, generation)
	}
	seed()
	recipient, err := runtime.Principal(ctx, member, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.CustomRecord(ctx, recipient, lifecycleSet, id, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("Delete share gave Read: %v", err)
	}
	// Snapshot sees the Delete fact, then source revokes in a distinct
	// service transaction. Lifecycle deletion must conflict with the
	// private identity tuple touched by that revocation, rolling back.
	stale, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback(ctx)
	var count int
	if err = stale.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("stale count %d %v", count, err)
	}
	rev := records.CustomMutation{RevokeShare: &records.ShareTarget{Source: records.RecordReference{EntitySet: lifecycleSet, ID: id}, Recipient: records.RecordReference{EntitySet: "systemusers", ID: member}}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{rev}); err != nil {
		t.Fatalf("revoke Delete: %v", err)
	}
	if err = deleteCustomRecordInTx(ctx, stale, recipient, lifecycleSet, id, nil, nil); !customSerializationFailure(err) {
		t.Fatalf("stale delete after revoke %v", err)
	}
	if err = stale.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = runtime.DeleteCustomRecord(ctx, recipient, lifecycleSet, id, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("revoked Delete %v", err)
	}
	grant := records.CustomMutation{GrantShare: &records.ShareGrant{ShareTarget: *rev.RevokeShare, Rights: records.ShareDelete}}
	apply := func(want error) {
		t.Helper()
		_, _, err := runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{grant})
		if !errors.Is(err, want) {
			t.Fatalf("Delete grant %v want %v", err, want)
		}
	}
	apply(records.ErrNotFound)
	probe := func(gen, who string, isTeam bool) {
		t.Helper()
		var result bool
		if err := runtime.pool.QueryRow(ctx, `SELECT ldv_internal.grant_owned_delete_share($1,$2,$3,$4,$5)`, lifecycleTableID, id, gen, who, isTeam).Scan(&result); err != nil || result {
			t.Fatalf("invalid Delete helper %v %v", result, err)
		}
	}
	probe(generation, member, false)
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_delete=true WHERE table_id=$1`, lifecycleTableID)
	apply(records.ErrForbidden)
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, lifecycleRole, lifecycleSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, lifecycleRole, lifecycleSet)
	source, err = runtime.Principal(ctx, source.ID, []string{sourceGroup})
	if err != nil {
		t.Fatal(err)
	}
	probe(member, member, false)
	probe(generation, group, true)
	exec(`UPDATE principals SET active=false WHERE id=$1`, member)
	probe(generation, member, false)
	exec(`UPDATE principals SET active=true WHERE id=$1`, member)
	apply(nil)
	apply(nil)
	// The expanded helper is a narrow exact-set replacement, not general DML.
	modify := records.CustomMutation{ModifyShare: grant.GrantShare}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{modify}); err != nil {
		t.Fatalf("restricted Delete replacement %v", err)
	}
	if _, err = runtime.pool.Exec(ctx, `DELETE FROM public.custom_record_shares WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, id); err == nil {
		t.Fatal("runtime has generic share DML")
	}
	if err = runtime.DeleteCustomRecord(ctx, recipient, lifecycleSet, id, nil); err != nil {
		t.Fatalf("restricted shared delete %v", err)
	}
	var identities, shares int
	if err = operator.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2),(SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2)`, lifecycleTableID, id).Scan(&identities, &shares); err != nil || identities != 0 || shares != 0 {
		t.Fatalf("lifecycle not cleared %d %d %v", identities, shares, err)
	}
	// A fresh incarnation with a team Delete share is accessible to its
	// actual mapped member, not an identically named local systemuser.
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) SELECT $1,'delete-share-ephemeral',_ldv_owner_id,_ldv_business_unit FROM record_data.runtime_lifecycle_rows WHERE id=$2`, id, row)
	var fresh string
	if err = operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, id).Scan(&fresh); err != nil || fresh == generation {
		t.Fatalf("new identity %s %v", fresh, err)
	}
	probe(generation, team, true)
	grant.GrantShare.Recipient = records.RecordReference{EntitySet: "teams", ID: team}
	apply(nil)
	target := records.RecordReference{EntitySet: lifecycleSet, ID: id}
	if _, err := runtime.SharedPrincipals(ctx, source, target); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("disabled inspection %v", err)
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_inspect_shares=true WHERE table_id=$1`, lifecycleTableID)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_inspect_shares=false WHERE table_id=$1`, lifecycleTableID)
	inspect := func(want int) {
		t.Helper()
		got, err := runtime.SharedPrincipals(ctx, source, target)
		if err != nil || len(got) != want {
			t.Fatalf("restricted shared principals %+v %v", got, err)
		}
		if want == 1 && (got[0].ID != team || got[0].LogicalName != "team" || got[0].Rights != records.ShareDelete) {
			t.Fatalf("wrong restricted share %+v", got)
		}
	}
	inspect(1)
	if _, err := runtime.SharedPrincipals(ctx, recipient, target); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("recipient inspection without Share %v", err)
	}
	collision, err := runtime.Principal(ctx, team, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = runtime.DeleteCustomRecord(ctx, collision, lifecycleSet, id, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("same GUID user consumed team Delete %v", err)
	}
	if err = runtime.DeleteCustomRecord(ctx, recipient, lifecycleSet, id, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("no-claim recipient consumed team Delete %v", err)
	}
	mapped, err := runtime.Principal(ctx, member, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.PrincipalAccess(ctx, source, source.ID, target); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("disabled principal inspection %v", err)
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_inspect_principal=true WHERE table_id=$1`, lifecycleTableID)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_inspect_principal=false WHERE table_id=$1`, lifecycleTableID)
	if _, err := runtime.PrincipalAccess(ctx, source, member, target); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("cross-principal read %v", err)
	}
	checkAccess := func(p security.Principal, want records.RecordAccessRights, wantErr error) {
		t.Helper()
		got, err := runtime.PrincipalAccess(ctx, p, p.ID, target)
		if !errors.Is(err, wantErr) || got != want {
			t.Fatalf("restricted principal access %d want %d, %v want %v", got, want, err, wantErr)
		}
	}
	checkAccess(source, records.AccessRead|records.AccessWrite|records.AccessDelete|records.AccessShare|records.AccessAssign, nil)
	exec(`UPDATE principals SET active=false WHERE id=$1`, source.ID)
	checkAccess(source, 0, records.ErrForbidden)
	exec(`UPDATE principals SET active=true WHERE id=$1`, source.ID)
	exec(`INSERT INTO role_grants VALUES('lifecycle-team-share-member','systemusers','read','global')`)
	defer exec(`DELETE FROM role_grants WHERE role_id='lifecycle-team-share-member' AND entity='systemusers' AND operation='read'`)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, id, member, fresh)
	recipient, err = runtime.Principal(ctx, member, nil)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err = runtime.Principal(ctx, member, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	checkAccess(recipient, records.AccessRead, nil)
	checkAccess(mapped, records.AccessRead|records.AccessDelete, nil)
	if err = runtime.DeleteCustomRecord(ctx, mapped, lifecycleSet, id, nil); err != nil {
		t.Fatalf("mapped member Delete %v", err)
	}
	if err = operator.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2),(SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2)`, lifecycleTableID, id).Scan(&identities, &shares); err != nil || identities != 0 || shares != 0 {
		t.Fatalf("team lifecycle not cleared %d %d %v", identities, shares, err)
	}
	if _, err := runtime.SharedPrincipals(ctx, source, target); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("deleted share inspection %v", err)
	}
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) SELECT $1,'delete-share-ephemeral',_ldv_owner_id,_ldv_business_unit FROM record_data.runtime_lifecycle_rows WHERE id=$2`, id, row)
	inspect(0)

}
