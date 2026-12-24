package cli

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
)

const yesWarningTree = "× Warning – Flag --yes is not supported for this command\n" +
	"├─▶ --yes has no effect here (no confirmation prompt)\n" +
	"╰─▶ it will be ignored\n"

const refreshWarningTree = "× Warning – Flag --refresh is not supported for this command\n" +
	"├─▶ --refresh has no effect here (fetch is always live)\n" +
	"╰─▶ it will be ignored\n"

// Harmless-flag policy: --yes on a command without a confirmation
// prompt warns (tree form) and execution continues.
func TestYesWarnContinueEnvInstallFixture(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPaths(t)
	server := newTestRepository(t, map[string][]byte{"hello": helloSPKG(t, "MIT")})
	defer server.Close()
	if err := config.SaveSettings(paths.Settings, domain.Settings{
		Channels: []domain.Channel{{Name: "main", URL: server.URL}},
		Enabled:  []string{},
	}); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCaptureBoth(t, []string{"--yes", "env", "install", "main#hello#1.0.0"})
	if code != 0 {
		t.Fatalf("env install --yes exit=%d stderr=%q, want 0", code, stderr)
	}
	if !strings.Contains(stderr, yesWarningTree) {
		t.Fatalf("env install --yes stderr=%q, want warning tree %q", stderr, yesWarningTree)
	}
	if strings.Contains(stderr, "--yes is unavailable") {
		t.Fatalf("env install --yes stderr=%q still contains refusal", stderr)
	}
	if def, _ := cliDefinition("env install"); def.Yes {
		t.Fatal("env install definition should not claim a real --yes gate")
	}
	// -y short form warns identically (syntax continuation via a
	// later usage error, avoiding a second network install).
	code, _, stderr = runCaptureBoth(t, []string{"-y", "env", "install"})
	if code != 2 || !strings.Contains(stderr, yesWarningTree) {
		t.Fatalf("-y env install (no args) exit=%d stderr=%q, want warning + usage exit 2", code, stderr)
	}
}

// store gc has a real confirmation prompt: --yes is legitimate there,
// so no warning is emitted and the prompt is skipped.
func TestStoreGCYesNoWarning(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_ = sandboxPaths(t)
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--yes", "store", "gc"})
	})
	if code != 0 {
		t.Fatalf("store gc --yes exit=%d stderr=%q, want 0", code, stderr)
	}
	if strings.Contains(stderr, "--yes is not supported") || strings.Contains(stderr, "× Warning") {
		t.Fatalf("store gc --yes stderr=%q, want no warning", stderr)
	}
}

// channel fetch always fetches live: --refresh warns and continues.
func TestRefreshWarnContinueChannelFetch(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPaths(t)
	server := newTestRepository(t, map[string][]byte{})
	defer server.Close()
	if err := config.SaveSettings(paths.Settings, domain.Settings{
		Channels: []domain.Channel{{Name: "main", URL: server.URL, Keyring: spkgFixtureKeyring}},
		Enabled:  []string{},
	}); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCaptureBoth(t, []string{"--refresh", "channel", "fetch", "main"})
	if code != 0 {
		t.Fatalf("channel fetch --refresh exit=%d stderr=%q, want 0", code, stderr)
	}
	if !strings.Contains(stderr, refreshWarningTree) {
		t.Fatalf("channel fetch --refresh stderr=%q, want warning tree %q", stderr, refreshWarningTree)
	}
	if strings.Contains(stderr, "--refresh is unavailable") {
		t.Fatalf("channel fetch --refresh stderr=%q still contains refusal", stderr)
	}
	if !strings.Contains(stdout, "Channel: main") || !strings.Contains(stdout, "Status: 200 OK") {
		t.Fatalf("channel fetch --refresh stdout=%q, want fetched channel report", stdout)
	}
	if def, _ := cliDefinition("channel fetch"); def.Refresh {
		t.Fatal("channel fetch definition should not claim a real --refresh gate")
	}
}

// The remaining gates stay hard refusals (unsupported_option, exit 2).
func TestHarmlessFlagPolicyKeepsHardRefusals(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_ = sandboxPaths(t)
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"--check", "env", "list"}, "--check is unavailable for this operation"},
		{[]string{"--dry-run", "env", "list"}, "--dry-run is unavailable for this operation"},
		{[]string{"--refresh", "env", "list"}, "--refresh is unavailable for this operation"},
		{[]string{"--no-deps", "env", "list"}, "--no-deps is unavailable for this operation"},
		{[]string{"--reinstall", "env", "list"}, "--reinstall is unavailable for this operation"},
		{[]string{"--force", "env", "list"}, "--force is unavailable for this operation"},
	}
	for _, tc := range cases {
		code, _, stderr := runCaptureBoth(t, tc.argv)
		if code != 2 || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, "× Error – Requested option is not supported for this command.") {
			t.Errorf("%v exit=%d stderr=%q, want hard refusal %q", tc.argv, code, stderr, tc.want)
		}
	}
	// A hard refusal later in the gate wins silently: no spurious
	// --yes warning when --check refuses the invocation outright.
	code, _, stderr := runCaptureBoth(t, []string{"--yes", "--check", "env", "list"})
	if code != 2 || !strings.Contains(stderr, "--check is unavailable") || strings.Contains(stderr, "Flag --yes is not supported") {
		t.Errorf("--yes --check env list exit=%d stderr=%q, want --check refusal without --yes warning", code, stderr)
	}
}
