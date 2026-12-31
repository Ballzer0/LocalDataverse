package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// MigrationProgress contains only catalog version numbers and fixed status
// values. It never contains driver errors, SQL, filenames, or connection details.
type MigrationProgress struct {
	Phase, Current string
	Target         uint
	Dirty          bool
}

const migrationLockWait = 15 * time.Second

// ErrMigrationLockTimeout means contention was actually observed before
// expiration. No migration version or DDL has been changed by this run.
var ErrMigrationLockTimeout = errors.New("migration lock wait expired")
var ErrMigrationLockCanceled = errors.New("migration lock wait canceled")

func (s *Store) Migrate() error { return s.MigrateWithProgress(nil) }

// MigrateWithProgress reports the observed starting version and result, not a
// speculative per-file percentage.
func (s *Store) MigrateWithProgress(report func(MigrationProgress)) error {
	return s.MigrateWithProgressContext(context.Background(), report)
}

// MigrateWithProgressContext bounds the pre-apply connection and lock
// acquisition. Once applying, golang-migrate owns the DDL transaction;
// a startup deadline must not cancel an already-running migration.
func (s *Store) MigrateWithProgressContext(ctx context.Context, report func(MigrationProgress)) error {
	source, err := iofs.New(migrations, "migrations")
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := source.First()
	if err != nil {
		return err
	}
	for {
		next, err := source.Next(target)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return err
		}
		target = next
	}
	db, err := sql.Open("pgx", s.dsn)
	if err != nil {
		return err
	}
	// Use one dedicated session. The PostgreSQL driver in v4.18.3
	// acquires its blocking advisory lock even in WithConnection (before
	// migrate.LockTimeout exists). Acquire that exact same lock first
	// with bounded, cancelable try-locks. PostgreSQL session locks are
	// reentrant, so the driver's own Lock/Unlock takes/releases one
	// additional count; our outer count protects version inspection too.
	defer db.Close()
	db.SetMaxOpenConns(1)
	lockCtx, cancel := context.WithTimeout(ctx, migrationLockWait)
	defer cancel()
	conn, err := db.Conn(lockCtx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var name, schema string
	if err = conn.QueryRowContext(lockCtx, "SELECT current_database(),current_schema()").Scan(&name, &schema); err != nil {
		return err
	}
	lockID, err := migrationAdvisoryID(name, schema)
	if err != nil {
		return err
	}
	if err = waitMigrationLock(lockCtx, conn, lockID, func() {
		if report != nil {
			report(MigrationProgress{Phase: "waiting-lock", Current: "unknown", Target: target})
		}
	}); err != nil {
		return err
	}
	// The session is never reused by the application pool. Close the
	// driver and dedicated sql.DB on every exit, even after a failed
	// transaction. Session termination releases all advisory counts.
	driver, err := postgres.WithConnection(lockCtx, conn, &postgres.Config{
		DatabaseName: name, SchemaName: schema, MigrationsTable: postgres.DefaultMigrationsTable,
	})
	if err != nil {
		return err
	}
	m, err := migrate.NewWithInstance("iofs", source, "postgres", driver)
	if err != nil {
		_ = driver.Close()
		return err
	}
	defer m.Close()
	if err = lockCtx.Err(); err != nil {
		return err
	}
	cancel() // Do not use the pre-apply timeout for a slow, valid DDL migration.
	current, dirty, err := m.Version()
	if err != nil && !errors.Is(err, migrate.ErrNilVersion) {
		return err
	}
	currentLabel := strconv.FormatUint(uint64(current), 10)
	if errors.Is(err, migrate.ErrNilVersion) {
		currentLabel = "unversioned"
	}
	if report != nil {
		report(MigrationProgress{Phase: "applying", Current: currentLabel, Target: target, Dirty: dirty})
	}
	if dirty {
		return migrate.ErrDirty{Version: int(current)}
	}
	if current > target {
		return fmt.Errorf("database migration version %d exceeds binary version %d", current, target)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	up := m.Up()
	if up != nil && !errors.Is(up, migrate.ErrNoChange) {
		return up
	}
	current, dirty, err = m.Version()
	if err != nil {
		return err
	}
	if dirty || current != target {
		return errors.New("migration did not reach a clean target version")
	}
	if report != nil {
		phase := "complete"
		if errors.Is(up, migrate.ErrNoChange) {
			phase = "no-change"
		}
		report(MigrationProgress{Phase: phase, Current: strconv.FormatUint(uint64(current), 10), Target: target})
	}
	return nil
}

// Use the pinned driver's key derivation, including its schema and table
// names. An independent lock namespace would not contend with old binaries.
func migrationAdvisoryID(databaseName, schema string) (int64, error) {
	key, err := database.GenerateAdvisoryLockId(databaseName, schema, postgres.DefaultMigrationsTable)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(key, 10, 64)
}

func waitMigrationLock(ctx context.Context, conn *sql.Conn, id int64, waiting func()) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	observed := false
	contextError := func(err error) error {
		if observed {
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				return ErrMigrationLockTimeout
			case errors.Is(err, context.Canceled):
				return ErrMigrationLockCanceled
			}
		}
		return err
	}
	for {
		var acquired bool
		if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1::bigint)", id).Scan(&acquired); err != nil {
			if ctx.Err() != nil {
				return contextError(ctx.Err())
			}
			return err
		}
		if acquired {
			return nil
		}
		if !observed {
			observed = true
			waiting()
		}
		select {
		case <-ctx.Done():
			return contextError(ctx.Err())
		case <-ticker.C:
		}
	}
}
