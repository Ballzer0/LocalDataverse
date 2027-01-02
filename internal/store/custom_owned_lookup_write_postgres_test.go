package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

func testOwnedLookupRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, source, actor security.Principal, a, b records.RecordReference) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const attr = "7a0a4321-cb72-42c8-9c03-dbafa4123054"
	const rel = "7a0a4321-cb72-42c8-9c03-dbafa4123055"
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ADD COLUMN link_target uuid REFERENCES record_data.runtime_lifecycle_rows(id)`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type) VALUES($1,$2,'link_target','LinkTarget','Lookup')`, attr, lifecycleTableID)
	exec(`INSERT INTO catalog_lookup_targets VALUES($1,'Lookup',$2)`, attr, lifecycleTableID)
	exec(`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation,allow_reference_write,allow_owned_forward_read,allow_owned_forward_write) VALUES($1,'RuntimeOwnedLink',$2,$3,'runtimeLinkedRows','ownedLink',true,true,true,true)`, rel, attr, lifecycleTableID)
	defer func() {
		exec(`DELETE FROM catalog_one_to_many_relationships WHERE id=$1`, rel)
		exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1`, attr)
		exec(`DELETE FROM catalog_attributes WHERE id=$1`, attr)
		exec(`ALTER TABLE record_data.runtime_lifecycle_rows DROP COLUMN link_target`)
	}()
	stale, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback(ctx)
	var count int
	if err = stale.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='read'`, lifecycleTableID, b.ID, actor.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("stale lookup share %d: %v", count, err)
	}
	revoke := records.CustomMutation{RevokeShare: &records.ShareTarget{Source: b, Recipient: records.RecordReference{EntitySet: "systemusers", ID: actor.ID}}}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{revoke}); err != nil {
		t.Fatal(err)
	}
	changes := records.RecordUpdate{ConditionalPatch: true, References: map[string]*records.RecordReference{"ownedLink": &b}}
	if _, err = updateCustomRecordInTx(ctx, stale, actor, a.EntitySet, a.ID, nil, changes, nil); !customSerializationFailure(err) {
		t.Fatalf("stale lookup target Read %v", err)
	}
	if err = stale.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		var actual *string
		if err := operator.pool.QueryRow(ctx, `SELECT link_target::text FROM record_data.runtime_lifecycle_rows WHERE id=$1`, a.ID).Scan(&actual); err != nil || (want == "" && actual != nil) || (want != "" && (actual == nil || *actual != want)) {
			t.Fatalf("lookup state %v want %s: %v", actual, want, err)
		}
	}
	check("")
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", &b); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("revoked target lookup %v", err)
	}
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, b.ID, actor.ID)
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", &b); err != nil {
		t.Fatal(err)
	}
	check(b.ID)
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", &a); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("replacement lookup %v", err)
	}
	check(b.ID)
	// Two competing null-to-distinct-target binds may not both claim
	// success. A retry must recheck the now-non-null current lookup.
	exec(`UPDATE record_data.runtime_lifecycle_rows SET link_target=NULL WHERE id=$1`, a.ID)
	type outcome struct {
		id  string
		err error
	}
	done := make(chan outcome, 2)
	start := make(chan struct{})
	for _, target := range []records.RecordReference{a, b} {
		go func(target records.RecordReference) {
			<-start
			done <- outcome{target.ID, runtime.SetCustomReference(ctx, actor, a, "ownedLink", &target)}
		}(target)
	}
	close(start)
	winner := ""
	for i := 0; i < 2; i++ {
		r := <-done
		if r.err == nil {
			if winner != "" {
				t.Fatal("two competing lookup targets both succeeded")
			}
			winner = r.id
		} else if !errors.Is(r.err, records.ErrNotFound) {
			t.Fatalf("competing lookup bind %v", r.err)
		}
	}
	if winner == "" {
		t.Fatal("no competing lookup winner")
	}
	check(winner)
	// Enable independent reparent/clear capability and bind the old
	// shared parent; target b is not otherwise readable by actor.
	exec(`UPDATE catalog_one_to_many_relationships SET allow_owned_forward_replace=true WHERE id=$1`, rel)
	exec(`UPDATE record_data.runtime_lifecycle_rows SET link_target=$1 WHERE id=$2`, b.ID, a.ID)
	oldShare, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer oldShare.Rollback(ctx)
	if err = oldShare.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='read'`, lifecycleTableID, b.ID, actor.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("old parent snapshot %d %v", count, err)
	}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{revoke}); err != nil {
		t.Fatal(err)
	}
	move := records.RecordUpdate{ConditionalPatch: true, References: map[string]*records.RecordReference{"ownedLink": &a}}
	if _, err = updateCustomRecordInTx(ctx, oldShare, actor, a.EntitySet, a.ID, nil, move, nil); !customSerializationFailure(err) {
		t.Fatalf("stale old parent Read %v", err)
	}
	if err = oldShare.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	check(b.ID)
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", &a); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("denied old parent replace %v", err)
	}
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("denied old parent clear %v", err)
	}
	check(b.ID)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, b.ID, actor.ID)
	// The old binding is discovered optimistically, but a changed
	// source cannot be cleared using the obsolete snapshot.
	oldBinding, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer oldBinding.Rollback(ctx)
	var prior string
	if err = oldBinding.QueryRow(ctx, `SELECT link_target::text FROM record_data.runtime_lifecycle_rows WHERE id=$1`, a.ID).Scan(&prior); err != nil || prior != b.ID {
		t.Fatalf("old binding %s %v", prior, err)
	}
	exec(`UPDATE record_data.runtime_lifecycle_rows SET link_target=id WHERE id=$1`, a.ID)
	clear := records.RecordUpdate{ConditionalPatch: true, References: map[string]*records.RecordReference{"ownedLink": nil}}
	if _, err = updateCustomRecordInTx(ctx, oldBinding, actor, a.EntitySet, a.ID, nil, clear, nil); !customSerializationFailure(err) {
		t.Fatalf("stale old binding %v", err)
	}
	if err = oldBinding.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	check(a.ID)
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", &b); err != nil {
		t.Fatal(err)
	}
	check(b.ID)
	structural := records.RecordUpdate{StructuralOnly: true, Fields: map[string]records.Scalar{"ownedLink": {}}}
	if err = runtime.UpdateCustomRecord(ctx, actor, a.EntitySet, a.ID, structural, nil); !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatalf("structural null bypass %v", err)
	}
	check(b.ID)
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", nil); err != nil {
		t.Fatal(err)
	}
	check("")
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", nil); err != nil {
		t.Fatal(err)
	}
	// The physical nullable contract is checked before attempting DML.
	exec(`UPDATE record_data.runtime_lifecycle_rows SET link_target=id WHERE link_target IS NULL`)
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ALTER COLUMN link_target SET NOT NULL`)
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", nil); !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatalf("nonnullable clear %v", err)
	}
	check(a.ID)
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ALTER COLUMN link_target DROP NOT NULL`)
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", nil); err != nil {
		t.Fatal(err)
	}
	check("")
	exec(`UPDATE catalog_one_to_many_relationships SET allow_reverse_navigation=true,allow_owned_reverse_read=true,allow_reverse_reference_write=true,allow_owned_reverse_write=true WHERE id=$1`, rel)
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, b, "runtimeLinkedRows", a, false); err != nil {
		t.Fatal(err)
	}
	check(b.ID)
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, a, "runtimeLinkedRows", a, true); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("wrong reverse parent %v", err)
	}
	check(b.ID)
	// A stale targeted removal must not detach from a newer parent.
	priorReverse, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer priorReverse.Rollback(ctx)
	if err = priorReverse.QueryRow(ctx, `SELECT link_target::text FROM record_data.runtime_lifecycle_rows WHERE id=$1`, a.ID).Scan(&prior); err != nil || prior != b.ID {
		t.Fatalf("reverse old parent %s %v", prior, err)
	}
	exec(`UPDATE record_data.runtime_lifecycle_rows SET link_target=id WHERE id=$1`, a.ID)
	if err = changeCustomCollectionReference(ctx, priorReverse, actor, b, "runtimeLinkedRows", a, true); !customSerializationFailure(err) {
		t.Fatalf("stale reverse parent %v", err)
	}
	if err = priorReverse.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, b, "runtimeLinkedRows", a, true); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("fresh wrong reverse parent %v", err)
	}
	check(a.ID)
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, a, "runtimeLinkedRows", a, true); err != nil {
		t.Fatal(err)
	}
	check("")
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, b, "runtimeLinkedRows", a, false); err != nil {
		t.Fatal(err)
	}
	// Revoke only the addressed parent Read share in a second
	// transaction; neither reverse removal nor reparent may use it.
	staleReverse, err := runtime.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer staleReverse.Rollback(ctx)
	if err = staleReverse.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND operation='read'`, lifecycleTableID, b.ID, actor.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("reverse share snapshot %d %v", count, err)
	}
	if _, _, err = runtime.ApplyCustomMutations(ctx, source, []records.CustomMutation{revoke}); err != nil {
		t.Fatal(err)
	}
	if err = changeCustomCollectionReference(ctx, staleReverse, actor, b, "runtimeLinkedRows", a, true); !customSerializationFailure(err) {
		t.Fatalf("stale reverse Read %v", err)
	}
	if err = staleReverse.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, b, "runtimeLinkedRows", a, true); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("revoked reverse remove %v", err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, a, "runtimeLinkedRows", a, false); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("revoked old parent reverse reparent %v", err)
	}
	check(b.ID)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, b.ID, actor.ID)
	// Nonnullable relationships may associate but cannot be detached
	// through a reverse collection either.
	exec(`UPDATE record_data.runtime_lifecycle_rows SET link_target=id WHERE link_target IS NULL`)
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ALTER COLUMN link_target SET NOT NULL`)
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, b, "runtimeLinkedRows", a, true); !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatalf("nonnullable reverse remove %v", err)
	}
	check(b.ID)
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ALTER COLUMN link_target DROP NOT NULL`)
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, b, "runtimeLinkedRows", a, true); err != nil {
		t.Fatal(err)
	}
	check("")
	testOwnedBulkRuntime(t, ctx, operator, runtime, source, actor, a, b)
	// The bulk revocation removed the entire direct mask. Restore only
	// Read so directional denial cannot be mistaken for missing Read.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,'read',true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, b.ID, actor.ID)
	const role = "lifecycle-team-share-member"
	exec(`UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation IN ('append','appendto')`, role, lifecycleSet)
	defer exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation IN ('append','appendto')`, role, lifecycleSet)
	exec(`UPDATE catalog_record_routes SET allow_owned_append_shares=true,allow_owned_appendto_shares=true WHERE table_id=$1`, lifecycleTableID)
	defer func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1 AND record_id=$2 AND grantee_id=$3 AND NOT grantee_is_team AND operation IN ('append','appendto')`, lifecycleTableID, b.ID, actor.ID)
		exec(`UPDATE catalog_record_routes SET allow_owned_append_shares=false,allow_owned_appendto_shares=false WHERE table_id=$1`, lifecycleTableID)
	}()
	actor, err = runtime.Principal(ctx, actor.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE record_data.runtime_lifecycle_rows SET link_target=NULL WHERE id IN ($1,$2)`, a.ID, b.ID)
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", &b); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("missing AppendTo share %v", err)
	}
	seedDirection := func(op string) {
		exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) SELECT table_id,record_id,$3,$4,true,generation_id FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, b.ID, actor.ID, op)
	}
	seedDirection("appendto")
	if err = runtime.SetCustomReference(ctx, actor, a, "ownedLink", &b); err != nil {
		t.Fatalf("shared target AppendTo %v", err)
	}
	check(b.ID)
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, b, "runtimeLinkedRows", a, true); err != nil {
		t.Fatalf("shared reverse target AppendTo %v", err)
	}
	check("")
	if err = runtime.SetCustomReference(ctx, actor, b, "ownedLink", &a); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("AppendTo lent Append %v", err)
	}
	seedDirection("append")
	if err = runtime.SetCustomReference(ctx, actor, b, "ownedLink", &a); err != nil {
		t.Fatalf("shared source Append %v", err)
	}
	if err = runtime.ChangeCustomCollectionReference(ctx, actor, a, "runtimeLinkedRows", b, true); err != nil {
		t.Fatalf("shared reverse source Append %v", err)
	}
	var link *string
	if err = operator.pool.QueryRow(ctx, `SELECT link_target::text FROM record_data.runtime_lifecycle_rows WHERE id=$1`, b.ID).Scan(&link); err != nil || link != nil {
		t.Fatalf("reverse shared clear %v %v", link, err)
	}
}
