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
func testOwnedManyToManyWriteRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, source security.Principal, member, row string) {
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
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, row, member)
	}
	seed()
	actor, err := runtime.Principal(ctx, member, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, b := records.RecordReference{EntitySet: lifecycleSet, ID: own}, records.RecordReference{EntitySet: lifecycleSet, ID: row}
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
	if err = changeCustomCollectionReference(ctx, stale, actor, a, "ownedEdgeOut", b, false); !customSerializationFailure(err) {
		t.Fatalf("stale owned edge after revoke %v", err)
	}
	if err = stale.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, a, "ownedEdgeOut", b, false); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("revoked edge %v", err)
	}
	seed()
	// Opposite directions use stable lock order and idempotent edge insert.
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	go func() {
		<-start
		outcomes <- runtime.ChangeCustomCollectionReference(ctx, actor, a, "ownedEdgeOut", b, false)
	}()
	go func() {
		<-start
		outcomes <- runtime.ChangeCustomCollectionReference(ctx, actor, b, "ownedEdgeIn", a, false)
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
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, b, "ownedEdgeIn", a, true); err != nil {
		t.Fatal(err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, a, "ownedEdgeOut", b, true); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("absent edge removal %v", err)
	}
}
