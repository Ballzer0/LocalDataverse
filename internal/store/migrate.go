package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strconv"

	"github.com/golang-migrate/migrate/v4"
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

func (s *Store) Migrate() error { return s.MigrateWithProgress(nil) }

// MigrateWithProgress reports the observed starting version and result, not a
// speculative per-file percentage. The migrator acquires its normal lock and
// checks the version again before making changes.
func (s *Store) MigrateWithProgress(report func(MigrationProgress)) error {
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
	defer db.Close()
	driver, err := postgres.WithInstance(db, &postgres.Config{})
	if err != nil {
		return err
	}
	m, err := migrate.NewWithInstance("iofs", source, "postgres", driver)
	if err != nil {
		return err
	}
	defer m.Close()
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
