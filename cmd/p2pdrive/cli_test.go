package main

import "testing"

// TestRunExitCodes 覆盖 cmd/p2pdrive 的子命令分发 / flag 解析 / 退出码（在 CI 的 go test 里跑）。
func TestRunExitCodes(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"no args", nil, exitUsage},
		{"unknown command", []string{"nope"}, exitUsage},
		{"help", []string{"--help"}, exitOK},
		{"id ok flag", []string{"id", "--storage", "/tmp/x"}, exitError},
		{"id extra arg", []string{"id", "extra"}, exitUsage},
		{"unknown flag", []string{"id", "--nope"}, exitUsage},
		{"ingest missing collection", []string{"ingest", "file.bin"}, exitUsage},
		{"ingest flag after positional", []string{"ingest", "file.bin", "--collection", "colA"}, exitError},
		{"share bad sub", []string{"share", "nope"}, exitUsage},
		{"share set no root", []string{"share", "set"}, exitUsage},
		{"share show", []string{"share", "show"}, exitError},
		{"token missing scope", []string{"token"}, exitUsage},
		{"token ok", []string{"token", "--scope", "colA", "--ttl", "1h"}, exitError},
		{"serve hy2 no bandwidth", []string{"serve", "--proto", "hy2"}, exitUsage},
		{"serve hy2 with bandwidth", []string{"serve", "--proto", "hy2", "--bandwidth", "10"}, exitError},
		{"ls missing uri", []string{"ls"}, exitUsage},
		{"ls uri flag after positional", []string{"ls", "p2pdrive://x", "--json"}, exitError},
		{"pull missing path", []string{"pull", "p2pdrive://x"}, exitUsage},
		{"pull ok", []string{"pull", "p2pdrive://x", "colA/a.bin", "--out", "/tmp/out"}, exitError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(tc.args); got != tc.want {
				t.Fatalf("run(%v) = %d, want %d", tc.args, got, tc.want)
			}
		})
	}
}

func TestDefaultStorage(t *testing.T) {
	t.Setenv("P2PDRIVE_STORAGE", "/tmp/pd-test")
	if got := defaultStorage(); got != "/tmp/pd-test" {
		t.Fatalf("defaultStorage() = %q, want /tmp/pd-test", got)
	}
}

func TestEnvDefault(t *testing.T) {
	t.Setenv("P2PDRIVE_SIGNAL", "")
	if got := envDefault("P2PDRIVE_SIGNAL", "fallback"); got != "fallback" {
		t.Fatalf("envDefault fallback = %q", got)
	}
	t.Setenv("P2PDRIVE_SIGNAL", "wss://signal.example")
	if got := envDefault("P2PDRIVE_SIGNAL", "fallback"); got != "wss://signal.example" {
		t.Fatalf("envDefault env = %q", got)
	}
}
