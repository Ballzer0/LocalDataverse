package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5/pgconn"
)

const lifecycleTableID = "7a0a4321-cb72-42c8-9c03-dbafa4123010"
const lifecycleRowID = "7a0a4321-cb72-42c8-9c03-dbafa4123011"
const lifecycleReaderID = "7a0a4321-cb72-42c8-9c03-dbafa4123012"
const lifecycleRole = "lifecycle-fixture-reader"
const lifecycleSet = "runtime_lifecycle_rows"
const lifecycleKeyID = "7a0a4321-cb72-42c8-9c03-dbafa4123013"

// Seed a legacy table/share then opt in with the same locked, versioned
// migration sequence documented for operators. No DDL is issued by Store
// serving methods, and only the migration owner installs triggers.
func setupOwnedLifecycleFixture(t *testing.T, ctx context.Context, s *Store, owner, bu string) func() {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO principals(id,business_unit) VALUES($1,$2)`, lifecycleReaderID, bu)
	exec(`INSERT INTO roles(id) VALUES($1)`, lifecycleRole)
	exec(`INSERT INTO principal_roles VALUES($1,$2)`, lifecycleReaderID, lifecycleRole)
	exec(`INSERT INTO role_grants VALUES($1,$2,'read','basic')`, lifecycleRole, lifecycleSet)
	exec(`CREATE TABLE record_data.runtime_lifecycle_rows(id uuid PRIMARY KEY,title text UNIQUE,_ldv_owner_id uuid,_ldv_owner_team uuid,_ldv_business_unit uuid NOT NULL,note text)`)
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		VALUES($1,'runtime_lifecycle_row','RuntimeLifecycleRow',$2,'id','title','UserOwned',$2)`, lifecycleTableID, lifecycleSet)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id) VALUES
		(gen_random_uuid(),$1,'id','Id','Uniqueidentifier',true),
		(gen_random_uuid(),$1,'title','Title','String',false),
		(gen_random_uuid(),$1,'note','Note','String',false)`, lifecycleTableID)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'lifecycle_title','LifecycleTitle',1)`, lifecycleKeyID, lifecycleTableID)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) SELECT $1,$2,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title'`, lifecycleKeyID, lifecycleTableID)
	exec(`INSERT INTO catalog_record_routes(table_id,relation_name,allow_owned_read) VALUES($1,$2,true)`, lifecycleTableID, lifecycleSet)
	exec(`INSERT INTO record_data.runtime_lifecycle_rows VALUES($1,'legacy',$2,NULL,$3)`, lifecycleRowID, owner, bu)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, lifecycleTableID, lifecycleRowID, lifecycleReaderID)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, q := range []string{
		`LOCK TABLE record_data.runtime_lifecycle_rows IN ACCESS EXCLUSIVE MODE`,
		`SET CONSTRAINTS owned_share_lifecycle_route DEFERRED`,
		`UPDATE catalog_record_routes SET allow_owned_lifecycle=true WHERE table_id='` + lifecycleTableID + `'`,
		`INSERT INTO ldv_internal.custom_record_identities(table_id,record_id,relation_name,primary_id)
			SELECT '` + lifecycleTableID + `',id,'runtime_lifecycle_rows','id' FROM record_data.runtime_lifecycle_rows`,
		`UPDATE custom_record_shares sh SET lifecycle=true,lifecycle_generation=ri.generation_id FROM ldv_internal.custom_record_identities ri WHERE ri.table_id=sh.table_id AND ri.record_id=sh.record_id AND sh.table_id='` + lifecycleTableID + `'`,
		`CREATE TRIGGER ldv_owned_identity_row AFTER INSERT OR UPDATE OR DELETE ON record_data.runtime_lifecycle_rows FOR EACH ROW EXECUTE FUNCTION ldv_internal.track_owned_identity()`,
		`CREATE TRIGGER ldv_owned_identity_truncate BEFORE TRUNCATE ON record_data.runtime_lifecycle_rows FOR EACH STATEMENT EXECUTE FUNCTION ldv_internal.track_owned_identity()`,
		`ALTER TABLE record_data.runtime_lifecycle_rows ENABLE ALWAYS TRIGGER ldv_owned_identity_row`,
		`ALTER TABLE record_data.runtime_lifecycle_rows ENABLE ALWAYS TRIGGER ldv_owned_identity_truncate`,
	} {
		if _, err = tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return func() {
		exec(`DELETE FROM custom_record_shares WHERE table_id=$1`, lifecycleTableID)
		exec(`DELETE FROM ldv_internal.custom_record_identities WHERE table_id=$1`, lifecycleTableID)
		exec(`DROP TABLE record_data.runtime_lifecycle_rows`)
		exec(`DELETE FROM catalog_record_routes WHERE table_id=$1`, lifecycleTableID)
		exec(`DELETE FROM catalog_entity_keys WHERE table_id=$1`, lifecycleTableID)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, lifecycleTableID)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, lifecycleTableID)
		exec(`DELETE FROM role_grants WHERE role_id=$1`, lifecycleRole)
		exec(`DELETE FROM principal_roles WHERE principal_id=$1`, lifecycleReaderID)
		exec(`DELETE FROM roles WHERE id=$1`, lifecycleRole)
		exec(`DELETE FROM principals WHERE id=$1`, lifecycleReaderID)
	}
}

func testOwnedLifecycleRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, owner, bu string) {
	t.Helper()
	p, err := runtime.Principal(ctx, lifecycleReaderID, nil)
	if err != nil || p.Admin {
		t.Fatalf("reader principal %v", err)
	}
	admin, err := runtime.Principal(ctx, owner, nil)
	if err != nil || !admin.Admin {
		t.Fatalf("admin principal %v", err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	generation := func() string {
		t.Helper()
		var value string
		if err := operator.pool.QueryRow(ctx, `SELECT generation_id::text FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, lifecycleRowID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	assertReadable := func(want bool, title string) {
		t.Helper()
		row, err := runtime.CustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil)
		if want {
			if err != nil || row.Values["title"].Value() != title {
				t.Fatalf("tracked shared record %+v %v", row, err)
			}
		} else if !errors.Is(err, records.ErrNotFound) {
			t.Fatalf("stale share allowed: %+v %v", row, err)
		}
	}
	assertCount := func(shares, identities int) {
		t.Helper()
		var s, i int
		err := operator.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM custom_record_shares WHERE table_id=$1),(SELECT count(*) FROM ldv_internal.custom_record_identities WHERE table_id=$1)`, lifecycleTableID).Scan(&s, &i)
		if err != nil || s != shares || i != identities {
			t.Fatalf("share/identity count: %d %d %v want %d %d", s, i, err, shares, identities)
		}
	}
	assertAdvertised := func(want bool) {
		t.Helper()
		sets, err := runtime.CustomReadSets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, set := range sets {
			if set.EntitySet == lifecycleSet {
				found = true
			}
		}
		if found != want {
			t.Fatalf("tracked route advertised=%v want=%v", found, want)
		}
	}
	assertReadable(true, "legacy")
	assertCount(1, 1)
	assertAdvertised(true)
	// The application remains read-only, even for local administrators.
	if err := runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("owned mutation unexpectedly enabled: %v", err)
	}
	// No untracked/unknown identity or route rebinding can admit stale shares.
	currentGeneration := generation()
	for _, tc := range []struct {
		q    string
		args []any
		code string
	}{
		{`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation) VALUES($1,$2,$3,'read')`, []any{lifecycleTableID, lifecycleRowID, owner}, "23503"},
		{`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle) VALUES($1,$2,$3,'read',true)`, []any{lifecycleTableID, lifecycleRowID, owner}, "23514"},
		{`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, []any{lifecycleTableID, "7a0a4321-cb72-42c8-9c03-dbafa4123999", owner, currentGeneration}, "23503"},
		{`UPDATE catalog_record_routes SET allow_owned_lifecycle=false WHERE table_id=$1`, []any{lifecycleTableID}, "23503"},
		{`UPDATE catalog_record_routes SET relation_name='some_other_relation' WHERE table_id=$1`, []any{lifecycleTableID}, "23503"},
		{`UPDATE catalog_tables SET primary_id='other_id' WHERE id=$1`, []any{lifecycleTableID}, "23503"},
	} {
		_, err := operator.pool.Exec(ctx, tc.q, tc.args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != tc.code {
			t.Fatalf("lifecycle constraint not enforced: %s: %v", tc.q, err)
		}
	}
	for _, q := range []string{
		"INSERT INTO ldv_internal.custom_record_identities(table_id,record_id,relation_name,primary_id) VALUES(gen_random_uuid(),gen_random_uuid(),'runtime_lifecycle_rows','id')",
		"UPDATE ldv_internal.custom_record_identities SET record_id=gen_random_uuid()",
		"DELETE FROM ldv_internal.custom_record_identities",
		"SELECT ldv_internal.track_owned_identity()",
		"ALTER TABLE record_data.runtime_lifecycle_rows DISABLE TRIGGER ldv_owned_identity_row",
		"TRUNCATE record_data.runtime_lifecycle_rows",
	} {
		_, err := runtime.pool.Exec(ctx, q)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("runtime lifecycle privilege not denied: %s: %v", q, err)
		}
	}
	// An operator must not truncate a tracked table either.
	if _, err := operator.pool.Exec(ctx, `TRUNCATE record_data.runtime_lifecycle_rows`); err == nil {
		t.Fatal("tracked TRUNCATE allowed")
	}
	if _, err := runtime.pool.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET id=gen_random_uuid() WHERE id=$1`, lifecycleRowID); err == nil {
		t.Fatal("primary identity mutation allowed")
	}
	assertReadable(true, "legacy")
	// If physical trigger configuration becomes invalid, read routes
	// and metadata fail closed, even for a local administrator.
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows DISABLE TRIGGER ldv_owned_identity_row`)
	if _, err := runtime.CustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); err == nil {
		t.Fatal("missing lifecycle gate accepted")
	}
	assertAdvertised(false)
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ENABLE ALWAYS TRIGGER ldv_owned_identity_row`)
	assertAdvertised(true)
	// A missing registry identity excludes the row even for admins.
	exec(`DELETE FROM ldv_internal.custom_record_identities WHERE table_id=$1 AND record_id=$2`, lifecycleTableID, lifecycleRowID)
	if _, err := runtime.CustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("untracked record visible: %v", err)
	}
	if _, err := runtime.pool.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET title='bad' WHERE id=$1`, lifecycleRowID); err == nil {
		t.Fatal("update without identity accepted")
	}
	exec(`INSERT INTO ldv_internal.custom_record_identities(table_id,record_id,relation_name,primary_id) VALUES($1,$2,$3,'id')`, lifecycleTableID, lifecycleRowID, lifecycleSet)
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, lifecycleRowID, lifecycleReaderID, generation())
	// Both a physical delete and its cascaded share removal roll back.
	tx, err := runtime.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `DELETE FROM record_data.runtime_lifecycle_rows WHERE id=$1`, lifecycleRowID); err != nil {
		tx.Rollback(ctx)
		t.Fatal(err)
	}
	var n int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM custom_record_shares WHERE table_id=$1`, lifecycleTableID).Scan(&n); err != nil || n != 0 {
		tx.Rollback(ctx)
		t.Fatalf("transactional cascade %d %v", n, err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertCount(1, 1)
	assertReadable(true, "legacy")
	// Concurrent share insertion holds an actual FK key-share lock.
	// A deletion must wait and cascade even the just-committed fact.
	currentGeneration = generation()
	shareTx, err := operator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer shareTx.Rollback(ctx)
	if _, err = shareTx.Exec(ctx, `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, lifecycleRowID, owner, currentGeneration); err != nil {
		t.Fatal(err)
	}
	deleteDone := make(chan error, 1)
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	go func() {
		_, err := runtime.pool.Exec(deadline, `DELETE FROM record_data.runtime_lifecycle_rows WHERE id=$1`, lifecycleRowID)
		deleteDone <- err
	}()
	waitLock(t, deadline, operator, deleteDone)
	if err = shareTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-deleteDone; err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	// Reuse the identical GUID: a new registry identity never resurrects
	// the old share, but ordinary authorized owner/admin reads still work.
	if _, err = runtime.pool.Exec(ctx, `INSERT INTO record_data.runtime_lifecycle_rows VALUES($1,'new',$2,NULL,$3)`, lifecycleRowID, owner, bu); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 1)
	assertReadable(false, "")
	newGeneration := generation()
	if newGeneration == currentGeneration {
		t.Fatal("reused GUID kept its old generation")
	}
	if _, err := operator.pool.Exec(ctx, `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, lifecycleRowID, lifecycleReaderID, currentGeneration); err == nil {
		t.Fatal("stale-generation share accepted")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Fatalf("unexpected stale generation rejection %v", err)
		}
	}
	assertReadable(false, "")
	if row, err := runtime.CustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); err != nil || row.Values["title"].Value() != "new" {
		t.Fatalf("recreated identity %+v %v", row, err)
	}
	// A delayed share must fail even if deletion and GUID reuse
	// commit in the same transaction.
	delTx, err := runtime.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer delTx.Rollback(ctx)
	if _, err = delTx.Exec(ctx, `DELETE FROM record_data.runtime_lifecycle_rows WHERE id=$1`, lifecycleRowID); err != nil {
		t.Fatal(err)
	}
	if _, err = delTx.Exec(ctx, `INSERT INTO record_data.runtime_lifecycle_rows VALUES($1,'newer',$2,NULL,$3)`, lifecycleRowID, owner, bu); err != nil {
		t.Fatal(err)
	}
	shareDone := make(chan error, 1)
	go func() {
		_, err := operator.pool.Exec(deadline, `INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, lifecycleRowID, lifecycleReaderID, newGeneration)
		shareDone <- err
	}()
	waitLock(t, deadline, operator, shareDone)
	if err = delTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err = <-shareDone; !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("share of deleted identity: %v", err)
	}
	assertCount(0, 1)
	assertReadable(false, "")
	if generation() == newGeneration {
		t.Fatal("same-transaction reuse kept generation")
	}
	// A physical cascading delete must execute the same lifecycle
	// trigger; no special API delete path is needed to clean its shares.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, lifecycleRowID, lifecycleReaderID, generation())
	assertReadable(true, "newer")
	exec(`CREATE TABLE record_data.runtime_lifecycle_parent(id uuid PRIMARY KEY)`)
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ADD COLUMN cascade_parent uuid REFERENCES record_data.runtime_lifecycle_parent(id) ON DELETE CASCADE`)
	defer func() {
		exec(`ALTER TABLE record_data.runtime_lifecycle_rows DROP COLUMN cascade_parent`)
		exec(`DROP TABLE record_data.runtime_lifecycle_parent`)
	}()
	exec(`INSERT INTO record_data.runtime_lifecycle_parent VALUES($1)`, lifecycleRowID)
	exec(`UPDATE record_data.runtime_lifecycle_rows SET cascade_parent=$1 WHERE id=$1`, lifecycleRowID)
	if _, err := operator.pool.Exec(ctx, `TRUNCATE record_data.runtime_lifecycle_parent CASCADE`); err == nil {
		t.Fatal("cascaded truncate bypassed lifecycle")
	}
	assertCount(1, 1)
	exec(`DELETE FROM record_data.runtime_lifecycle_parent WHERE id=$1`, lifecycleRowID)
	assertCount(0, 0)
	assertReadable(false, "")
	// An opted-in API deletion works under the dedicated runtime login;
	// the trigger removes its share/registry with no direct catalog DML.
	if _, err = runtime.pool.Exec(ctx, `INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) VALUES($1,'api-delete',$2,$3)`, lifecycleRowID, owner, bu); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, lifecycleRowID, lifecycleReaderID, generation())
	exec(`UPDATE catalog_record_routes SET allow_owned_delete=true WHERE table_id=$1`, lifecycleTableID)
	if err := runtime.DeleteCustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("read share authorized delete %v", err)
	}
	if err := runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	assertReadable(false, "")
	// Ownership changes contend with the scoped DELETE statement. An
	// old snapshot must not delete the row after reassignment commits.
	exec(`INSERT INTO role_grants VALUES($1,$2,'delete','basic')`, lifecycleRole, lifecycleSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='delete'`, lifecycleRole, lifecycleSet)
	p, err = runtime.Principal(ctx, lifecycleReaderID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.pool.Exec(ctx, `INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) VALUES($1,'reassigned',$2,$3)`, lifecycleRowID, lifecycleReaderID, bu); err != nil {
		t.Fatal(err)
	}
	ownerTx, err := operator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerTx.Rollback(ctx)
	if _, err = ownerTx.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, owner, lifecycleRowID); err != nil {
		t.Fatal(err)
	}
	raceCtx, cancelRace := context.WithTimeout(ctx, 5*time.Second)
	defer cancelRace()
	mutationDone := make(chan error, 1)
	go func() { mutationDone <- runtime.DeleteCustomRecord(raceCtx, p, lifecycleSet, lifecycleRowID, nil) }()
	waitLock(t, raceCtx, operator, mutationDone)
	if err = ownerTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-mutationDone; err == nil {
		t.Fatal("stale ownership allowed deletion")
	}
	assertCount(0, 1)
	assertReadable(false, "")
	if err = runtime.DeleteCustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("reassigned delete %v", err)
	}
	if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	// The alternate-key path retries serialization failures. While the
	// caller is waiting on the actual row lock, reassign it to another
	// owner. The retry must recompute both scopes, not delete a previously
	// resolved GUID or carry authorization over from the old snapshot.
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) VALUES($1,'alternate-race',$2,$3)`, lifecycleRowID, lifecycleReaderID, bu)
	key := records.AlternateKey{"title": records.TextValue("alternate-race")}
	reassign, err := operator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reassign.Rollback(ctx)
	if _, err = reassign.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, owner, lifecycleRowID); err != nil {
		t.Fatal(err)
	}
	alternateCtx, cancelAlternate := context.WithTimeout(ctx, 5*time.Second)
	defer cancelAlternate()
	alternateDone := make(chan error, 1)
	go func() {
		alternateDone <- runtime.DeleteCustomRecordByAlternateKey(alternateCtx, p, lifecycleSet, key, nil)
	}()
	waitLock(t, alternateCtx, operator, alternateDone)
	if err = reassign.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-alternateDone; !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("alternate delete after reassignment: %v", err)
	}
	assertCount(0, 1)
	assertReadable(false, "")
	// Restore only Read via an incarnation-specific share. The separate
	// Basic Delete scope must still deny the reader.
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, lifecycleRowID, lifecycleReaderID, generation())
	assertReadable(true, "alternate-race")
	if err = runtime.DeleteCustomRecordByAlternateKey(ctx, p, lifecycleSet, key, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("alternate delete via read share: %v", err)
	}
	if err = runtime.DeleteCustomRecordByAlternateKey(ctx, admin, lifecycleSet, key, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	// A scoped scalar write uses the real restricted service login and
	// must recompute Write scope on a serialization retry, not trust
	// ownership from an earlier snapshot.
	exec(`UPDATE catalog_record_routes SET allow_owned_update=true WHERE table_id=$1`, lifecycleTableID)
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='title'`, lifecycleTableID)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic')`, lifecycleRole, lifecycleSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='write'`, lifecycleRole, lifecycleSet)
	p, err = runtime.Principal(ctx, lifecycleReaderID, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_id,_ldv_business_unit) VALUES($1,'write-race',$2,$3)`, lifecycleRowID, lifecycleReaderID, bu)
	writeGeneration := generation()
	change := records.RecordUpdate{Fields: map[string]records.Scalar{"title": records.TextValue("write-ok")}}
	if err = runtime.UpdateCustomRecord(ctx, p, lifecycleSet, lifecycleRowID, change, nil); err != nil {
		t.Fatal(err)
	}
	assertReadable(true, "write-ok")
	updateOwner, err := operator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer updateOwner.Rollback(ctx)
	if _, err = updateOwner.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, owner, lifecycleRowID); err != nil {
		t.Fatal(err)
	}
	updateCtx, cancelUpdate := context.WithTimeout(ctx, 5*time.Second)
	defer cancelUpdate()
	updateDone := make(chan error, 1)
	change = records.RecordUpdate{Fields: map[string]records.Scalar{"title": records.TextValue("must-not-change")}}
	go func() {
		updateDone <- runtime.UpdateCustomRecord(updateCtx, p, lifecycleSet, lifecycleRowID, change, nil)
	}()
	waitLock(t, updateCtx, operator, updateDone)
	if err = updateOwner.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-updateDone; !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("owned write after reassignment: %v", err)
	}
	exec(`INSERT INTO custom_record_shares(table_id,record_id,grantee_id,operation,lifecycle,lifecycle_generation) VALUES($1,$2,$3,'read',true,$4)`, lifecycleTableID, lifecycleRowID, lifecycleReaderID, generation())
	assertReadable(true, "write-ok")
	if err = runtime.UpdateCustomRecord(ctx, p, lifecycleSet, lifecycleRowID, change, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("read share authorized write: %v", err)
	}
	if generation() != writeGeneration {
		t.Fatal("write changed incarnation")
	}
	// Alternate update under the restricted login returns the canonical
	// identity and must re-evaluate both scopes and key after contention.
	exec(`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID)
	exec(`UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, lifecycleReaderID, lifecycleRowID)
	alternateWriteKey := records.AlternateKey{"title": records.TextValue("write-ok")}
	note := records.RecordUpdate{Fields: map[string]records.Scalar{"note": records.TextValue("alternate-ok")}}
	actual, err := runtime.UpdateCustomRecordByAlternateKey(ctx, p, lifecycleSet, alternateWriteKey, note, nil)
	if err != nil || actual != lifecycleRowID {
		t.Fatalf("restricted alternate update %s %v", actual, err)
	}
	assertNote := func(want string) {
		t.Helper()
		var actual string
		if err := operator.pool.QueryRow(ctx, `SELECT note FROM record_data.runtime_lifecycle_rows WHERE id=$1`, lifecycleRowID).Scan(&actual); err != nil || actual != want {
			t.Fatalf("note %q want %q: %v", actual, want, err)
		}
	}
	assertNote("alternate-ok")
	note = records.RecordUpdate{Fields: map[string]records.Scalar{"note": records.TextValue("must-not-change")}}
	for _, race := range []struct {
		q     string
		value string
	}{
		{`UPDATE record_data.runtime_lifecycle_rows SET title=$1 WHERE id=$2`, "renamed"},
		{`UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, owner},
	} {
		contender, err := operator.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer contender.Rollback(ctx)
		if _, err = contender.Exec(ctx, race.q, race.value, lifecycleRowID); err != nil {
			t.Fatal(err)
		}
		raceCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		done := make(chan error, 1)
		go func() {
			_, err := runtime.UpdateCustomRecordByAlternateKey(raceCtx, p, lifecycleSet, alternateWriteKey, note, nil)
			done <- err
		}()
		waitLock(t, raceCtx, operator, done)
		if err = contender.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err = <-done; !errors.Is(err, records.ErrNotFound) {
			t.Fatalf("stale alternate update: %v", err)
		}
		cancel()
		assertNote("alternate-ok")
		alternateWriteKey = records.AlternateKey{"title": records.TextValue("renamed")}
	}
	if generation() != writeGeneration {
		t.Fatal("alternate update changed incarnation")
	}
	if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	// Create uses the same narrow active-principal lock under the real
	// service login, and derives the native owner/BU from trusted facts.
	exec(`UPDATE catalog_record_routes SET allow_owned_create=true WHERE table_id=$1`, lifecycleTableID)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='title'`, lifecycleTableID)
	exec(`INSERT INTO role_grants VALUES($1,$2,'create','basic')`, lifecycleRole, lifecycleSet)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='create'`, lifecycleRole, lifecycleSet)
	p, err = runtime.Principal(ctx, lifecycleReaderID, nil)
	if err != nil {
		t.Fatal(err)
	}
	create := records.RecordUpdate{Fields: map[string]records.Scalar{"id": records.TextValue(lifecycleRowID), "title": records.TextValue("created-owned")}}
	created, err := runtime.CreateCustomRecord(ctx, p, lifecycleSet, create)
	if err != nil || created != lifecycleRowID {
		t.Fatalf("restricted owned create %s %v", created, err)
	}
	var actualOwner, actualBU string
	if err = operator.pool.QueryRow(ctx, `SELECT _ldv_owner_id::text,_ldv_business_unit::text FROM record_data.runtime_lifecycle_rows WHERE id=$1`, created).Scan(&actualOwner, &actualBU); err != nil || actualOwner != lifecycleReaderID || actualBU != bu {
		t.Fatalf("owned creation facts %s %s %v", actualOwner, actualBU, err)
	}
	assertCount(0, 1)
	assertReadable(true, "created-owned")
	if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	// Restricted runtime bulk create reuses the caller-owned path and
	// does not return identities from failed transactions.
	exec(`UPDATE catalog_record_routes SET allow_create_multiple=true WHERE table_id=$1`, lifecycleTableID)
	bulk := records.RecordCreateMultiple{EntitySet: lifecycleSet, Targets: []records.BulkScalarTarget{
		{LogicalName: "runtime_lifecycle_row", Fields: map[string]records.Scalar{"title": records.TextValue("bulk-owned-one")}},
		{LogicalName: "runtime_lifecycle_row", Fields: map[string]records.Scalar{"title": records.TextValue("bulk-owned-one")}},
	}}
	if bulkResults, _, err := runtime.ApplyCustomMutations(ctx, p, []records.CustomMutation{{CreateMultiple: &bulk}}); bulkResults != nil || !errors.Is(err, records.ErrCreateConflict) {
		t.Fatalf("restricted duplicate create %v %v", bulkResults, err)
	}
	assertCount(0, 0)
	bulk.Targets[1].Fields["title"] = records.TextValue("bulk-owned-two")
	bulkResults, _, err := runtime.ApplyCustomMutations(ctx, p, []records.CustomMutation{{CreateMultiple: &bulk}})
	if err != nil || len(bulkResults) != 1 || len(bulkResults[0].RecordIDs) != 2 || bulkResults[0].RecordID != "" {
		t.Fatalf("restricted bulk create %v %v", bulkResults, err)
	}
	for i, id := range bulkResults[0].RecordIDs {
		var title, owner string
		if err = operator.pool.QueryRow(ctx, `SELECT title,_ldv_owner_id::text FROM record_data.runtime_lifecycle_rows WHERE id=$1`, id).Scan(&title, &owner); err != nil || owner != lifecycleReaderID || title != []string{"bulk-owned-one", "bulk-owned-two"}[i] {
			t.Fatalf("restricted ordered owner %q %q %v", title, owner, err)
		}
		if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	assertCount(0, 0)
	exec(`UPDATE catalog_record_routes SET allow_create_multiple=false WHERE table_id=$1`, lifecycleTableID)
	// Competing conditional requests for the same native address can
	// create only one caller-owned incarnation, even with overlapping
	// scalar unique constraints. Use the real restricted service login.
	const compositeCreateKeyID = "7a0a4321-cb72-42c8-9c03-dbafa4123014"
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ADD UNIQUE(title,note)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES($1,$2,'lifecycle_composite','LifecycleComposite',2)`, compositeCreateKeyID, lifecycleTableID)
	exec(`INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position) SELECT $1,$2,id,CASE WHEN logical_name='title' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('title','note')`, compositeCreateKeyID, lifecycleTableID)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='note'`, lifecycleTableID)
	// Restricted upsert action retries the whole group and converges for
	// two independently authenticated callers addressing the same row.
	exec(`UPDATE catalog_record_routes SET allow_create_multiple=true,allow_update_multiple=true WHERE table_id=$1`, lifecycleTableID)
	bulkUpsert := records.RecordUpsertMultiple{EntitySet: lifecycleSet, Targets: []records.BulkScalarTarget{
		{LogicalName: "runtime_lifecycle_row", Alternate: records.AlternateKey{"title": records.TextValue("bulk-upsert-race")}, Fields: map[string]records.Scalar{"note": records.TextValue("first")}},
	}}
	duplicate := bulkUpsert
	duplicate.Targets = append(append([]records.BulkScalarTarget(nil), bulkUpsert.Targets...), bulkUpsert.Targets[0])
	if results, _, err := runtime.ApplyCustomMutations(ctx, p, []records.CustomMutation{{UpsertMultiple: &duplicate}}); results != nil || !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatalf("duplicate alias result %v %v", results, err)
	}
	assertCount(0, 0)
	startBulk := make(chan struct{})
	doneBulk := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-startBulk
			_, _, err := runtime.ApplyCustomMutations(ctx, p, []records.CustomMutation{{UpsertMultiple: &bulkUpsert}})
			doneBulk <- err
		}()
	}
	close(startBulk)
	for i := 0; i < 2; i++ {
		if err := <-doneBulk; err != nil {
			t.Fatalf("restricted bulk contender %v", err)
		}
	}
	assertCount(0, 1)
	var bulkID, bulkOwner string
	if err = operator.pool.QueryRow(ctx, `SELECT id::text,_ldv_owner_id::text FROM record_data.runtime_lifecycle_rows WHERE title='bulk-upsert-race'`).Scan(&bulkID, &bulkOwner); err != nil || bulkOwner != lifecycleReaderID {
		t.Fatalf("bulk contender identity %s %v", bulkOwner, err)
	}
	if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, bulkID, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	exec(`UPDATE catalog_record_routes SET allow_create_multiple=false,allow_update_multiple=false WHERE table_id=$1`, lifecycleTableID)

	for _, address := range []records.AlternateKey{
		{"title": records.TextValue("conditional-race")},
		{"title": records.TextValue("composite-race"), "note": records.TextValue("key-note")},
	} {
		type result struct {
			id  string
			err error
		}
		const competitors = 6
		start := make(chan struct{})
		out := make(chan result, competitors)
		raceCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		for i := 0; i < competitors; i++ {
			go func() {
				<-start
				id, err := runtime.CreateCustomRecordByAlternateKeyIfAbsent(raceCtx, p, lifecycleSet, address, records.RecordUpdate{})
				out <- result{id, err}
			}()
		}
		close(start)
		var winner string
		for i := 0; i < competitors; i++ {
			r := <-out
			if r.err == nil {
				if winner != "" || !validCustomGUID(r.id) {
					t.Fatalf("more than one conditional create: %s %s", winner, r.id)
				}
				winner = r.id
			} else if !errors.Is(r.err, records.ErrRecordExists) || r.id != "" {
				t.Fatalf("conditional conflict %s %v", r.id, r.err)
			}
		}
		cancel()
		if winner == "" {
			t.Fatal("conditional create had no winner")
		}
		assertCount(0, 1)
		row, err := runtime.CustomRecordByAlternateKey(ctx, p, lifecycleSet, address, nil)
		if err != nil || row.Values["id"].Value() != winner {
			t.Fatalf("canonical conditional identity %+v %v", row, err)
		}
		if err = operator.pool.QueryRow(ctx, `SELECT _ldv_owner_id::text,_ldv_business_unit::text FROM record_data.runtime_lifecycle_rows WHERE id=$1`, winner).Scan(&actualOwner, &actualBU); err != nil || actualOwner != lifecycleReaderID || actualBU != bu {
			t.Fatalf("conditional owner %s %s %v", actualOwner, actualBU, err)
		}
		if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, winner, nil); err != nil {
			t.Fatal(err)
		}
		assertCount(0, 0)
	}
	// Two competing unconditional upserts at an absent GUID both succeed
	// under the restricted login, creating just one incarnation.
	upsert := records.RecordUpdate{Fields: map[string]records.Scalar{"title": records.TextValue("upsert-race")}}
	upsertCtx, cancelUpsert := context.WithTimeout(ctx, 10*time.Second)
	start := make(chan struct{})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			id, err := runtime.UpsertCustomRecord(upsertCtx, p, lifecycleSet, lifecycleRowID, upsert)
			if err == nil && id != lifecycleRowID {
				err = errors.New("wrong upsert identity")
			}
			results <- err
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatalf("concurrent owned upsert: %v", err)
		}
	}
	cancelUpsert()
	assertCount(0, 1)
	assertReadable(true, "upsert-race")
	upsertGeneration := generation()
	// An actual concurrent ownership change must force a fresh scoped
	// decision; a retry cannot fall back to an unscoped insert/update.
	reassignUpsert, err := operator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reassignUpsert.Rollback(ctx)
	if _, err = reassignUpsert.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, owner, lifecycleRowID); err != nil {
		t.Fatal(err)
	}
	upsertCtx, cancelUpsert = context.WithTimeout(ctx, 5*time.Second)
	defer cancelUpsert()
	done := make(chan error, 1)
	go func() {
		_, err := runtime.UpsertCustomRecord(upsertCtx, p, lifecycleSet, lifecycleRowID, records.RecordUpdate{Fields: map[string]records.Scalar{"title": records.TextValue("forbidden-upsert")}})
		done <- err
	}()
	waitLock(t, upsertCtx, operator, done)
	if err = reassignUpsert.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("stale owned upsert: %v", err)
	}
	if generation() != upsertGeneration {
		t.Fatal("denied upsert changed incarnation")
	}
	var actualTitle string
	if err = operator.pool.QueryRow(ctx, `SELECT title,_ldv_owner_id::text FROM record_data.runtime_lifecycle_rows WHERE id=$1`, lifecycleRowID).Scan(&actualTitle, &actualOwner); err != nil || actualTitle != "upsert-race" || actualOwner != owner {
		t.Fatalf("denied upsert state %s %s %v", actualTitle, actualOwner, err)
	}
	if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	// The same two-branch helper must serialize concurrent upserts
	// through exact alternate-key uniqueness, including an overlapping
	// single-key constraint on the composite key.
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ADD COLUMN rank_code integer NOT NULL DEFAULT 7`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_custom_create,allow_custom_update)
		VALUES(gen_random_uuid(),$1,'rank_code','RankCode','Integer',true,true)`, lifecycleTableID)
	altChange := records.RecordUpdate{Fields: map[string]records.Scalar{"rank_code": records.IntegerValue(8)}}
	for _, address := range []records.AlternateKey{
		{"title": records.TextValue("upsert-alt-race")},
		{"title": records.TextValue("upsert-alt-composite"), "note": records.TextValue("key")},
	} {
		type result struct {
			id  string
			err error
		}
		ctxRace, cancel := context.WithTimeout(ctx, 10*time.Second)
		start := make(chan struct{})
		out := make(chan result, 2)
		for i := 0; i < 2; i++ {
			go func() {
				<-start
				id, err := runtime.UpsertCustomRecordByAlternateKey(ctxRace, p, lifecycleSet, address, altChange)
				out <- result{id, err}
			}()
		}
		close(start)
		first, second := <-out, <-out
		cancel()
		if first.err != nil || second.err != nil || !validCustomGUID(first.id) || first.id != second.id {
			t.Fatalf("concurrent alternate upserts %+v %+v", first, second)
		}
		assertCount(0, 1)
		var rank int
		if err = operator.pool.QueryRow(ctx, `SELECT _ldv_owner_id::text,_ldv_business_unit::text,rank_code FROM record_data.runtime_lifecycle_rows WHERE id=$1`, first.id).Scan(&actualOwner, &actualBU, &rank); err != nil || actualOwner != lifecycleReaderID || actualBU != bu || rank != 8 {
			t.Fatalf("alternate upsert facts %s %s %d %v", actualOwner, actualBU, rank, err)
		}
		// The earlier snapshot may see an owned record, but the
		// mutation must re-evaluate scope when the row lock is released.
		locked, err := operator.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer locked.Rollback(ctx)
		if _, err = locked.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, owner, first.id); err != nil {
			t.Fatal(err)
		}
		ctxRace, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := runtime.UpsertCustomRecordByAlternateKey(ctxRace, p, lifecycleSet, address, records.RecordUpdate{Fields: map[string]records.Scalar{"rank_code": records.IntegerValue(9)}})
			done <- err
		}()
		waitLock(t, ctxRace, operator, done)
		if err = locked.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err = <-done; !errors.Is(err, records.ErrNotFound) {
			t.Fatalf("alternate upsert after reassignment %v", err)
		}
		if err = operator.pool.QueryRow(ctx, `SELECT _ldv_owner_id::text,rank_code FROM record_data.runtime_lifecycle_rows WHERE id=$1`, first.id).Scan(&actualOwner, &rank); err != nil || actualOwner != owner || rank != 8 {
			t.Fatalf("denied alternate upsert changed row %s %d %v", actualOwner, rank, err)
		}
		if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, first.id, nil); err != nil {
			t.Fatal(err)
		}
		assertCount(0, 0)
	}
	// Enable owned versions as a separately reviewed migration, then
	// exercise real row-lock retries using the restricted runtime login.
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()`)
	exec(`CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.runtime_lifecycle_rows FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`)
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows ENABLE ALWAYS TRIGGER ldv_version`)
	exec(`UPDATE catalog_record_routes SET allow_owned_version=true WHERE table_id=$1`, lifecycleTableID)
	if _, err = runtime.CreateCustomRecord(ctx, p, lifecycleSet, create); err != nil {
		t.Fatal(err)
	}
	row, err := runtime.CustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil)
	if err != nil || !validCustomGUID(row.Version) {
		t.Fatalf("restricted version read %+v %v", row, err)
	}
	oldVersion := row.Version
	lockedVersion, err := operator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockedVersion.Rollback(ctx)
	if _, err = lockedVersion.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET rank_code=9 WHERE id=$1`, lifecycleRowID); err != nil {
		t.Fatal(err)
	}
	versionCtx, cancelVersion := context.WithTimeout(ctx, 5*time.Second)
	defer cancelVersion()
	versionDone := make(chan error, 1)
	go func() {
		err := runtime.UpdateCustomRecord(versionCtx, p, lifecycleSet, lifecycleRowID, altChange, &oldVersion)
		versionDone <- err
	}()
	waitLock(t, versionCtx, operator, versionDone)
	if err = lockedVersion.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-versionDone; !errors.Is(err, records.ErrVersionMismatch) {
		t.Fatalf("stale owned token after concurrent update %v", err)
	}
	row, err = runtime.CustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil)
	if err != nil || row.Version == oldVersion || row.Values["rank_code"].Value() != int32(9) {
		t.Fatalf("stale mutation changed versioned row %+v %v", row, err)
	}
	freshVersion := row.Version
	lockedOwner, err := operator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockedOwner.Rollback(ctx)
	if _, err = lockedOwner.Exec(ctx, `UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, owner, lifecycleRowID); err != nil {
		t.Fatal(err)
	}
	deleteCtx, cancelDeleteVersion := context.WithTimeout(ctx, 5*time.Second)
	defer cancelDeleteVersion()
	versionDeleteDone := make(chan error, 1)
	go func() {
		versionDeleteDone <- runtime.DeleteCustomRecord(deleteCtx, p, lifecycleSet, lifecycleRowID, &freshVersion)
	}()
	waitLock(t, deleteCtx, operator, versionDeleteDone)
	if err = lockedOwner.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-versionDeleteDone; !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("reassigned versioned delete revealed token %v", err)
	}
	assertCount(0, 1)
	row, err = runtime.CustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, nil)
	if err != nil || row.Version == freshVersion {
		t.Fatalf("owner update version %+v %v", row, err)
	}
	if err = runtime.DeleteCustomRecord(ctx, admin, lifecycleSet, lifecycleRowID, &row.Version); err != nil {
		t.Fatal(err)
	}
	assertCount(0, 0)
	exec(`UPDATE catalog_record_routes SET allow_owned_version=false WHERE table_id=$1`, lifecycleTableID)
	exec(`DROP TRIGGER ldv_version ON record_data.runtime_lifecycle_rows`)
	exec(`ALTER TABLE record_data.runtime_lifecycle_rows DROP COLUMN _ldv_version`)
	// A principal deactivated while creation is waiting on its lock
	// must not be able to create using the earlier authenticated snapshot.
	deactivate, err := operator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer deactivate.Rollback(ctx)
	if _, err = deactivate.Exec(ctx, `UPDATE principals SET active=false WHERE id=$1`, lifecycleReaderID); err != nil {
		t.Fatal(err)
	}
	createCtx, cancelCreate := context.WithTimeout(ctx, 5*time.Second)
	defer cancelCreate()
	createDone := make(chan error, 1)
	go func() { _, err := runtime.CreateCustomRecord(createCtx, p, lifecycleSet, create); createDone <- err }()
	waitLock(t, createCtx, operator, createDone)
	if err = deactivate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	defer exec(`UPDATE principals SET active=true WHERE id=$1`, lifecycleReaderID)
	if err = <-createDone; !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("deactivated caller create %v", err)
	}
	assertCount(0, 0)
	if _, err = runtime.CreateCustomRecord(ctx, p, lifecycleSet, create); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("stale inactive create %v", err)
	}
	if _, err = runtime.CreateCustomRecordByAlternateKeyIfAbsent(ctx, p, lifecycleSet, records.AlternateKey{"title": records.TextValue("inactive-alias")}, records.RecordUpdate{}); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("inactive alternate create %v", err)
	}
	if _, err = runtime.UpsertCustomRecord(ctx, p, lifecycleSet, lifecycleRowID, upsert); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("stale inactive upsert %v", err)
	}
	if _, err = runtime.UpsertCustomRecordByAlternateKey(ctx, p, lifecycleSet, records.AlternateKey{"title": records.TextValue("inactive-upsert")}, altChange); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("inactive alternate upsert %v", err)
	}
	assertCount(0, 0)
	exec(`UPDATE catalog_record_routes SET allow_owned_create=false,allow_owned_update=false,allow_owned_delete=false WHERE table_id=$1`, lifecycleTableID)
}

// Await a real PostgreSQL lock rather than timing a sleep as proof of
// concurrency. These tests run serially against a disposable database.
func waitLock(t *testing.T, ctx context.Context, operator *Store, done <-chan error) {
	t.Helper()
	for {
		select {
		case err := <-done:
			t.Fatalf("expected FK lock, operation finished: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for FK lock")
		default:
		}
		var blocked bool
		err := operator.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'
			AND (query LIKE '%runtime_lifecycle_rows%' OR query LIKE '%custom_record_shares%' OR query LIKE '%lock_active_principal%'))`).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
