package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Ballzer0/LocalDataverse/internal/api"
	"github.com/Ballzer0/LocalDataverse/internal/identity"
	"github.com/Ballzer0/LocalDataverse/internal/store"
)

var uuid = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)

const rootBU = "00000000-0000-4000-8000-000000000001"

func bootstrap(ctx context.Context, db *store.Store, object string) error {
	if !uuid.MatchString(object) {
		return errors.New("expected the verified Entra user's object GUID")
	}
	tx, e := db.Pool.Begin(ctx)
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
func run() error {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if !((len(args) == 1 && (args[0] == "serve" || args[0] == "migrate")) || (len(args) == 2 && args[0] == "bootstrap-admin")) {
		return errors.New("usage: localdataverse [serve | migrate | bootstrap-admin ENTRA_OBJECT_GUID]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, e := store.Open(start, os.Getenv("DATABASE_URL"))
	if e != nil {
		return errors.New("cannot open PostgreSQL; verify DATABASE_URL and connectivity")
	}
	defer db.Close()
	switch args[0] {
	case "migrate":
		return db.Migrate()
	case "bootstrap-admin":
		return bootstrap(start, db, strings.ToLower(args[1]))
	}
	auth, e := identity.NewEntra(start, os.Getenv("ENTRA_TENANT_ID"), os.Getenv("ENTRA_AUDIENCE"), os.Getenv("ENTRA_SCOPE"))
	if e != nil {
		return fmt.Errorf("initialize Entra verifier: %w", e)
	}
	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	host, _, e := net.SplitHostPort(addr)
	if e != nil {
		return errors.New("HTTP_ADDR must be a loopback host and port")
	}
	parsed := net.ParseIP(host)
	if parsed == nil || !parsed.IsLoopback() {
		return errors.New("bind to a loopback IP; use an HTTPS reverse proxy for remote access")
	}
	h := &http.Server{Addr: addr, Handler: api.New(auth, db), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 64 << 10}
	done := make(chan error, 1)
	go func() { done <- h.ListenAndServe() }()
	log.Printf("LocalDataverse listening on %s", addr)
	select {
	case e := <-done:
		if !errors.Is(e, http.ErrServerClosed) {
			return e
		}
		return nil
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return h.Shutdown(shutdown)
	}
}
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
