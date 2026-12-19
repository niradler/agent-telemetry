package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "agent-telemetry.json")
	cases := []struct {
		name  string
		args  []string
		stdin string
		want  string
		fails bool
	}{
		{name: "help", args: nil, want: "Usage: agent-telemetry"},
		{name: "version", args: []string{"version"}, want: "dev"},
		{name: "unknown command", args: []string{"frobnicate", "--config", cfg}, fails: true},
		{name: "dry run on serve", args: []string{"serve", "--dry-run"}, fails: true},
		{name: "init", args: []string{"init", "--config", cfg}, stdin: "y\nn\nn\nsqlite\n"},
		{name: "init twice", args: []string{"init", "--config", cfg}, fails: true},
		{name: "validate", args: []string{"validate", "--config", cfg}, want: "Configuration valid"},
		{name: "status before serve", args: []string{"status", "--config", cfg}, want: `"primary"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := run(t.Context(), tc.args, strings.NewReader(tc.stdin), &out)
			if tc.fails != (err != nil) {
				t.Fatalf("err=%v", err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("output %q does not contain %q", out.String(), tc.want)
			}
		})
	}
	data, err := os.ReadFile(cfg)
	if err != nil || !strings.Contains(string(data), `"claude"`) || strings.Contains(string(data), `"codex"`) {
		t.Fatalf("init wrote %s (%v)", data, err)
	}
}
