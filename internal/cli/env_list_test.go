package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/platform"
)

func TestListShortcutRemoved(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_ = sandboxPathsForHome(t, t.TempDir())

	code, _, stderr := runCaptureBoth(t, []string{"list"})
	if code == 0 {
		t.Fatalf("snowman list shortcut should be removed, got exit 0")
	}
	if !strings.Contains(stderr, "Unknown command") {
		t.Fatalf("expected Unknown command error for bare list, got: %s", stderr)
	}
	for _, shell := range []string{"bash", "zsh", "fish"} {
		script, err := renderShellCompletion(shell)
		if err != nil {
			t.Fatalf("renderShellCompletion(%s): %v", shell, err)
		}
		if strings.Contains(script, "list-store") == false {
			t.Errorf("%s completion missing env list-store", shell)
		}
	}
	for _, word := range cliTopLevelCompletionWords() {
		if word == "list" {
			t.Errorf("top-level completion words must not contain 'list'")
		}
	}
	help := formatUsageFull(false)
	if strings.Contains(help, "  list ") {
		t.Errorf("help should not advertise bare 'list' shortcut:\n%s", help)
	}
}

func TestEnvListUsesClosureMarksDepsAndWarnsOnUnappliedChanges(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPathsForHome(t, t.TempDir())
	if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		t.Fatal(err)
	}

	appDir := "111-app-1.0.0"
	libDir := "222-lib-2.0.0"
	extraDir := "333-extra-3.0.0"
	writeArtifact := func(dir, name, version string) {
		artPath := filepath.Join(paths.Store, dir)
		if err := os.MkdirAll(artPath, 0o755); err != nil {
			t.Fatal(err)
		}
		toml := "[package]\nname = \"" + name + "\"\nversion = \"" + version + "\"\n"
		if err := os.WriteFile(filepath.Join(artPath, "package.toml"), []byte(toml), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(artPath, "checksums.sha256"), []byte{}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeArtifact(appDir, "app", "1.0.0")
	writeArtifact(libDir, "lib", "2.0.0")
	writeArtifact(extraDir, "extra", "3.0.0")
	if err := os.WriteFile(filepath.Join(paths.Profiles, "default.toml"), []byte("[profile]\nenabled = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Profile file has unapplied change (extra added, order differs from gen).
	profilePath := filepath.Join(paths.Profiles, "work.toml")
	if err := os.WriteFile(profilePath, []byte("[profile]\nenabled = [\n  \"extra#3.0.0\",\n  \"app#1.0.0\",\n]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeShowGenerationFixture(t, paths, "gen1",
		time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		[]string{"app#1.0.0"},
		map[string]string{"app": appDir, "lib": libDir},
		map[string]string{})
	if err := platform.AtomicWriteFile(filepath.Join(paths.Profiles, "work", ".generation"), []byte("gen1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Text output: shows app#1.0.0 and lib#2.0.0 (dependency), NOT extra, NO hashes, warning on stderr.
	code, stdout, stderr := runCaptureBoth(t, []string{"--profile", "work", "env", "list"})
	if code != 0 {
		t.Fatalf("env list exit=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stdout, "app#1.0.0") {
		t.Errorf("missing app#1.0.0 in:\n%s", stdout)
	}
	if !strings.Contains(stdout, "lib#2.0.0 (dependency)") {
		t.Errorf("missing lib#2.0.0 (dependency) in:\n%s", stdout)
	}
	if strings.Contains(stdout, "extra") || strings.Contains(stdout, appDir) || strings.Contains(stdout, libDir) {
		t.Errorf("unexpected extra or hash in:\n%s", stdout)
	}
	wantWarn := "Warning: Profile file has unapplied changes\n  Cause: profile enabled entries differ from current generation\n    Correction: run 'snowman profiles update'\n"
	if stderr != wantWarn {
		t.Errorf("stderr = %q, want %q", stderr, wantWarn)
	}

	// JSON output: pure JSON on stdout, warning stays on stderr.
	code, stdoutJSON, stderrJSON := runCaptureBoth(t, []string{"--profile", "work", "--json", "env", "list"})
	if code != 0 {
		t.Fatalf("env list --json exit=%d stderr=%s", code, stderrJSON)
	}
	var parsed []struct {
		Name       string `json:"name"`
		Version    string `json:"version"`
		Dependency bool   `json:"dependency"`
	}
	if err := json.Unmarshal([]byte(stdoutJSON), &parsed); err != nil {
		t.Fatalf("invalid json stdout %q: %v", stdoutJSON, err)
	}
	if len(parsed) != 2 {
		t.Fatalf("got %d items, want 2: %+v", len(parsed), parsed)
	}
	if stderrJSON != wantWarn {
		t.Errorf("json stderr = %q, want %q", stderrJSON, wantWarn)
	}

	// env list-store shows all 3 packages physically in store.
	code, storeOut := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--profile", "work", "env", "list-store"})
	})
	if code != 0 {
		t.Fatalf("env list-store exit=%d", code)
	}
	for _, want := range []string{"app#1.0.0", "lib#2.0.0", "extra#3.0.0"} {
		if !strings.Contains(storeOut, want) {
			t.Errorf("env list-store missing %q:\n%s", want, storeOut)
		}
	}

	// Matching enabled (different order) produces NO warning.
	if err := os.WriteFile(profilePath, []byte("[profile]\nenabled = [\"a#1.0\", \"b#1.0\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeShowGenerationFixture(t, paths, "gen1",
		time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		[]string{"b#1.0", "a#1.0"},
		map[string]string{"app": appDir, "lib": libDir},
		map[string]string{})
	_, _, stderrNoWarn := runCaptureBoth(t, []string{"--profile", "work", "env", "list"})
	if stderrNoWarn != "" {
		t.Errorf("expected no warning when enabled matches unordered, got %q", stderrNoWarn)
	}
}
