package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
)

// Flags lane F3 (spec 02 §A/§C): --quiet/--no-color consumption,
// dry-run coverage for the remaining mutating commands, and channel
// --force wiring.

func f3HashFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "<missing>"
	}
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func f3HashTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			out[rel] = f3HashFile(t, path)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

func f3AssertUnchanged(t *testing.T, before map[string]string, root string, label string) {
	t.Helper()
	after := f3HashTree(t, root)
	if fmt.Sprint(before) != fmt.Sprint(after) {
		t.Fatalf("%s modified files:\nbefore=%v\nafter =%v", label, before, after)
	}
}

func f3AssertNoESCOrSpinner(t *testing.T, out string) {
	t.Helper()
	if strings.ContainsRune(out, '\033') {
		t.Fatalf("output contains ESC sequences: %q", out)
	}
	if strings.ContainsAny(out, "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏") {
		t.Fatalf("output contains spinner glyphs: %q", out)
	}
}

func f3RunBoth(t *testing.T, argv ...string) (int, string, string) {
	t.Helper()
	return runCaptureBoth(t, argv)
}

func TestF3NoColorDisablesTerminalColors(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Cleanup(func() { outputNoColor = false; outputQuiet = false })
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()

	outputNoColor = false
	if !terminalColorsEnabled(devnull) {
		t.Fatal("expected colors enabled on char device without --no-color/NO_COLOR")
	}
	if !strings.Contains(formatUsage(terminalColorsEnabled(devnull)), "\033[") {
		t.Fatal("expected colored usage rendering without --no-color")
	}

	outputNoColor = true
	if terminalColorsEnabled(devnull) {
		t.Fatal("--no-color must win over a TTY/char-device")
	}
	if strings.Contains(formatUsage(terminalColorsEnabled(devnull)), "\033[") {
		t.Fatal("--no-color usage rendering must contain zero ESC sequences")
	}
	ui := newInstallerUI(devnull)
	if ui.color {
		t.Fatal("--no-color must disable installer UI color")
	}
}

func TestF3QuietInstallerUIPlainFinish(t *testing.T) {
	t.Cleanup(func() { outputNoColor = false; outputQuiet = false })
	outputQuiet = true
	var buf strings.Builder
	ui := newInstallerUI(&buf)
	ui.color = true // even a color-capable UI must go plain under quiet
	ui.pause = time.Millisecond
	if err := ui.Spinner("Working", "DoneWorking", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := ui.Shimmer("Doing", "Thing", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	f3AssertNoESCOrSpinner(t, out)
	if !strings.Contains(out, "DoneWorking") || !strings.Contains(out, "DoingThing") {
		t.Fatalf("quiet installer UI must keep plain finish lines, got %q", out)
	}
}

func f3SetupInstalledRepo(t *testing.T) (AppPaths, string) {
	t.Helper()
	artifact := makeTestPackage(t, "neofetch", "1.2.3", nil, []byte("#!/bin/sh\necho hi\n"))
	quietArtifact := makeTestPackage(t, "quietpkg", "4.5.6", nil, []byte("#!/bin/sh\necho q\n"))
	server := newTestRepository(t, map[string][]byte{"neofetch": artifact, "quietpkg": quietArtifact})
	t.Cleanup(server.Close)

	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := f3RunBoth(t, "install", "main#neofetch#latest")
	if code != 0 {
		t.Fatalf("setup install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	return paths, server.URL
}

func TestF3FreezeDryRunAndQuietInstallRemove(t *testing.T) {
	t.Cleanup(func() { outputNoColor = false; outputQuiet = false })
	paths, _ := f3SetupInstalledRepo(t)

	dbBefore := f3HashFile(t, paths.Database)
	// Unfreeze preview of a non-frozen package must error (same
	// validation as the real path) without writing.
	code, _, _ := f3RunBoth(t, "--dry-run", "env", "unfreeze", "neofetch#1.2.3")
	if code == 0 {
		t.Fatal("dry-run unfreeze of non-frozen package must error")
	}
	if got := f3HashFile(t, paths.Database); got != dbBefore {
		t.Fatal("failed dry-run unfreeze modified the database")
	}

	code, stdout, stderr := f3RunBoth(t, "--dry-run", "env", "freeze", "neofetch#1.2.3")
	if code != 0 {
		t.Fatalf("dry-run freeze exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "[dry-run] Would freeze") || !strings.Contains(stdout, "neofetch#1.2.3") || !strings.Contains(stdout, "[dry-run] No changes were made.") {
		t.Fatalf("dry-run freeze output missing preview, got %q", stdout)
	}
	if got := f3HashFile(t, paths.Database); got != dbBefore {
		t.Fatal("dry-run freeze modified the database")
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if len(db.FrozenPackages) != 0 {
		t.Fatalf("dry-run freeze wrote frozen registry: %v", db.FrozenPackages)
	}

	// Real freeze, then dry-run unfreeze must preview without writing.
	code, _, stderr = f3RunBoth(t, "env", "freeze", "neofetch#1.2.3")
	if code != 0 {
		t.Fatalf("real freeze exit=%d stderr=%q", code, stderr)
	}
	db, _ = store.LoadDatabase(paths.Database)
	if len(db.FrozenPackages) == 0 {
		t.Fatal("real freeze did not write the frozen registry")
	}
	frozenHash := f3HashFile(t, paths.Database)
	code, stdout, _ = f3RunBoth(t, "--dry-run", "env", "unfreeze", "neofetch#1.2.3")
	if code != 0 || !strings.Contains(stdout, "[dry-run] Would unfreeze") {
		t.Fatalf("dry-run unfreeze exit=%d stdout=%q", code, stdout)
	}
	if got := f3HashFile(t, paths.Database); got != frozenHash {
		t.Fatal("dry-run unfreeze modified the database")
	}

	// Quiet install: no narration/ESC/glyphs, final result present.
	code, stdout, stderr = f3RunBoth(t, "-q", "install", "main#quietpkg#latest")
	if code != 0 {
		t.Fatalf("quiet install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	f3AssertNoESCOrSpinner(t, stdout)
	if strings.Contains(stdout, "Resolving") || strings.Contains(stdout, "Resolved") {
		t.Fatalf("quiet install leaked progress narration: %q", stdout)
	}
	if !strings.Contains(stdout, "Installed") || !strings.Contains(stdout, "quietpkg#4.5.6") {
		t.Fatalf("quiet install missing final result line: %q", stdout)
	}

	// Quiet remove: result line present, narration suppressed.
	code, stdout, stderr = f3RunBoth(t, "-q", "env", "remove", "quietpkg#latest")
	if code != 0 {
		t.Fatalf("quiet remove exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	f3AssertNoESCOrSpinner(t, stdout)
	if strings.Contains(stdout, "Dependency check complete") || strings.Contains(stdout, "Checking dependent") {
		t.Fatalf("quiet remove leaked narration: %q", stdout)
	}
	if !strings.Contains(stdout, "Uninstalled") || !strings.Contains(stdout, "quietpkg#4.5.6") {
		t.Fatalf("quiet remove missing final result line: %q", stdout)
	}

	// --json + --quiet: stdout stays valid JSON, no double-print.
	code, stdout, _ = f3RunBoth(t, "-q", "--json", "env", "list")
	if code != 0 {
		t.Fatalf("quiet json list exit=%d stdout=%q", code, stdout)
	}
	var decoded []any
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatalf("quiet --json stdout is not valid JSON: %v (%q)", err, stdout)
	}
	f3AssertNoESCOrSpinner(t, stdout)
}

func TestF3NoColorEndToEnd(t *testing.T) {
	t.Cleanup(func() { outputNoColor = false; outputQuiet = false })
	_, serverURL := f3SetupInstalledRepo(t)
	_ = serverURL

	code, stdout, stderr := f3RunBoth(t, "--no-color", "env", "list")
	if code != 0 {
		t.Fatalf("--no-color env list exit=%d stderr=%q", code, stderr)
	}
	f3AssertNoESCOrSpinner(t, stdout)

	code, stdout, stderr = f3RunBoth(t, "--no-color", "env", "search", "neofetch")
	if code != 0 {
		t.Fatalf("--no-color env search exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	f3AssertNoESCOrSpinner(t, stdout)
	if !strings.Contains(stdout, "neofetch#1.2.3") {
		t.Fatalf("--no-color search missing result: %q", stdout)
	}

	code, stdout, stderr = f3RunBoth(t, "--no-color", "--dry-run", "install", "main#neofetch#latest")
	if code != 0 {
		t.Fatalf("--no-color dry-run install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	f3AssertNoESCOrSpinner(t, stdout)
	if !strings.Contains(stdout, "[dry-run] No changes were made.") {
		t.Fatalf("--no-color dry-run install missing dry-run line: %q", stdout)
	}
}

func TestF3ChannelForceAndDryRun(t *testing.T) {
	t.Cleanup(func() { outputNoColor = false; outputQuiet = false })
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: "https://example.invalid/repository/main"}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	channelsBefore := f3HashFile(t, paths.Channels)

	// Dry-run install validates locally, writes nothing, says reachability unchecked.
	url1 := "https://channels.example.invalid/repository/stable"
	code, stdout, stderr := f3RunBoth(t, "--dry-run", "channel", "install", "--name", "extra", url1)
	if code != 0 {
		t.Fatalf("dry-run channel install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "[dry-run] Would add channel") || !strings.Contains(stdout, "was not checked") || !strings.Contains(stdout, "[dry-run] No changes were made.") {
		t.Fatalf("dry-run channel install output = %q", stdout)
	}
	if got := f3HashFile(t, paths.Channels); got != channelsBefore {
		t.Fatal("dry-run channel install modified channels.json")
	}

	code, stdout, stderr = f3RunBoth(t, "channel", "install", "--name", "extra", url1)
	if code != 0 || !strings.Contains(stdout, "Added channel") {
		t.Fatalf("channel install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Re-install without --force: already-exists error (unchanged).
	code, _, _ = f3RunBoth(t, "channel", "install", "--name", "extra", url1)
	if code == 0 {
		t.Fatal("duplicate channel install without --force must error")
	}

	// --force overwrites the same-name entry in place.
	url2 := "https://channels.example.invalid/repository/other"
	code, stdout, stderr = f3RunBoth(t, "channel", "install", "--force", "--name", "extra", url2)
	if code != 0 {
		t.Fatalf("force channel install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, ch := range settings.Channels {
		if ch.Name == "extra" {
			found++
			if ch.URL != url2 {
				t.Fatalf("--force did not overwrite URL: %q want %q", ch.URL, url2)
			}
		}
	}
	if found != 1 {
		t.Fatalf("extra channel count = %d, want exactly 1 after --force", found)
	}

	// Dry-run remove preview; bytes unchanged. Non-force remove of a
	// missing channel errors; --force remove is idempotent.
	channelsNow := f3HashFile(t, paths.Channels)
	code, stdout, _ = f3RunBoth(t, "--dry-run", "channel", "remove", "extra")
	if code != 0 || !strings.Contains(stdout, "[dry-run] Would remove channel") {
		t.Fatalf("dry-run channel remove exit=%d stdout=%q", code, stdout)
	}
	if got := f3HashFile(t, paths.Channels); got != channelsNow {
		t.Fatal("dry-run channel remove modified channels.json")
	}
	code, _, _ = f3RunBoth(t, "channel", "remove", "nosuch")
	if code == 0 {
		t.Fatal("channel remove of missing channel without --force must error")
	}
	code, stdout, stderr = f3RunBoth(t, "channel", "remove", "--force", "nosuch")
	if code != 0 || strings.Contains(stdout, "Removed channel") {
		t.Fatalf("force remove of missing channel exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, _ = f3RunBoth(t, "channel", "remove", "--force", "extra")
	if code != 0 || !strings.Contains(stdout, "Removed channel extra") {
		t.Fatalf("force remove exit=%d stdout=%q", code, stdout)
	}
}

func TestF3ProfilesDryRun(t *testing.T) {
	t.Cleanup(func() { outputNoColor = false; outputQuiet = false })
	paths := sandboxPaths(t)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	if err := config.SetDefaultProfile(paths, "work"); err != nil {
		t.Fatal(err)
	}
	if err := app.UseProfile(paths, "work"); err != nil {
		t.Fatal(err)
	}

	// Two-generation fixture for rollback preview (mirrors
	// profile_lifecycle_test.go).
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	workSettings, err := config.LoadNamedSettings(paths, "work")
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 2; index++ {
		generation, genErr := profilefiles.NewGeneration(workSettings.Enabled, db.ProfileClosures["work.toml"], db.ProfileFrozen["work.toml"], "work.toml")
		if genErr != nil {
			t.Fatal(genErr)
		}
		generation.ID = fmt.Sprintf("f3gen%d", index)
		generation.CreatedAt = time.Now().UTC().Add(time.Duration(index+1) * time.Minute)
		generation.Digest, err = profilefiles.Digest(generation)
		if err != nil {
			t.Fatal(err)
		}
		content, err := profilefiles.Encode(generation)
		if err != nil {
			t.Fatal(err)
		}
		manifestPath, err := profilefiles.ManifestPath(paths.Profiles, "work.toml", generation.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := platform.AtomicWriteFile(manifestPath, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := platform.AtomicWriteFile(filepath.Join(paths.Profiles, "work", ".generation"), []byte("f3gen1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"install new", []string{"--dry-run", "profiles", "install", "play"}, "[dry-run] Would create profile"},
		{"install existing errors", []string{"--dry-run", "profiles", "install", "work"}, ""},
		{"default", []string{"--dry-run", "profiles", "default", "work"}, "[dry-run] Would set default profile"},
		{"use", []string{"--dry-run", "profiles", "use", "work"}, "[dry-run] Would load profile"},
		{"switch", []string{"--dry-run", "profiles", "switch", "work"}, "[dry-run] Would load profile"},
		{"remove", []string{"--dry-run", "profiles", "remove", "work"}, "[dry-run] Would remove profile"},
		{"remove missing errors", []string{"--dry-run", "profiles", "remove", "nosuch"}, ""},
		{"rollback", []string{"--dry-run", "profiles", "rollback", "work"}, "[dry-run] Would restore profile"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := f3HashTree(t, paths.Root)
			code, stdout, stderr := f3RunBoth(t, tc.argv...)
			f3AssertUnchanged(t, before, paths.Root, tc.name)
			if tc.want == "" {
				if code == 0 {
					t.Fatalf("%v exit=0 stdout=%q, want error", tc.argv, stdout)
				}
				return
			}
			if code != 0 {
				t.Fatalf("%v exit=%d stdout=%q stderr=%q", tc.argv, code, stdout, stderr)
			}
			if !strings.Contains(stdout, tc.want) || !strings.Contains(stdout, "[dry-run] No changes were made.") {
				t.Fatalf("%v stdout missing preview/dry-run line: %q", tc.argv, stdout)
			}
		})
	}
}
