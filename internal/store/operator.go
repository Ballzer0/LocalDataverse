package store

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

var entraObjectID = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)

const rootBU = "00000000-0000-4000-8000-000000000001"

// BootstrapAdmin grants the locally managed System Administrator role. It is
// a database-operator command, never an HTTP route.
func (s *Store) BootstrapAdmin(ctx context.Context, object string) error {
	if !entraObjectID.MatchString(object) {
		return errors.New("expected the verified Entra user's object GUID")
	}
	object = strings.ToLower(object)
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "INSERT INTO business_units(id) VALUES($1) ON CONFLICT DO NOTHING", rootBU); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, "INSERT INTO principals(id,business_unit) VALUES($1,$2) ON CONFLICT DO NOTHING", object, rootBU); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, "INSERT INTO principal_roles(principal_id,role_id) VALUES($1,'systemadministrator') ON CONFLICT DO NOTHING", object); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
