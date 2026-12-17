package main

import "testing"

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
