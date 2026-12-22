package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	repository "github.com/oversonv/snowman/internal/repository/spkg"
	"github.com/oversonv/snowman/internal/store"
)

func TestInvalidPackageCLIInputIsRejectedBeforeIO(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	paths := sandboxPathsForHome(t, home)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	before := snapshotTestTree(t, paths.Root)

	cases := []struct {
		name       string
		argv       []string
		wantStderr string
	}{
		{"single letter action argument", []string{"env", "install", "f"}, "Error: Package must be specified as <repo>#<package>#<version>.\n  Cause: f\n    Correction: expected format: repo#package#version\n"},
		{"repo only", []string{"env", "install", "termux"}, "Error: Package must be specified as <repo>#<package>#<version>.\n  Cause: termux\n    Correction: expected format: repo#package#version\n"},
		{"repo and version only", []string{"env", "install", "termux#latest"}, "Error: Package must be specified as <repo>#<package>#<version>.\n  Cause: termux#latest\n    Correction: expected format: repo#package#version\n"},
		{"package and version only", []string{"env", "install", "package#latest"}, "Error: Package must be specified as <repo>#<package>#<version>.\n  Cause: package#latest\n    Correction: expected format: repo#package#version\n"},
		{"empty install spec", []string{"env", "install", ""}, "Error: Package must be specified as <repo>#<package>#<version>.\n    Correction: expected format: repo#package#version\n"},
		{"empty update spec", []string{"env", "update", ""}, "Error: Updates must be specified as <repo>#<package|all>#latest.\n    Correction: expected format: repo#package#latest\n"},
		{"too many info arguments", []string{"env", "info", "main#package#latest", "extra"}, "Error: Package must be specified as <repo>#<package>#<version>.\n  Cause: extra\n    Correction: expected format: repo#package#version\n"},
		{"missing install argument", []string{"env", "install"}, "Error: Package must be specified as <repo>#<package>#<version>.\n    Correction: expected format: repo#package#version\n"},
		{"empty remove spec", []string{"env", "remove", ""}, "Error: Package must be specified as <package>#<version|latest>.\n    Correction: expected format: package#version or package#latest\n"},
		{"invalid freeze version", []string{"env", "freeze", "package#latest"}, "Error: Package must be specified as <package>#<version>.\n  Cause: package#latest\n    Correction: expected format: package#version\n"},
		{"empty files spec", []string{"env", "files", ""}, "Error: Package must be specified as <package>#<version>.\n    Correction: expected format: package#version\n"},
		{"bad profile", []string{"--profile", "bad/name", "env", "list"}, "Error: Invalid CLI argument.\n  Cause: profile name must contain only letters, numbers, underscores, and hyphens\n    Correction: run 'snowman help' for usage\n"},
		{"bad channel remove name", []string{"channel", "remove", "bad/name"}, "Error: Invalid CLI argument.\n  Cause: invalid channel name\n    Correction: run 'snowman help' for usage\n"},
		{"bad channel fetch name", []string{"channel", "fetch", "bad/name"}, "Error: Invalid CLI argument.\n  Cause: invalid channel name\n    Correction: run 'snowman help' for usage\n"},
		{"bad shell", []string{"env", "shellenv", "powershell"}, "Error: Invalid CLI argument.\n  Cause: shell must be bash, zsh, or fish\n    Correction: run 'snowman help' for usage\n"},
		{"empty profile name", []string{"profiles", "install", ""}, "Error: Invalid CLI argument.\n  Cause: profile name must contain only letters, numbers, underscores, and hyphens\n    Correction: run 'snowman help' for usage\n"},
		{"empty channel selector", []string{"channel", "fetch", ""}, "Error: Invalid CLI argument.\n  Cause: invalid channel name\n    Correction: run 'snowman help' for usage\n"},
		{"empty owner query", []string{"env", "owns", ""}, "Error: Invalid CLI argument.\n  Cause: command or path cannot be empty\n    Correction: run 'snowman help' for usage\n"},
		{"malformed channel URL", []string{"channel", "install", "not-a-url"}, "Error: Invalid CLI argument.\n  Cause: channel URL must be a clean HTTP(S) URL\n    Correction: run 'snowman help' for usage\n"},
		{"relative keyring path", []string{"--keyring", "relative.gpg", "channel", "install", "https://example.org/repo"}, "Error: Invalid CLI argument.\n  Cause: --keyring must be an absolute path\n    Correction: run 'snowman help' for usage\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stderr := captureOutputFile(t, &os.Stderr, func() int { return runCLI(context.Background(), tc.argv) })
			if code != 2 {
				t.Fatalf("exit code=%d, want 2; stderr=%q", code, stderr)
			}
			if stderr != tc.wantStderr {
				t.Fatalf("stderr mismatch:\ngot:  %q\nwant: %q", stderr, tc.wantStderr)
			}
		})
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("invalid CLI inputs caused %d network requests", got)
	}
	after := snapshotTestTree(t, paths.Root)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("invalid CLI inputs changed files on disk:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestChannelNotFoundIsSeparatedFromRepositoryLookup(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	paths := sandboxPathsForHome(t, home)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"env", "install", "missing#pkg#latest"})
	})
	if code != 1 || stderr != "Error: Channel was not found in channels.json.\n  Cause: missing\n" {
		t.Fatalf("channel_not_found response mismatch: code=%d stderr=%q", code, stderr)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("missing channel caused %d network requests", got)
	}
}

func TestRepositoryLookupErrorCodesAreDistinct(t *testing.T) {
	artifact := makeTestPackage(t, "demo", "1.2.3", nil, []byte("#!/bin/sh\necho demo\n"))
	var requests atomic.Int32
	server := newTestRepositoryWithRequestHook(t, map[string][]byte{"demo": artifact}, func(http.ResponseWriter, *http.Request) bool {
		requests.Add(1)
		return false
	})
	defer server.Close()
	settings := domain.Settings{Channels: []domain.Channel{domain.Channel{Name: "main", URL: server.URL}}}
	lookup := func(name, ver, repo string) string {
		t.Helper()
		_, _, _, _, err := repository.FindRepositoryVersionCached(context.Background(), settings, name, ver, repo, repository.CacheOptions{DryRun: true}, nil)
		if err == nil {
			t.Fatalf("lookup %s#%s in %s unexpectedly succeeded", name, ver, repo)
		}
		appErr, ok := apperrors.As(err)
		if !ok {
			t.Fatalf("lookup error is not a structured AppError: %T %v", err, err)
		}
		return appErr.Code
	}
	if got := lookup("demo", "latest", "missing"); got != "channel_not_found" {
		t.Fatalf("missing channel error=%q, want channel_not_found", got)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("missing channel triggered %d HTTP requests", got)
	}
	if got := lookup("absent", "latest", "main"); got != "package_not_found" {
		t.Fatalf("missing package error=%q, want package_not_found", got)
	}
	if got := lookup("demo", "9.9.9", "main"); got != "version_not_found" {
		t.Fatalf("missing version error=%q, want version_not_found", got)
	}
}

func TestReadOnlyCommandsDoNotCreateHomeOrState(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := filepath.Join(t.TempDir(), "not-created")
	t.Setenv("HOME", home)
	t.Setenv("PREFIX", t.TempDir())
	commands := [][]string{
		{"--json", "env", "list"},
		{"--json", "channel", "list"},
		{"--json", "profiles", "list"},
		{"--json", "system", "doctor"},
	}
	for _, argv := range commands {
		code, stderr := captureOutputFile(t, &os.Stderr, func() int { return runCLI(context.Background(), argv) })
		if code != 0 {
			t.Fatalf("%v failed: code=%d stderr=%s", argv, code, stderr)
		}
		if _, err := os.Stat(home); !os.IsNotExist(err) {
			t.Fatalf("read-only command %v created HOME: stat err=%v", argv, err)
		}
	}
}

func TestProfileFlagSelectsReadOnlyTarget(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatal(err)
	}

	before := snapshotTestTree(t, paths.Root)
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--profile", "work", "--json", "env", "list"})
	})
	if code != 0 || strings.TrimSpace(stdout) != "[]" {
		t.Fatalf("--profile work env list failed: code=%d stdout=%q", code, stdout)
	}

	after := snapshotTestTree(t, paths.Root)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("read-only --profile command changed state:\nbefore=%v\nafter=%v", before, after)
	}
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--profile", "ghost", "env", "list"})
	})
	if code != 1 || !strings.Contains(stderr, "Profile was not found.") {
		t.Fatalf("--profile ghost env list = (%d, %q), want profile-not-found error", code, stderr)
	}
}

func TestReadOnlyDatabaseInspectionDoesNotMigrateLegacyJSON(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if err := os.MkdirAll(filepath.Dir(paths.Database), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := []byte(`{"demo":{"name":"demo","version":"1.0.0","dir":"legacy-demo-1.0.0"}}`)
	if err := os.WriteFile(paths.Database, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--json", "env", "list"})
	})
	if code != 0 {
		t.Fatalf("read-only env list failed: code=%d stderr=%s", code, stderr)
	}
	after, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, legacy) {
		t.Fatalf("read-only command rewrote legacy database:\ngot:  %s\nwant: %s", after, legacy)
	}
}

func TestUnsupportedFlagCombinationsAreRejected(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	cases := [][]string{
		{"--dry-run", "env", "list"},
		{"--yes", "env", "list"},
		{"--refresh", "env", "list"},
		{"--installed", "env", "list"},
		{"--json", "env", "shellenv", "bash"},
		{"--keyring", "/tmp/keyring", "channel", "list"},
		{"--name", "main", "channel", "list"},
		{"--profile", "work", "channel", "list"},
		{"--dry-run", "--dry-run", "env", "install", "main#demo#latest"},
	}
	for _, argv := range cases {
		code, stderr := captureOutputFile(t, &os.Stderr, func() int { return runCLI(context.Background(), argv) })
		if code != 2 {
			t.Errorf("%v exit code=%d, want 2; stderr=%s", argv, code, stderr)
		}
		if !strings.Contains(stderr, "Error:") {
			t.Errorf("%v did not report a CLI error: %s", argv, stderr)
		}
	}
}

func TestCommandCatalogDrivesUsageAndCompletion(t *testing.T) {
	// The full flat list lives in `help all`; the short root help
	// lists only groups (uv-style), so catalog coverage is asserted
	// against the full rendering plus group presence in the short one.
	usage := formatUsageFull(false)
	shortUsage := formatUsage(false)
	for _, group := range []string{"env", "channel", "profiles", "store", "system"} {
		if !strings.Contains(shortUsage, group+" <command>") {
			t.Errorf("short global help does not list group %q", group)
		}
	}
	for _, definition := range cliCommandDefinitions {
		if !strings.Contains(usage, definition.Name) {
			t.Errorf("global help does not list %q", definition.Name)
		}
		groupUsage := formatGroupUsage(definition.Group, false)
		if !strings.Contains(groupUsage, definition.Name) {
			t.Errorf("%s group usage does not list %q", definition.Group, definition.Name)
		}
	}
	for _, alias := range cliAliasDefinitions {
		if !strings.Contains(usage, alias.Display) {
			t.Errorf("global help omits alias %q", alias.Display)
		}
		for _, word := range alias.Words {
			if alias.Group == "env" && topLevelEnvShortcuts[word] != alias.Action {
				t.Errorf("shortcut %q maps to %q, want %q", word, topLevelEnvShortcuts[word], alias.Action)
			}
		}
	}
	for _, shell := range []string{"bash", "zsh", "fish"} {
		script, err := renderShellCompletion(shell)
		if err != nil {
			t.Fatalf("render %s completion: %v", shell, err)
		}
		for _, definition := range cliCommandDefinitions {
			found := false
			for _, action := range cliCompletionActions(definition.Group) {
				if action == definition.Action {
					found = true
					break
				}
			}
			if !found || !strings.Contains(script, definition.Action) {
				t.Errorf("%s completion omits %s %s", shell, definition.Group, definition.Action)
			}
		}
	}
}

func snapshotTestTree(t *testing.T, root string) map[string]string {
	t.Helper()
	result := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			result[rel] = "dir"
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			// ENV-ROOTS: record link targets instead of following
			// (.farm/current points at a directory).
			target, linkErr := os.Readlink(path)
			if linkErr != nil {
				return linkErr
			}
			result[rel] = fmt.Sprintf("%s:link:%s", entry.Type(), target)
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		result[rel] = fmt.Sprintf("%s:%s", entry.Type(), hex.EncodeToString(sum[:]))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCLIValidatesInstallSpecBeforeLoadingSettings(t *testing.T) {
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Settings, []byte("enabled = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []string{"#hh", "main#hh#", "invalid/repo#hh", "main#hh#bad version", "main#hh#1.0#2", "main:hh==1.0", "hh==1.0"} {
		if code := runCLI(context.Background(), []string{"env", "install", spec}); code != 2 {
			t.Errorf("runCLI(context.Background(), %q) exit code = %d, want 2", spec, code)
		}
	}
}

func TestEnvUpdateAliasIsRegistered(t *testing.T) {
	if commandArgumentCounts["env update"] != 1 || commandArgumentCounts["set update"] != 0 {
		t.Fatal("env update should require an explicit selector while set update remains unregistered")
	}
	options, err := parseArguments([]string{"env", "update", "termux#all#latest", "--profile", "work"})
	if err != nil || options.handled || options.debug || options.profile != "work" || !store.SameStrings(options.positional, []string{"env", "update", "termux#all#latest"}) {
		t.Fatalf("profile selector was not parsed independently from the env command: args=%#v profile=%q handled=%v err=%v", options.positional, options.profile, options.handled, err)
	}
	for _, short := range []string{"i", "r", "u", "l", "s", "f", "uf", "lf"} {
		// Short one/two-letter env aliases were removed: only full action
		// words are accepted, so parsing must leave the token unchanged.
		opts, err := parseArguments([]string{"env", short})
		if err != nil || len(opts.positional) != 2 || opts.positional[1] != short {
			t.Errorf("short env alias %q must not resolve at parse level, positional=%q err=%v", short, opts.positional, err)
		}
		if _, ok := topLevelEnvShortcuts[short]; ok {
			t.Errorf("short env alias %q must not be registered as a top-level shortcut", short)
		}
	}
}
