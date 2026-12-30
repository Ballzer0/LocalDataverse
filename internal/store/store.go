// Package store persists the LocalDataverse account slice and its local policy.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var _ records.Backend = (*Store)(nil)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	pool *pgxpool.Pool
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
	return &Store{pool: p, dsn: dsn}, nil
}

func (s *Store) Close() { s.pool.Close() }

// A verified group claim maps to a local team only through the
// migration/operator-managed registry. A registered local team ID is
// reserved: a coincidentally equal, unrelated signed group claim must
// never impersonate it. Unregistered groups retain legacy behavior;
// registered inactive groups have no legacy fallback.
const groupMembership = `WITH signed_groups AS (
 SELECT DISTINCT signed.group_id::uuid AS group_id FROM unnest($1::text[]) AS signed(group_id)
), group_membership AS (
 SELECT t.entra_group_id AS group_id,t.id AS team_id
 FROM public.group_teams t JOIN signed_groups signed ON signed.group_id=t.entra_group_id WHERE t.active
 UNION
 SELECT signed.group_id,signed.group_id FROM signed_groups signed
 WHERE NOT EXISTS(SELECT 1 FROM public.group_teams t WHERE t.id=signed.group_id OR t.entra_group_id=signed.group_id)
)`

// Each group role retains its independently assigned BU and inheritance
// setting. Signed membership alone provides no role or field grant.
const assigned = groupMembership + `, assigned AS (
 SELECT pr.role_id,p.business_unit,NULL::uuid AS team,true AS direct_basic
 FROM principal_roles pr JOIN principals p ON p.id=pr.principal_id WHERE p.id=$2::uuid AND p.active
 UNION ALL
 SELECT gr.role_id,gr.business_unit,m.team_id,gr.direct_basic
 FROM group_roles gr JOIN group_membership m ON m.group_id=gr.group_id
)`

func (s *Store) Principal(ctx context.Context, oid string, groups []string) (security.Principal, error) {
	var p security.Principal
	for _, group := range groups {
		if !validCustomGUID(group) {
			return p, records.ErrForbidden
		}
	}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return p, e
	}
	defer tx.Rollback(ctx)
	e = tx.QueryRow(ctx, `SELECT id::text, ui_language_id FROM principals WHERE id=$1::uuid AND active`, oid).Scan(&p.ID, &p.UILanguageID)
	if errors.Is(e, pgx.ErrNoRows) {
		return p, records.ErrForbidden
	}
	if e != nil {
		return p, e
	}
	memberships, e := tx.Query(ctx, groupMembership+` SELECT DISTINCT team_id::text FROM group_membership ORDER BY team_id::text`, groups)
	if e != nil {
		return security.Principal{}, e
	}
	p.Teams, e = pgx.CollectRows(memberships, pgx.RowTo[string])
	if e != nil {
		return security.Principal{}, e
	}
	e = tx.QueryRow(ctx, assigned+` SELECT COALESCE(bool_or(r.admin),false) FROM assigned a JOIN roles r ON r.id=a.role_id`, groups, oid).Scan(&p.Admin)
	if e != nil {
		return security.Principal{}, e
	}
	rows, e := tx.Query(ctx, assigned+` SELECT g.entity,g.operation,g.depth,a.business_unit::text,COALESCE(a.team::text,''),a.direct_basic FROM assigned a JOIN role_grants g ON g.role_id=a.role_id`, groups, oid)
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
	rows, e = tx.Query(ctx, assigned+` SELECT DISTINCT g.entity,g.field,g.operation FROM assigned a JOIN role_field_grants g ON g.role_id=a.role_id`, groups, oid)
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
 FROM ONLY accounts a`

type scanner interface{ Scan(...any) error }

func scanAccount(row scanner) (a records.Account, r security.Record, e error) {
	e = row.Scan(&a.ID, &r.OwnerID, &r.BusinessUnit, &r.OwnerTeam, &a.Name, &a.Secret, &r.Ancestors, &r.Shared)
	return
}

func (s *Store) Accounts(ctx context.Context, p security.Principal) ([]records.Account, error) {
	if !security.HasPrivilege(p, entity, "read") {
		return nil, records.ErrForbidden
	}
	const limit = 10000
	rows, e := s.pool.Query(ctx, accountQuery+` ORDER BY a.id LIMIT 10001`, p.ID, security.CanField(p, entity, field, "read", true), p.Teams, "read")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := make([]records.Account, 0)
	scanned := 0
	for rows.Next() {
		scanned++
		if scanned > limit {
			return nil, records.ErrListLimit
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

func fetch(ctx context.Context, q fetcher, p security.Principal, id, op string, lock bool) (records.Account, error) {
	if !security.HasPrivilege(p, entity, op) {
		return records.Account{}, records.ErrForbidden
	}
	stmt := accountQuery + ` WHERE a.id=$5::uuid`
	if lock {
		stmt += ` FOR UPDATE OF a`
	}
	a, r, e := scanAccount(q.QueryRow(ctx, stmt, p.ID, op == "read" && security.CanField(p, entity, field, "read", true), p.Teams, op, id))
	if errors.Is(e, pgx.ErrNoRows) {
		return records.Account{}, records.ErrNotFound
	}
	if e != nil {
		return records.Account{}, e
	}
	if !security.Can(p, entity, op, r) {
		return records.Account{}, records.ErrNotFound
	}
	return a, nil
}
func (s *Store) Account(ctx context.Context, p security.Principal, id string) (records.Account, error) {
	return fetch(ctx, s.pool, p, id, "read", false)
}
func (s *Store) CreateAccount(ctx context.Context, p security.Principal, name string, secret *string) (records.Account, error) {
	if secret != nil && !security.CanField(p, entity, field, "create", true) {
		return records.Account{}, records.ErrForbidden
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return records.Account{}, e
	}
	defer tx.Rollback(ctx)
	var a records.Account
	facts, e := lockCallerOwnership(ctx, tx, p)
	if e != nil {
		return records.Account{}, e
	}
	a.Name = name
	if !security.Can(p, entity, "create", facts) {
		return records.Account{}, records.ErrForbidden
	}
	e = tx.QueryRow(ctx, `INSERT INTO accounts(owner_id,business_unit,name,secret) VALUES($1::uuid,$2::uuid,$3,$4) RETURNING id::text`, p.ID, facts.BusinessUnit, name, secret).Scan(&a.ID)
	if e != nil {
		return records.Account{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return records.Account{}, e
	}
	if security.CanField(p, entity, field, "read", true) && security.Can(p, entity, "read", facts) {
		a.Secret = secret
	}
	return a, nil
}
func (s *Store) PatchAccount(ctx context.Context, p security.Principal, id string, name *string, secret **string) error {
	if secret != nil && !security.CanField(p, entity, field, "write", true) {
		return records.ErrForbidden
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = fetch(ctx, tx, p, id, "write", true); e != nil {
		return e
	}
	if e = validateRecordEffectsOnOwnedRoutes(ctx, tx, "public", "accounts", false); e != nil {
		return e
	}
	var nv *string
	if secret != nil {
		nv = *secret
	}
	_, e = tx.Exec(ctx, `UPDATE ONLY accounts SET name=COALESCE($2::text,name),secret=CASE WHEN $3::bool THEN $4::text ELSE secret END WHERE id=$1::uuid`, id, name, secret != nil, nv)
	if e != nil {
		return fmt.Errorf("update account: %w", e)
	}
	return tx.Commit(ctx)
}
func (s *Store) DeleteAccount(ctx context.Context, p security.Principal, id string) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = fetch(ctx, tx, p, id, "delete", true); e != nil {
		return e
	}
	if e = validateRecordEffectsOnOwnedRoutes(ctx, tx, "public", "accounts", true); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `DELETE FROM ONLY accounts WHERE id=$1::uuid`, id); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
