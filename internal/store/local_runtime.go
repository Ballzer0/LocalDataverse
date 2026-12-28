package store

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const localRuntimeRole = "localdataverse_runtime"

// Restrict the Compose-only environment variable to unreserved URL characters.
// This role is for isolated synthetic development, not production credentials.
var localRuntimePassword = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// PostgreSQL accepts a SCRAM verifier in CREATE ROLE PASSWORD. Compute it
// before sending any SQL so the operator's cleartext password is not embedded
// in a statement. Keep the verifier itself out of application diagnostics too.
func scramVerifier(password string) (string, error) {
	const iterations = 4096
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	mac := func(label string) []byte {
		m := hmac.New(sha256.New, salted)
		_, _ = m.Write([]byte(label))
		return m.Sum(nil)
	}
	stored := sha256.Sum256(mac("Client Key"))
	enc := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, enc(salt), enc(stored[:]), enc(mac("Server Key"))), nil
}

// SetupLocalRuntime is an explicit operator-only operation on a dedicated
// local-development database. Unlike init scripts, it also runs on a
// pre-existing volume. Never rotate or elevate a pre-existing role.
// Revocations of PUBLIC DDL rights and grants are one transaction.
func (s *Store) SetupLocalRuntime(ctx context.Context, password string) error {
	if !localRuntimePassword.MatchString(password) {
		return errors.New("local runtime password must use 16–128 URL-safe letters, digits, underscores or hyphens")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return errors.New("local runtime setup could not open operator transaction")
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL search_path=pg_catalog,public,pg_temp`); err != nil {
		return errors.New("local runtime setup could not initialize transaction")
	}
	// Only one provisioner per database, and independent from request locks.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('localdataverse:local-runtime-setup',0))`); err != nil {
		return errors.New("local runtime setup lock failed")
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1)`, localRuntimeRole).Scan(&exists); err != nil {
		return errors.New("local runtime role lookup failed")
	}
	if !exists {
		verifier, err := scramVerifier(password)
		if err != nil {
			return errors.New("local runtime password verifier generation failed")
		}
		// The verifier consists exclusively of the fixed SCRAM syntax and
		// base64 characters. No caller-supplied text enters this SQL directly.
		if _, err = tx.Exec(ctx, "CREATE ROLE "+pgx.Identifier{localRuntimeRole}.Sanitize()+" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '"+verifier+"'"); err != nil {
			return errors.New("local runtime login creation failed")
		}
	}
	var database string
	if err = tx.QueryRow(ctx, `SELECT current_database()`).Scan(&database); err != nil {
		return errors.New("local runtime database lookup failed")
	}
	for _, statement := range []string{
		"REVOKE TEMPORARY,CREATE ON DATABASE " + pgx.Identifier{database}.Sanitize() + " FROM PUBLIC",
		"REVOKE CREATE ON SCHEMA public FROM PUBLIC",
	} {
		if _, err = tx.Exec(ctx, statement); err != nil {
			return errors.New("local runtime database hardening failed")
		}
	}
	// Authenticate pre-existing logins before committing any privilege
	// changes. An incorrect password must not leave partial setup behind.
	if exists {
		if _, err = runtimeIdentity(ctx, tx, localRuntimeRole, false); err != nil {
			return errors.New("existing local runtime login has unsafe privileges")
		}
		pool, err := s.localRuntimePool(ctx, password)
		if err != nil {
			return err
		}
		var user, session string
		err = pool.QueryRow(ctx, `SELECT current_user,session_user`).Scan(&user, &session)
		pool.Close()
		if err != nil || user != localRuntimeRole || session != localRuntimeRole {
			return errors.New("local runtime login verification failed; check password and grants")
		}
	}
	if err = grantRuntimeInTx(ctx, tx, localRuntimeRole); err != nil {
		return errors.New("local runtime grants failed; inspect dedicated login and database privileges using the operator command")
	}
	if err = tx.Commit(ctx); err != nil {
		return errors.New("local runtime grant transaction failed")
	}
	// Verify a new direct connection with the same endpoint and intended
	// runtime credentials. Existing mismatched passwords require an explicit
	// operator fix; the API remains gated and no password is silently reset.
	pool, err := s.localRuntimePool(ctx, password)
	if err != nil {
		return err
	}
	defer pool.Close()
	runtime := &Store{pool: pool}
	if err = runtime.ValidateRuntime(ctx); err != nil {
		return errors.New("local runtime login verification failed; check password and grants")
	}
	return nil
}

func (s *Store) localRuntimePool(ctx context.Context, password string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(s.dsn)
	if err != nil {
		return nil, errors.New("local runtime connection configuration failed")
	}
	cfg.ConnConfig.User = localRuntimeRole
	cfg.ConnConfig.Password = password
	setRuntimeSearchPath(cfg)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("local runtime login connection failed")
	}
	return pool, nil
}

// OpenRuntime configures every pooled session with a fixed search path and
// verifies the actual connected identity before making it available to HTTP.
func OpenRuntime(ctx context.Context, dsn string) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("runtime DATABASE_URL is required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid runtime DATABASE_URL")
	}
	setRuntimeSearchPath(cfg)
	// Validate every new physical connection, including reconnect/failover.
	// Pool.Ping below forces one validation before accepting HTTP requests.
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		return validateRuntimeSession(ctx, c)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("cannot initialize runtime database pool")
	}
	s := &Store{pool: pool}
	if err = pool.Ping(ctx); err != nil {
		s.Close()
		return nil, errors.New("refusing to serve: DATABASE_URL must use a dedicated, correctly provisioned runtime login")
	}
	return s, nil
}

func setRuntimeSearchPath(cfg *pgxpool.Config) {
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_catalog,public,pg_temp"
}
