// Package store persists the LocalDataverse account slice and its local policy.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var (
	ErrForbidden = errors.New("operation not permitted")
	ErrNotFound  = errors.New("record not found")
	ErrListLimit = errors.New("account scan limit reached")
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	Pool *pgxpool.Pool
	dsn  string
}

func Open(ctx context.Context, dsn string) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("database connection string is required")
	}
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err = p.Ping(ctx); err != nil {
		p.Close()
		return nil, err
	}
	return &Store{Pool: p, dsn: dsn}, nil
}

func (s *Store) Close() { s.Pool.Close() }

func (s *Store) Migrate() error {
	source, e := iofs.New(migrations, "migrations")
	if e != nil {
		return e
	}
	defer source.Close()
	db, e := sql.Open("pgx", s.dsn)
	if e != nil {
		return e
	}
	defer db.Close()
	driver, e := postgres.WithInstance(db, &postgres.Config{})
	if e != nil {
		return e
	}
	m, e := migrate.NewWithInstance("iofs", source, "postgres", driver)
	if e != nil {
		return e
	}
	defer m.Close()
	e = m.Up()
	if errors.Is(e, migrate.ErrNoChange) {
		return nil
	}
	return e
}

// Each group role retains its assigned business unit and basic inheritance setting.
// Tokens attest group membership only; local assignments alone convey privileges.
const assigned = `WITH assigned AS (
 SELECT pr.role_id,p.business_unit,NULL::uuid AS team,true AS direct_basic
 FROM principal_roles pr JOIN principals p ON p.id=pr.principal_id WHERE p.id=$1::uuid AND p.active
 UNION ALL
 SELECT gr.role_id,gr.business_unit,gr.group_id,gr.direct_basic
 FROM group_roles gr WHERE gr.group_id::text=ANY($2::text[])
)`

func (s *Store) Principal(ctx context.Context, oid string, groups []string) (security.Principal, error) {
	var p security.Principal
	tx, e := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return p, e
	}
	defer tx.Rollback(ctx)
	e = tx.QueryRow(ctx, `SELECT id::text FROM principals WHERE id=$1::uuid AND active`, oid).Scan(&p.ID)
	if errors.Is(e, pgx.ErrNoRows) {
		return p, ErrForbidden
	}
	if e != nil {
		return p, e
	}
	p.Teams = append([]string(nil), groups...)
	e = tx.QueryRow(ctx, assigned+` SELECT COALESCE(bool_or(r.admin),false) FROM assigned a JOIN roles r ON r.id=a.role_id`, oid, groups).Scan(&p.Admin)
	if e != nil {
		return security.Principal{}, e
	}
	rows, e := tx.Query(ctx, assigned+` SELECT g.entity,g.operation,g.depth,a.business_unit::text,COALESCE(a.team::text,''),a.direct_basic FROM assigned a JOIN role_grants g ON g.role_id=a.role_id`, oid, groups)
	if e != nil {
		return security.Principal{}, e
	}
	for rows.Next() {
		var g security.Grant
		if e = rows.Scan(&g.Entity, &g.Operation, &g.Depth, &g.BusinessUnit, &g.Team, &g.DirectBasic); e != nil {
			rows.Close()
			return security.Principal{}, e
		}
		p.Grants = append(p.Grants, g)
	}
	if e = rows.Err(); e != nil {
		return security.Principal{}, e
	}
	rows, e = tx.Query(ctx, assigned+` SELECT DISTINCT g.entity,g.field,g.operation FROM assigned a JOIN role_field_grants g ON g.role_id=a.role_id`, oid, groups)
	if e != nil {
		return security.Principal{}, e
	}
	for rows.Next() {
		var g security.FieldGrant
		if e = rows.Scan(&g.Entity, &g.Field, &g.Operation); e != nil {
			rows.Close()
			return security.Principal{}, e
		}
		p.Fields = append(p.Fields, g)
	}
	if e = rows.Err(); e != nil {
		return security.Principal{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return security.Principal{}, e
	}
	return p, nil
}

type Account struct {
	ID, OwnerID, BusinessUnit, OwnerTeam, Name string
	Secret                                     *string
}

const entity = "accounts"
const field = "secret"

// The database does not hand back secured content when the caller cannot read it.
const accountQuery = `SELECT a.id::text,COALESCE(a.owner_id::text,''),a.business_unit::text,
 COALESCE(a.owner_team::text,''),a.name,CASE WHEN $2::bool THEN a.secret ELSE NULL END,
 ARRAY(WITH RECURSIVE ancestors(id) AS (
  SELECT parent_id FROM business_units WHERE id=a.business_unit AND parent_id IS NOT NULL
  UNION SELECT b.parent_id FROM business_units b JOIN ancestors x ON x.id=b.id WHERE b.parent_id IS NOT NULL
 ) SELECT id::text FROM ancestors),
 EXISTS(SELECT 1 FROM account_shares sh WHERE sh.account_id=a.id AND sh.operation=$4::text
 AND ((NOT sh.grantee_is_team AND sh.grantee_id=$1::uuid) OR (sh.grantee_is_team AND sh.grantee_id::text=ANY($3::text[]))))
 FROM accounts a`

type scanner interface{ Scan(...any) error }

func scanAccount(row scanner) (a Account, r security.Record, e error) {
	e = row.Scan(&a.ID, &a.OwnerID, &a.BusinessUnit, &a.OwnerTeam, &a.Name, &a.Secret, &r.Ancestors, &r.Shared)
	r.OwnerID, r.OwnerTeam, r.BusinessUnit = a.OwnerID, a.OwnerTeam, a.BusinessUnit
	return
}

func (s *Store) Accounts(ctx context.Context, p security.Principal) ([]Account, error) {
	if !security.HasPrivilege(p, entity, "read") {
		return nil, ErrForbidden
	}
	const limit = 10000
	rows, e := s.Pool.Query(ctx, accountQuery+` ORDER BY a.id LIMIT 10001`, p.ID, security.CanField(p, entity, field, "read", true), p.Teams, "read")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := make([]Account, 0)
	scanned := 0
	for rows.Next() {
		scanned++
		if scanned > limit {
			return nil, ErrListLimit
		}
		a, r, e := scanAccount(rows)
		if e != nil {
			return nil, e
		}
		if security.Can(p, entity, "read", r) {
			out = append(out, a)
		}
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	return out, nil
}

type fetcher interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func fetch(ctx context.Context, q fetcher, p security.Principal, id, op string, lock bool) (Account, error) {
	if !security.HasPrivilege(p, entity, op) {
		return Account{}, ErrForbidden
	}
	stmt := accountQuery + ` WHERE a.id=$5::uuid`
	if lock {
		stmt += ` FOR UPDATE OF a`
	}
	a, r, e := scanAccount(q.QueryRow(ctx, stmt, p.ID, op == "read" && security.CanField(p, entity, field, "read", true), p.Teams, op, id))
	if errors.Is(e, pgx.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if e != nil {
		return Account{}, e
	}
	if !security.Can(p, entity, op, r) {
		return Account{}, ErrNotFound
	}
	return a, nil
}
func (s *Store) Account(ctx context.Context, p security.Principal, id string) (Account, error) {
	return fetch(ctx, s.Pool, p, id, "read", false)
}
func (s *Store) CreateAccount(ctx context.Context, p security.Principal, name string, secret *string) (Account, error) {
	if secret != nil && !security.CanField(p, entity, field, "create", true) {
		return Account{}, ErrForbidden
	}
	tx, e := s.Pool.Begin(ctx)
	if e != nil {
		return Account{}, e
	}
	defer tx.Rollback(ctx)
	var a Account
	var ancestors []string
	e = tx.QueryRow(ctx, `SELECT p.business_unit::text,ARRAY(WITH RECURSIVE parents(id) AS (
 SELECT parent_id FROM business_units WHERE id=p.business_unit AND parent_id IS NOT NULL
 UNION SELECT b.parent_id FROM business_units b JOIN parents t ON b.id=t.id WHERE b.parent_id IS NOT NULL
 ) SELECT id::text FROM parents) FROM principals p WHERE p.id=$1::uuid AND p.active FOR SHARE OF p`, p.ID).Scan(&a.BusinessUnit, &ancestors)
	if errors.Is(e, pgx.ErrNoRows) {
		return Account{}, ErrForbidden
	}
	if e != nil {
		return Account{}, e
	}
	a.OwnerID, a.Name = p.ID, name
	if !security.Can(p, entity, "create", security.Record{OwnerID: p.ID, BusinessUnit: a.BusinessUnit, Ancestors: ancestors}) {
		return Account{}, ErrForbidden
	}
	e = tx.QueryRow(ctx, `INSERT INTO accounts(owner_id,business_unit,name,secret) VALUES($1::uuid,$2::uuid,$3,$4) RETURNING id::text`, p.ID, a.BusinessUnit, name, secret).Scan(&a.ID)
	if e != nil {
		return Account{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return Account{}, e
	}
	if security.CanField(p, entity, field, "read", true) && security.Can(p, entity, "read", security.Record{OwnerID: p.ID, BusinessUnit: a.BusinessUnit, Ancestors: ancestors}) {
		a.Secret = secret
	}
	return a, nil
}
func (s *Store) PatchAccount(ctx context.Context, p security.Principal, id string, name *string, secret **string) error {
	if secret != nil && !security.CanField(p, entity, field, "write", true) {
		return ErrForbidden
	}
	tx, e := s.Pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = fetch(ctx, tx, p, id, "write", true); e != nil {
		return e
	}
	var nv *string
	if secret != nil {
		nv = *secret
	}
	_, e = tx.Exec(ctx, `UPDATE accounts SET name=COALESCE($2::text,name),secret=CASE WHEN $3::bool THEN $4::text ELSE secret END WHERE id=$1::uuid`, id, name, secret != nil, nv)
	if e != nil {
		return fmt.Errorf("update account: %w", e)
	}
	return tx.Commit(ctx)
}
func (s *Store) DeleteAccount(ctx context.Context, p security.Principal, id string) error {
	tx, e := s.Pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = fetch(ctx, tx, p, id, "delete", true); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `DELETE FROM accounts WHERE id=$1::uuid`, id); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
