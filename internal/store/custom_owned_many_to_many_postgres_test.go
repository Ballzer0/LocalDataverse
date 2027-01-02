package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// The fixture grants access to actual runtime relations, not to end users.
// Verify an independently revoked endpoint Read conflicts even though edge
// DML itself touches neither physical endpoint record.
func testOwnedManyToManyWriteRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, source security.Principal, member, team, group, sourceGroup, row string) {
	t.Helper()
	const role = "lifecycle-team-share-member"
	const own = "7a0a4321-cb72-42c8-9c03-dbafa4123052"
	const rel = "7a0a4321-cb72-42c8-9c03-dbafa4123053"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Earlier field-security fixtures secure note, which is also a
	// member of an earlier synthetic composite key. Restore valid key
	// metadata for the duration of this edge fixture; no serving DDL.
	var secured bool
	if err := operator.pool.QueryRow(ctx, `SELECT is_secured FROM catalog_attributes WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID).Scan(&secured); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID)
	defer exec(`UPDATE catalog_attributes SET is_secured=$2 WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID, secured)
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) SELECT $1,'edge-own',$2,business_unit FROM principals WHERE id=$2`, own, member)
	defer exec(`DELETE FROM record_data.runtime_lifecycle_rows WHERE id=$1`, own)
	exec(`CREATE TABLE record_data.runtime_owned_edge(left_id uuid REFERENCES record_data.runtime_lifecycle_rows(id),right_id uuid REFERENCES record_data.runtime_lifecycle_rows(id),PRIMARY KEY(left_id,right_id))`)
	exec(`INSERT INTO catalog_many_to_many_relationships(id,schema_name,entity1_table_id,entity2_table_id,entity1_intersect_attribute,entity2_intersect_attribute,entity1_navigation,entity2_navigation,intersect_entity_name,allow_record_navigation,allow_owned_read,allow_reference_write,allow_owned_reference_write) VALUES($1,'RuntimeOwnedEdge',$2,$2,'left_id','right_id','ownedEdgeOut','ownedEdgeIn','runtime_owned_edge',true,true,true,true)`, rel, lifecycleTableID)
	defer func() {
		exec(`DELETE FROM catalog_many_to_many_relationships WHERE id=$1`, rel)
		exec(`DROP TABLE record_data.runtime_owned_edge`)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation IN ('append','appendto')`, role, lifecycleSet)
		exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND NOT grantee_is_team`, lifecycleTableID, row, member)
	}()
	// Registering a new migration-owned bridge requires reprovisioning.
	var login string
	if err := runtime.pool.QueryRow(ctx, "SELECT current_user").Scan(&login); err != nil {
		t.Fatal(err)
	}
	if err := operator.GrantRuntime(ctx, login); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
	exec(`INSERT INTO role_grants VALUES($1,$2,'append','global'),($1,$2,'appendto','global')`, role, lifecycleSet)
	seed := func() {
		t.Helper()
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2 ON CONFLICT DO NOTHING`, lifecycleTableID, row, member)
	}
	seed()
	actor, err := runtime.Principal(ctx, member, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, b := records.RecordReference{EntitySet: lifecycleSet, ID: own}, records.RecordReference{EntitySet: lifecycleSet, ID: row}
	var oldTitle string
	if err := operator.pool.QueryRow(ctx, `SELECT title FROM record_data.runtime_lifecycle_rows WHERE id=$1`, row).Scan(&oldTitle); err != nil {
		t.Fatal(err)
	}
	aa := records.RecordReference{EntitySet: lifecycleSet, Alternate: records.AlternateKey{"title": records.TextValue("edge-own")}}
	bb := records.RecordReference{EntitySet: lifecycleSet, Alternate: records.AlternateKey{"title": records.TextValue(oldTitle)}}
	stale, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback(ctx)
	var count int
	if err = stale.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='read'`, lifecycleTableID, row, member).Scan(&count); err != nil || count != 1 {
		t.Fatalf("stale Read snapshot %d %v", count, err)
	}
	revoke := records.CustomMutation{RevokeShare: &records.ShareTarget{Source: b, Recipient: records.RecordReference{EntitySet: "systemusers", ID: member}}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{revoke}); err != nil {
		t.Fatal(err)
	}
	if err = changeCustomCollectionReference(ctx, stale, actor, aa, "ownedEdgeOut", bb, false); !customSerializationFailure(err) {
		t.Fatalf("stale owned edge after revoke %v", err)
	}
	if err = stale.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, aa, "ownedEdgeOut", bb, false); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("revoked edge %v", err)
	}
	seed()
	// A snapshot retaining an old key cannot link a renamed row.
	renamed, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer renamed.Rollback(ctx)
	if _, err := renamed.Exec(ctx, `SELECT 1 FROM record_data.runtime_lifecycle_rows WHERE id=$1`, row); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE record_data.runtime_lifecycle_rows SET title='edge-renamed' WHERE id=$1`, row)
	if err := changeCustomCollectionReference(ctx, renamed, actor, aa, "ownedEdgeOut", bb, false); !customSerializationFailure(err) {
		t.Fatalf("stale alternate endpoint after rename %v", err)
	}
	if err := renamed.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runtime.ChangeCustomCollectionReference(ctx, actor, aa, "ownedEdgeOut", bb, false); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("missing old alternate endpoint %v", err)
	}
	exec(`UPDATE record_data.runtime_lifecycle_rows SET title=$1 WHERE id=$2`, oldTitle, row)
	// Opposite directions use stable GUID lock order even with aliases.
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	go func() {
		<-start
		outcomes <- runtime.ChangeCustomCollectionReference(ctx, actor, aa, "ownedEdgeOut", b, false)
	}()
	go func() {
		<-start
		outcomes <- runtime.ChangeCustomCollectionReference(ctx, actor, bb, "ownedEdgeIn", aa, false)
	}()
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-outcomes; err != nil {
			t.Fatalf("competing forward/reverse edge %v", err)
		}
	}
	if err = operator.pool.QueryRow(ctx, `SELECT count(*) FROM record_data.runtime_owned_edge WHERE left_id=$1 AND right_id=$2`, own, row).Scan(&count); err != nil || count != 1 {
		t.Fatalf("edge count %d %v", count, err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, bb, "ownedEdgeIn", aa, true); err != nil {
		t.Fatal(err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, a, "ownedEdgeOut", b, true); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("absent edge removal %v", err)
	}
	testOwnedLookupRuntime(t, ctx, operator, runtime, source, actor, a, b)
	// Both direction-specific grants need independent row scope, even
	// with Read and ordinary global Write already present.
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation IN ('append','appendto')`, role, lifecycleSet)
	reload := func() {
		t.Helper()
		actor, err = runtime.Principal(ctx, member, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	reload()
	expect := func(from records.RecordReference, nav string, to records.RecordReference, remove bool, want error) {
		t.Helper()
		if err := runtime.ChangeCustomCollectionReference(ctx, actor, from, nav, to, remove); !errors.Is(err, want) {
			t.Fatalf("directional share %s remove=%t want %v got %v", nav, remove, want, err)
		}
	}
	seedRight := func(op string) error {
		_, err := operator.pool.Exec(ctx, `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,$4,true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, row, member, op)
		return err
	}
	seed()
	expect(a, "ownedEdgeOut", b, false, records.ErrNotFound)
	if err := seedRight("append"); err == nil {
		t.Fatal("seeded disabled Append")
	}
	exec(`UPDATE catalog_record_routes SET allow_owned_append_shares=true,allow_owned_appendto_shares=true WHERE table_id=$1`, lifecycleTableID)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND operation IN ('append','appendto')`, lifecycleTableID)
		exec(`UPDATE catalog_record_routes SET allow_owned_append_shares=false,allow_owned_appendto_shares=false WHERE table_id=$1`, lifecycleTableID)
	}()
	if err = seedRight("appendto"); err != nil {
		t.Fatal(err)
	}
	expect(a, "ownedEdgeOut", b, false, records.ErrNotFound)
	expect(b, "ownedEdgeIn", a, false, records.ErrNotFound)
	if err = seedRight("append"); err != nil {
		t.Fatal(err)
	}
	expect(a, "ownedEdgeOut", b, false, nil)
	expect(b, "ownedEdgeIn", a, true, nil)
	// A seeded directional share never replaces ordinary Write or base Append.
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
	reload()
	expect(a, "ownedEdgeOut", b, false, records.ErrNotFound)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='append'`, role, lifecycleSet)
	reload()
	expect(a, "ownedEdgeOut", b, false, records.ErrForbidden)
	exec(`INSERT INTO role_grants VALUES($1,$2,'append','basic')`, role, lifecycleSet)
	reload()
	expect(a, "ownedEdgeOut", b, false, nil)
	beforeRevoke, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer beforeRevoke.Rollback(ctx)
	if err = beforeRevoke.QueryRow(ctx, `SELECT count(*) FROM public.custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation IN ('append','appendto')`, lifecycleTableID, row, member).Scan(&count); err != nil || count != 2 {
		t.Fatalf("directional snapshot %d %v", count, err)
	}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{revoke}); err != nil {
		t.Fatal(err)
	}
	if err = changeCustomCollectionReference(ctx, beforeRevoke, actor, b, "ownedEdgeIn", a, true); !customSerializationFailure(err) {
		t.Fatalf("stale directional revoke %v", err)
	}
	if err = beforeRevoke.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = operator.pool.QueryRow(ctx, `SELECT count(*) FROM public.custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation IN ('append','appendto')`, lifecycleTableID, row, member).Scan(&count); err != nil || count != 0 {
		t.Fatalf("revocation left directional facts %d %v", count, err)
	}
	seed()
	expect(b, "ownedEdgeIn", a, true, records.ErrNotFound)
	if err = seedRight("append"); err != nil {
		t.Fatal(err)
	}
	expect(b, "ownedEdgeIn", a, true, records.ErrNotFound)
	if err = seedRight("appendto"); err != nil {
		t.Fatal(err)
	}
	expect(b, "ownedEdgeIn", a, true, nil)
	// Existing Share inspection lists migration-seeded rights, but
	// issuance requires separately enabled route flags.
	exec(`UPDATE catalog_record_routes SET allow_owned_inspect_shares=true,allow_owned_grant_user_read=true WHERE table_id=$1`, lifecycleTableID)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_inspect_shares=false,allow_owned_grant_user_read=false WHERE table_id=$1`, lifecycleTableID)
	listed, err := runtime.SharedPrincipals(ctx, source, b)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, fact := range listed {
		if fact.ID == member {
			found = true
			if fact.Rights != records.ShareRead|records.ShareAppend|records.ShareAppendTo {
				t.Fatalf("directional mask %+v", fact)
			}
		}
	}
	if !found {
		t.Fatal("missing explicit directional facts")
	}
	unsupported := records.CustomMutation{GrantShare: &records.ShareGrant{ShareTarget: *revoke.RevokeShare, Rights: records.ShareAppend}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{unsupported}); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("premature directional issuance %v", err)
	}
	modify := records.CustomMutation{ModifyShare: &records.ShareGrant{ShareTarget: *revoke.RevokeShare, Rights: records.ShareRead}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{modify}); err != nil {
		t.Fatalf("four-right replacement %v", err)
	}
	expect(a, "ownedEdgeOut", b, false, records.ErrNotFound)
	// Direct Read is unchanged; only direction shares are held by a
	// registered team. A raw local team identity and a caller without
	// actual membership must not use them.
	// Issue rather than seed both rights through the real restricted
	// application login. Source is a nonadministrator with ordinary scope.
	exec(`UPDATE catalog_record_routes SET allow_owned_grant_append=true,allow_owned_grant_appendto=true WHERE table_id=$1`, lifecycleTableID)
	defer exec(`UPDATE catalog_record_routes SET allow_owned_grant_append=false,allow_owned_grant_appendto=false WHERE table_id=$1`, lifecycleTableID)
	var gen string
	if err = operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, row).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT ldv_internal.grant_owned_append_share($1,$2,$3,$4,$5)`,
		`SELECT ldv_internal.grant_owned_appendto_share($1,$2,$3,$4,$5)`,
	} {
		for _, bad := range []struct {
			generation, recipient string
			team                  bool
		}{{member, member, false}, {gen, group, true}} {
			var got bool
			if err = runtime.pool.QueryRow(ctx, q, lifecycleTableID, row, bad.generation, bad.recipient, bad.team).Scan(&got); err != nil || got {
				t.Fatalf("invalid directional helper %t %v", got, err)
			}
		}
	}
	directGrant := records.CustomMutation{GrantShare: &records.ShareGrant{ShareTarget: *revoke.RevokeShare, Rights: records.ShareAppend | records.ShareAppendTo}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{directGrant}); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("source missing privilege %v", err)
	}
	exec(`INSERT INTO role_grants VALUES($1,$2,'append','basic'),($1,$2,'appendto','basic')`, lifecycleRole, lifecycleSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation IN ('append','appendto')`, lifecycleRole, lifecycleSet)
	source, err = runtime.Principal(ctx, source.ID, []string{sourceGroup})
	if err != nil {
		t.Fatal(err)
	}
	teamGrant := directGrant
	teamGrant.GrantShare = &records.ShareGrant{ShareTarget: directGrant.GrantShare.ShareTarget, Rights: directGrant.GrantShare.Rights}
	teamGrant.GrantShare.Recipient = records.RecordReference{EntitySet: "teams", ID: team}
	for _, m := range []records.CustomMutation{directGrant, directGrant, teamGrant, teamGrant} {
		if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{m}); err != nil {
			t.Fatalf("restricted directional issuance %v", err)
		}
	}
	// Replace the direct recipient's six-right mask by Read only;
	// the team's separately issued direction facts must survive.
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{modify}); err != nil {
		t.Fatalf("directional replacement %v", err)
	}
	expect(a, "ownedEdgeOut", b, false, records.ErrNotFound)
	actor, err = runtime.Principal(ctx, member, []string{team})
	if err != nil {
		t.Fatal(err)
	}
	expect(a, "ownedEdgeOut", b, false, records.ErrNotFound)
	actor, err = runtime.Principal(ctx, member, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	expect(aa, "ownedEdgeOut", bb, false, nil)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, team)
	actor, err = runtime.Principal(ctx, member, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	expect(a, "ownedEdgeOut", b, true, records.ErrNotFound)
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, team)
	actor, err = runtime.Principal(ctx, member, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	// Exact revocation of direction-only team facts must fence stale edge
	// writers even if the caller still has independent direct Read.
	teamTarget := *revoke.RevokeShare
	teamTarget.Recipient = records.RecordReference{EntitySet: "teams", ID: team}
	staleTeam, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer staleTeam.Rollback(ctx)
	if err = staleTeam.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND grantee_is_team AND operation IN ('append','appendto')`, lifecycleTableID, row, team).Scan(&count); err != nil || count != 2 {
		t.Fatalf("team snapshot %d %v", count, err)
	}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{{RevokeShare: &teamTarget}}); err != nil {
		t.Fatal(err)
	}
	if err = changeCustomCollectionReference(ctx, staleTeam, actor, b, "ownedEdgeIn", a, true); !customSerializationFailure(err) {
		t.Fatalf("stale direction-only team revoke %v", err)
	}
	if err = staleTeam.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	expect(b, "ownedEdgeIn", a, true, records.ErrNotFound)
	if _, err = runtime.CustomRecord(ctx, actor, lifecycleSet, row, nil); err != nil {
		t.Fatalf("independent Read lost %v", err)
	}
	// Cleanup the remaining original edge with ordinary global grants.
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation IN ('append','appendto')`, role, lifecycleSet)
	reload()
	expect(a, "ownedEdgeOut", b, true, nil)
}
