package main

import (
	"bytes"
	"database/sql"
	"log"
	"os"
	"time"

	"context"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"strings"
	"testing"
)

func TestListenAddr(t *testing.T) {
	for _, tt := range []struct {
		addr      string
		container bool
		want      string
	}{
		{"", false, "127.0.0.1:8080"},
		{"127.0.0.1:9000", false, "127.0.0.1:9000"},
		{"[::1]:8080", false, "[::1]:8080"},
		{"0.0.0.0:8080", false, ""},
		{"0.0.0.0:8080", true, "0.0.0.0:8080"},
		{":8080", true, ""},
		{"0.0.0.0:", true, ""},
		{"192.0.2.1:8080", true, ""},
		{"[::]:8080", true, ""},
	} {
		got, err := listenAddr(tt.addr, tt.container)
		if got != tt.want || (err != nil) != (tt.want == "") {
			t.Errorf("listenAddr(%q, %t) = %q, %v; want %q", tt.addr, tt.container, got, err, tt.want)
		}
	}
}

func TestMigrationConnectionErrorDoesNotExposeDSN(t *testing.T) {
	const secret = "synthetic-secret-sentinel"
	err := runMigration(context.Background(), secret)
	if err == nil || !strings.Contains(err.Error(), "phase=failed step=connect elapsed=") ||
		strings.Contains(err.Error(), secret) {
		t.Fatalf("unexpected connection diagnostic: %v", err)
	}
}

func TestMigrationHeartbeatStops(t *testing.T) {
	pulses := make(chan struct{}, 16)
	stop := migrationHeartbeat(time.Millisecond, func() {
		select {
		case pulses <- struct{}{}:
		default:
		}
	})
	select {
	case <-pulses:
	case <-time.After(time.Second):
		stop()
		t.Fatal("no heartbeat")
	}
	stop()
	for len(pulses) > 0 {
		<-pulses
	}
	select {
	case <-pulses:
		t.Fatal("heartbeat emitted after stop")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestMigrationContentionDiagnostic(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not set")
	}
	ctx := context.Background()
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
	if err = driver.Lock(); err != nil {
		t.Fatal(err)
	}
	defer driver.Unlock()
	var logs bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(original)
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	err = runMigration(wait, dsn)
	if err == nil || !strings.Contains(err.Error(), "step=waiting-lock") ||
		!strings.Contains(err.Error(), "advisory lock wait expired") ||
		!strings.Contains(logs.String(), "phase=waiting-lock current=unknown") || !strings.Contains(logs.String(), "dirty=unknown") ||
		strings.Contains(logs.String(), "phase=applying") ||
		strings.Contains(logs.String(), dsn) || strings.Contains(err.Error(), dsn) {
		t.Fatalf("unexpected redacted contention diagnostic: %v %s", err, logs.String())
	}
}
