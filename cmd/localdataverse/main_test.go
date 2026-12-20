package main

import (
	"context"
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
