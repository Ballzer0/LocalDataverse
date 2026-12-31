package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4/database/postgres"
)

// Use the actual pinned upstream driver as the competing session, not a
// second independently implemented lock key that could accidentally agree
// with itself. Test deadlines cover waiting only, not DDL.
func TestMigrationLockContention(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(); err != nil {
		t.Fatal(err)
	}
	holder, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	driver, err := postgres.WithConnection(ctx, conn, &postgres.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	var version, after uint
	var dirty, afterDirty bool
	if err = s.pool.QueryRow(ctx, "SELECT version,dirty FROM schema_migrations").Scan(&version, &dirty); err != nil || dirty {
		t.Fatalf("initial migration state %d %t %v", version, dirty, err)
	}
	if err = driver.Lock(); err != nil {
		t.Fatal(err)
	}
	locked := true
	defer func() {
		if locked {
			_ = driver.Unlock()
		}
	}()
	waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var progress []MigrationProgress
	start := time.Now()
	err = s.MigrateWithProgressContext(waitCtx, func(p MigrationProgress) { progress = append(progress, p) })
	elapsed := time.Since(start)
	if !errors.Is(err, ErrMigrationLockTimeout) || elapsed > 3*time.Second ||
		len(progress) != 1 || progress[0].Phase != "waiting-lock" || progress[0].Current != "unknown" || progress[0].Target != version {
		t.Fatalf("contention was not bounded or accurately classified: %v %v %+v", err, elapsed, progress)
	}
	if err = s.pool.QueryRow(ctx, "SELECT version,dirty FROM schema_migrations").Scan(&after, &afterDirty); err != nil || after != version || afterDirty != dirty {
		t.Fatalf("timed-out contender changed migration version: %d %t %v", after, afterDirty, err)
	}
	// Release a real incumbent on the observed contention callback.
	// The subsequent acquire must re-use the same session throughout
	// constructor, version inspection, no-op and final close.
	progress = nil
	err = s.MigrateWithProgressContext(ctx, func(p MigrationProgress) {
		progress = append(progress, p)
		if p.Phase == "waiting-lock" {
			if e := driver.Unlock(); e != nil {
				t.Fatal(e)
			}
			locked = false
		}
	})
	if err != nil || len(progress) != 3 || progress[0].Phase != "waiting-lock" || progress[1].Phase != "applying" || progress[2].Phase != "no-change" {
		t.Fatalf("release did not permit one clean migration pass: %v %+v", err, progress)
	}
	// Verify the extra reentrant lock count disappeared with the
	// migration connection. A nonblocking probe avoids a hanging test
	// even if a regression leaves it locked.
	var name, schema string
	if err = conn.QueryRowContext(ctx, "SELECT current_database(),current_schema()").Scan(&name, &schema); err != nil {
		t.Fatal(err)
	}
	id, err := migrationAdvisoryID(name, schema)
	if err != nil {
		t.Fatal(err)
	}
	var acquired bool
	if err = conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1::bigint)", id).Scan(&acquired); err != nil || !acquired {
		t.Fatalf("migration session leaked a lock: %t %v", acquired, err)
	}
	if _, err = conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1::bigint)", id); err != nil {
		t.Fatal(err)
	}
}
