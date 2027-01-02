package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

// Restricted-login regression: bulk uses the ordinary tracked scalar Write
// predicate and lifecycle fence, including a stale snapshot after revocation.
func testOwnedBulkRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, source, actor security.Principal, a, b records.RecordReference) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const role = "lifecycle-team-share-member"
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=true WHERE table_id=$1`, lifecycleTableID)
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
	defer func() {
		exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation='write'`, role, lifecycleSet)
		exec(`UPDATE catalog_record_routes SET allow_update_multiple=false WHERE table_id=$1`, lifecycleTableID)
	}()
	actor, err := runtime.Principal(ctx, actor.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The exact same restricted PostgreSQL role reads the derived SDK
	// directory only with independent organization privileges. Shape
	// discovery never supplies the missing record-level Write grant.
	discover := records.SDKDiscoveryQuery{EntitySet: "sdkmessagefilters", LogicalName: "runtime_lifecycle_row", MessageName: "UpdateMultiple", Top: -1}
	if _, _, err = runtime.SDKDiscovery(ctx, actor, discover); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("SDK discovery without both roles %v", err)
	}
	exec(`INSERT INTO role_grants VALUES($1,'sdkmessagefilters','read','global'),($1,'sdkmessages','read','global')`, role)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity IN ('sdkmessages','sdkmessagefilters')`, role)
	actor, err = runtime.Principal(ctx, actor.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, total, err := runtime.SDKDiscovery(ctx, actor, discover)
	if err != nil || total != 1 || len(rows) != 1 || rows[0].LogicalName != "runtime_lifecycle_row" || !validCustomGUID(rows[0].ID) {
		t.Fatalf("restricted SDK discovery %+v %d %v", rows, total, err)
	}
	if _, err = runtime.pool.Exec(ctx, `UPDATE catalog_tables SET primary_id='bad' WHERE entity_set_name='sdkmessages'`); err == nil {
		t.Fatal("restricted runtime changed SDK catalog")
	}

	target := func(id string, n int32) records.BulkScalarTarget {
		return records.BulkScalarTarget{LogicalName: "runtime_lifecycle_row", Fields: map[string]records.Scalar{"id": records.TextValue(id), "rank_code": records.IntegerValue(n)}}
	}
	bulk := records.RecordUpdateMultiple{EntitySet: lifecycleSet, Targets: []records.BulkScalarTarget{target(a.ID, 71), target(b.ID, 72)}}
	check := func(id string, want int) {
		t.Helper()
		var actual int
		if err := operator.pool.QueryRow(ctx, `SELECT rank_code FROM record_data.runtime_lifecycle_rows WHERE id=$1`, id).Scan(&actual); err != nil || actual != want {
			t.Fatalf("bulk row %s %d want %d: %v", id, actual, want, err)
		}
	}
	readRank := func(id string) int {
		t.Helper()
		var n int
		if err := operator.pool.QueryRow(ctx, `SELECT rank_code FROM record_data.runtime_lifecycle_rows WHERE id=$1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	beforeA, beforeB := readRank(a.ID), readRank(b.ID)
	if _, _, err = runtime.ApplyCustomMutations(ctx, actor, []records.CustomMutation{{UpdateMultiple: &bulk}}); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("unauthorized bulk %v", err)
	}
	check(a.ID, beforeA)
	check(b.ID, beforeB)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,'write',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, b.ID, actor.ID)
	if _, _, err = runtime.ApplyCustomMutations(ctx, actor, []records.CustomMutation{{UpdateMultiple: &bulk}}); err != nil {
		t.Fatal(err)
	}
	check(a.ID, 71)
	check(b.ID, 72)
	stale, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback(ctx)
	var count int
	if err = stale.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='write'`, lifecycleTableID, b.ID, actor.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("stale bulk share %d %v", count, err)
	}
	revoke := records.CustomMutation{RevokeShare: &records.ShareTarget{Source: b, Recipient: records.RecordReference{EntitySet: "systemusers", ID: actor.ID}}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{revoke}); err != nil {
		t.Fatal(err)
	}
	bulk.Targets = []records.BulkScalarTarget{target(a.ID, 73), target(b.ID, 74)}
	if err = updateMultipleInTx(ctx, stale, actor, bulk); !customSerializationFailure(err) {
		t.Fatalf("stale bulk write %v", err)
	}
	if err = stale.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	check(a.ID, 71)
	check(b.ID, 72)
	if _, _, err = runtime.ApplyCustomMutations(ctx, actor, []records.CustomMutation{{UpdateMultiple: &bulk}}); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("fresh revoked bulk write %v", err)
	}
	check(a.ID, 71)
	check(b.ID, 72)
}
