package cli

import (
	"context"
	"os"
	"strings"
	"testing"
)

// Audit D1: --yes is rejected (unsupported_option) everywhere except
// the three commands with a real confirmation prompt (store gc,
// profiles remove, profiles prune). The gate fires before any
// filesystem bootstrap, so no sandbox home is needed.
func TestYesRejectedOutsidePromptCommands(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	rejected := [][]string{
		{"--yes", "env", "install", "main#hello#1.0.0"},
		{"--yes", "env", "remove", "hello#1.0.0"},
		{"--yes", "env", "update", "main#hello#latest"},
		{"--yes", "env", "freeze", "hello#1.0.0"},
		{"--yes", "env", "unfreeze", "hello#1.0.0"},
		{"--yes", "env", "autoremove"},
		{"--yes", "channel", "install", "https://example.org/repo"},
		{"--yes", "channel", "remove", "main"},
		{"--yes", "profiles", "install", "work"},
		{"--yes", "profiles", "default", "work"},
		{"--yes", "profiles", "use", "work"},
		{"--yes", "profiles", "rollback", "work"},
		{"--yes", "profiles", "update", "work"},
		{"--yes", "profiles", "clone", "work", "play"},
		{"--yes", "system", "self-update"},
		{"-y", "env", "install", "main#hello#1.0.0"},
	}
	for _, argv := range rejected {
		code, stderr := captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), argv)
		})
		if code != 2 || !strings.Contains(stderr, "--yes is unavailable for this operation") {
			t.Errorf("%v exit=%d stderr=%q, want unsupported_option for --yes", argv, code, stderr)
		}
	}
	// Per-command help mirrors the gate: no --yes offered on env install.
	if def, _ := cliDefinition("env install"); def.Yes {
		t.Fatal("env install definition still gates --yes on")
	}
}

// Audit D3: channel fetch always fetches live; --refresh is now
// rejected there instead of silently accepted.
func TestRefreshRejectedOnChannelFetch(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--refresh", "channel", "fetch"})
	})
	if code != 2 || !strings.Contains(stderr, "--refresh is unavailable for this operation") {
		t.Fatalf("channel fetch --refresh exit=%d stderr=%q, want unsupported_option", code, stderr)
	}
	if def, _ := cliDefinition("channel fetch"); def.Refresh {
		t.Fatal("channel fetch definition still gates --refresh on")
	}
}
