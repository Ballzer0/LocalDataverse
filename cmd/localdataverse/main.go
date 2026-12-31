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
	"syscall"
	"time"

	"github.com/Ballzer0/LocalDataverse/internal/api"
	"github.com/Ballzer0/LocalDataverse/internal/identity"
	"github.com/Ballzer0/LocalDataverse/internal/store"
)

// Standalone requests bind only to loopback. Compose explicitly opts in to an
// IPv4 wildcard inside the container and publishes the port on host loopback.
func listenAddr(addr string, containerBind bool) (string, error) {
	if addr == "" {
		return "127.0.0.1:8080", nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return "", errors.New("HTTP_ADDR must contain an IP address and port")
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() || containerBind && host == "0.0.0.0" {
		return addr, nil
	}
	return "", errors.New("HTTP_ADDR must bind to loopback unless using the Compose container binding")
}

func run() error {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if !((len(args) == 1 && (args[0] == "serve" || args[0] == "migrate" || args[0] == "setup-local-runtime")) || (len(args) == 2 && (args[0] == "bootstrap-admin" || args[0] == "grant-runtime"))) {
		return errors.New("usage: localdataverse [serve | migrate | bootstrap-admin ENTRA_OBJECT_GUID | grant-runtime POSTGRES_LOGIN | setup-local-runtime]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if args[0] == "migrate" {
		return runMigration(start, os.Getenv("DATABASE_URL"))
	}
	var db *store.Store
	var e error
	if args[0] == "serve" {
		db, e = store.OpenRuntime(start, os.Getenv("DATABASE_URL"))
		if e != nil {
			return e
		}
	} else {
		db, e = store.Open(start, os.Getenv("DATABASE_URL"))
		if e != nil {
			return errors.New("cannot open PostgreSQL; verify DATABASE_URL and connectivity")
		}
	}
	defer db.Close()
	switch args[0] {
	case "bootstrap-admin":
		return db.BootstrapAdmin(start, args[1])
	case "grant-runtime":
		return db.GrantRuntime(start, args[1])
	case "setup-local-runtime":
		if e = db.SetupLocalRuntime(start, os.Getenv("LOCALDATAVERSE_RUNTIME_PASSWORD")); e != nil {
			return e
		}
		log.Print("local runtime provisioning complete")
		return nil
	}
	auth, e := identity.NewEntra(start, os.Getenv("ENTRA_TENANT_ID"), os.Getenv("ENTRA_AUDIENCE"), os.Getenv("ENTRA_SCOPE"))
	if e != nil {
		return fmt.Errorf("initialize Entra verifier: %w", e)
	}
	addr, e := listenAddr(os.Getenv("HTTP_ADDR"), os.Getenv("LOCALDATAVERSE_CONTAINER_BIND") == "1")
	if e != nil {
		return e
	}
	h := &http.Server{Addr: addr, Handler: api.New(auth, db, db), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 64 << 10}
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

// Driver errors can include SQL, connection parameters, or data values.
// The CLI deliberately emits only fixed failure reasons and version numbers.
func runMigration(ctx context.Context, dsn string) error {
	start := time.Now()
	elapsed := func() time.Duration { return time.Since(start).Round(time.Millisecond) }
	log.Print("migrate phase=connect")
	db, err := store.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("migrate phase=failed step=connect elapsed=%s: verify DATABASE_URL and PostgreSQL connectivity", elapsed())
	}
	defer db.Close()
	log.Printf("migrate phase=inspect elapsed=%s", elapsed())
	step, reason := "inspect", "could not inspect migration state"
	stopHeartbeat := func() {}
	defer func() { stopHeartbeat() }()
	err = db.MigrateWithProgressContext(ctx, func(p store.MigrationProgress) {
		stopHeartbeat()
		stopHeartbeat = func() {}
		if p.Phase == "waiting-lock" {
			log.Printf("migrate phase=waiting-lock current=unknown target=%d dirty=unknown elapsed=%s", p.Target, elapsed())
		} else {
			log.Printf("migrate phase=%s current=%s target=%d dirty=%t elapsed=%s", p.Phase, p.Current, p.Target, p.Dirty, elapsed())
		}
		step, reason = p.Phase, "verify the migration and database state before retrying"
		switch {
		case p.Phase == "waiting-lock":
			reason = "migration advisory lock is held by another session; check the other migration before retrying"
		case p.Dirty:
			reason = "database is dirty; inspect and recover manually before retrying"
		case p.Phase == "applying":
			stopHeartbeat = migrationHeartbeat(10*time.Second, func() {
				log.Printf("migrate phase=applying status=in-progress starting_version=%s target=%d elapsed=%s", p.Current, p.Target, elapsed())
			})
		}
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrMigrationLockTimeout):
			reason = "migration advisory lock wait expired; check the other migration before retrying"
		case errors.Is(err, store.ErrMigrationLockCanceled):
			reason = "migration advisory lock wait canceled; no migration was applied"
		}
		return fmt.Errorf("migrate phase=failed step=%s elapsed=%s: %s", step, elapsed(), reason)
	}
	return nil
}

// The heartbeat reports elapsed time, never an estimated percentage or
// current migration file. Stop and join before the terminal diagnostic.
func migrationHeartbeat(interval time.Duration, pulse func()) func() {
	stop, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				pulse()
			case <-stop:
				return
			}
		}
	}()
	return func() {
		close(stop)
		<-finished
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
