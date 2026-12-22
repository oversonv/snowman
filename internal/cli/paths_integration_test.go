package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

func TestRootDataAndCommandLinksMigrateFromHome(t *testing.T) {
	home := t.TempDir()
	paths := platform.PathsForPlatformAsRoot(home, "linux", "", true)
	paths.Root = filepath.Join(t.TempDir(), "system-snow")
	paths.Store = filepath.Join(paths.Root, "store")
	paths.Set = filepath.Join(paths.Root, "set")
	paths.Settings = filepath.Join(paths.Set, "settings.toml")
	paths.Channels = filepath.Join(paths.Set, "channels.json")
	paths.Profiles = filepath.Join(paths.Root, "profiles")
	paths.ProfilesLock = filepath.Join(paths.Profiles, "profiles.lock")
	paths.CurrentProfile = filepath.Join(paths.Profiles, ".current")
	paths.Database = filepath.Join(paths.Set, "store.json")
	paths.Transaction = filepath.Join(paths.Set, "transaction.json")
	paths.Staging = filepath.Join(paths.Root, "staging")
	paths.Lock = filepath.Join(paths.Set, "snowman.lock")
	paths.LegacyRoot = filepath.Join(home, "snow")
	paths.LegacyBin = filepath.Join(paths.Root, "bin")
	paths.LegacyLocalBin = filepath.Join(home, ".local", "bin")
	paths.Bin = filepath.Join(t.TempDir(), "bin")

	dir := "demo-build-1.0"
	oldEntrypoint := filepath.Join(paths.LegacyRoot, "store", dir, "payload", "bin", "demo")
	if err := os.MkdirAll(filepath.Dir(oldEntrypoint), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(paths.LegacyRoot, "set"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldEntrypoint, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.LegacyLocalBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(oldEntrypoint, filepath.Join(paths.LegacyLocalBin, "demo")); err != nil {
		t.Fatal(err)
	}

	unlock, err := platform.AcquirePathsLock(paths)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	newEntrypoint := filepath.Join(paths.Store, dir, "payload", "bin", "demo")
	if _, err := os.Stat(newEntrypoint); err != nil {
		t.Fatalf("old Snowman data was not moved: %v", err)
	}
	pkg := InstalledPackage{Name: "demo", Version: "1.0", Dir: dir, Entrypoints: []string{"payload/bin/demo"}}
	db := store.EmptyDatabase()
	db.Packages["demo"] = pkg
	db.Artifacts[dir] = pkg
	db.ProfileClosures["default.toml"] = map[string]string{"demo": dir}
	settings := Settings{ProfileName: "default.toml", Enabled: []string{"demo#1.0"}}
	if err := app.MigrateLegacyCommandLinks(paths, db, settings); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(paths.Bin, "demo")
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(paths.Profiles, ".farm", "current", "bin", "demo") {
		t.Fatalf("command link did not move to the system data root: target=%q err=%v", target, err)
	}
	if resolved, err := filepath.EvalSymlinks(link); err != nil || resolved != newEntrypoint {
		t.Fatalf("command link does not resolve to the system data root entrypoint: resolved=%q err=%v", resolved, err)
	}
	if _, err := os.Lstat(filepath.Join(paths.LegacyLocalBin, "demo")); !os.IsNotExist(err) {
		t.Fatalf("old user bin link was not removed: %v", err)
	}
}
func TestLegacyNixBinLinksMigrateIntoTermuxPathAndRunByName(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	storeDir := "test-neofetch-1.0-1"
	entrypoint := filepath.Join(paths.Store, storeDir, "payload", "bin", "neofetch")
	if err := os.MkdirAll(filepath.Dir(entrypoint), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, []byte("#!/bin/sh\necho 'Snowman command path works'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.LegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(entrypoint, filepath.Join(paths.LegacyBin, "neofetch")); err != nil {
		t.Fatal(err)
	}
	db := store.EmptyDatabase()
	db.Packages["neofetch"] = InstalledPackage{
		Name: "neofetch", Version: "1.0-1", Dir: storeDir,
		Entrypoints: []string{"payload/bin/neofetch"},
	}
	db.Artifacts[storeDir] = db.Packages["neofetch"]
	db.ProfileClosures["default.toml"] = map[string]string{"neofetch": storeDir}
	settings := Settings{Channels: []Channel{}, Enabled: []string{"neofetch#1.0-1"}, ProfileName: "default.toml"}
	if err := app.MigrateLegacyCommandLinks(paths, db, settings); err != nil {
		t.Fatalf("legacy command link migration failed: %v", err)
	}
	newLink := filepath.Join(paths.Bin, "neofetch")
	target, err := os.Readlink(newLink)
	if err != nil || target != filepath.Join(paths.Profiles, ".farm", "current", "bin", "neofetch") {
		t.Fatalf("Termux command link is incorrect: target=%q err=%v", target, err)
	}
	if resolved, err := filepath.EvalSymlinks(newLink); err != nil || resolved != entrypoint {
		t.Fatalf("Termux command link does not resolve to the entrypoint: resolved=%q err=%v", resolved, err)
	}
	if _, err := os.Lstat(filepath.Join(paths.LegacyBin, "neofetch")); !os.IsNotExist(err) {
		t.Fatalf("legacy command link was not removed: %v", err)
	}
	t.Setenv("PATH", paths.Bin)
	resolved, err := exec.LookPath("neofetch")
	if err != nil {
		t.Fatalf("command is not discoverable through PATH: %v", err)
	}
	output, err := exec.Command(resolved).CombinedOutput()
	if err != nil {
		t.Fatalf("command found in PATH did not execute: %v: %s", err, output)
	}
	if string(output) != "Snowman command path works\n" {
		t.Fatalf("unexpected command output: %q", output)
	}
}
func TestLegacyLinkMigrationDoesNotOverwriteExistingTermuxCommand(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	storeDir := "test-neofetch-1.0-1"
	entrypoint := filepath.Join(paths.Store, storeDir, "payload", "bin", "neofetch")
	if err := os.MkdirAll(filepath.Dir(entrypoint), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.LegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(entrypoint, filepath.Join(paths.LegacyBin, "neofetch")); err != nil {
		t.Fatal(err)
	}
	conflict := filepath.Join(paths.Bin, "neofetch")
	if err := os.WriteFile(conflict, []byte("existing Termux command"), 0o755); err != nil {
		t.Fatal(err)
	}
	db := store.EmptyDatabase()
	db.Packages["neofetch"] = InstalledPackage{Name: "neofetch", Version: "1.0-1", Dir: storeDir, Entrypoints: []string{"payload/bin/neofetch"}}
	db.Artifacts[storeDir] = db.Packages["neofetch"]
	db.ProfileClosures["default.toml"] = map[string]string{"neofetch": storeDir}
	settings := Settings{Channels: []Channel{}, Enabled: []string{"neofetch#1.0-1"}, ProfileName: "default.toml"}
	if err := app.MigrateLegacyCommandLinks(paths, db, settings); err == nil {
		t.Fatal("migration must reject an existing non-symlink command instead of overwriting it")
	}
	content, err := os.ReadFile(conflict)
	if err != nil || string(content) != "existing Termux command" {
		t.Fatalf("existing Termux command was modified: %q err=%v", content, err)
	}
}
func TestStartupRemovesStaleSnowmanBinLinkForDisabledPackage(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	storeDir := "test-neofetch-1.0-1"
	entrypoint := filepath.Join(paths.Store, storeDir, "payload", "bin", "neofetch")
	if err := os.MkdirAll(filepath.Dir(entrypoint), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, []byte("#!/bin/sh\necho 'stale Snowman command'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Bin, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(paths.Bin, "neofetch")
	if err := os.Symlink(entrypoint, link); err != nil {
		t.Fatal(err)
	}

	db := store.EmptyDatabase()
	db.Packages["neofetch"] = InstalledPackage{
		Name: "neofetch", Version: "1.0-1", Dir: storeDir,
		Entrypoints: []string{"payload/bin/neofetch"},
	}
	settings := Settings{Channels: []Channel{}, Enabled: []string{}}
	if err := app.MigrateLegacyCommandLinks(paths, db, settings); err != nil {
		t.Fatalf("startup reconciliation failed: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("disabled Snowman-owned command link remains in Termux bin: %v", err)
	}

	t.Setenv("PATH", paths.Bin)
	if _, err := exec.LookPath("neofetch"); err == nil {
		t.Fatal("disabled Snowman command is still discoverable through PATH")
	}
}
func TestStartupPreservesNativeTermuxBinaryWhenSnowmanPackageIsDisabled(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	storeDir := "test-neofetch-1.0-1"
	entrypoint := filepath.Join(paths.Store, storeDir, "payload", "bin", "neofetch")
	if err := os.MkdirAll(filepath.Dir(entrypoint), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, []byte("#!/bin/sh\necho 'Snowman copy'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Bin, 0o755); err != nil {
		t.Fatal(err)
	}
	nativeCommand := filepath.Join(paths.Bin, "neofetch")
	if err := os.WriteFile(nativeCommand, []byte("#!/bin/sh\necho 'Termux package'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	db := store.EmptyDatabase()
	db.Packages["neofetch"] = InstalledPackage{
		Name: "neofetch", Version: "1.0-1", Dir: storeDir,
		Entrypoints: []string{"payload/bin/neofetch"},
	}
	settings := Settings{Channels: []Channel{}, Enabled: []string{}}
	if err := app.MigrateLegacyCommandLinks(paths, db, settings); err != nil {
		t.Fatalf("startup reconciliation failed: %v", err)
	}

	content, err := os.ReadFile(nativeCommand)
	if err != nil || !strings.Contains(string(content), "Termux package") {
		t.Fatalf("native Termux command was modified: content=%q err=%v", content, err)
	}
	t.Setenv("PATH", paths.Bin)
	resolved, err := exec.LookPath("neofetch")
	if err != nil {
		t.Fatalf("native Termux command disappeared from PATH: %v", err)
	}
	output, err := exec.Command(resolved).CombinedOutput()
	if err != nil || string(output) != "Termux package\n" {
		t.Fatalf("native Termux command did not remain executable: output=%q err=%v", output, err)
	}
}
func TestStartupRemovesDisabledLegacyNixBinLink(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	storeDir := "test-neofetch-1.0-1"
	entrypoint := filepath.Join(paths.Store, storeDir, "payload", "bin", "neofetch")
	if err := os.MkdirAll(filepath.Dir(entrypoint), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.LegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyLink := filepath.Join(paths.LegacyBin, "neofetch")
	if err := os.Symlink(entrypoint, legacyLink); err != nil {
		t.Fatal(err)
	}

	db := store.EmptyDatabase()
	db.Packages["neofetch"] = InstalledPackage{
		Name: "neofetch", Version: "1.0-1", Dir: storeDir,
		Entrypoints: []string{"payload/bin/neofetch"},
	}
	settings := Settings{Channels: []Channel{}, Enabled: []string{}}
	if err := app.MigrateLegacyCommandLinks(paths, db, settings); err != nil {
		t.Fatalf("legacy startup cleanup failed: %v", err)
	}
	if _, err := os.Lstat(legacyLink); !os.IsNotExist(err) {
		t.Fatalf("disabled legacy command link remains: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(paths.Bin, "neofetch")); !os.IsNotExist(err) {
		t.Fatalf("disabled legacy command was migrated into Termux bin: %v", err)
	}
}
func TestAndroidEnvInstallPublishesCommandIntoPrefixBin(t *testing.T) {
	artifact := makeTestPackage(t, "snowman-path-test", "1.0.0", nil, []byte("#!/bin/sh\necho 'Termux PATH works'\n"))
	server := newTestRepository(t, map[string][]byte{"snowman-path-test": artifact})
	defer server.Close()

	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#snowman-path-test#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("Android-path install failed: %v", err)
	}

	link := filepath.Join(paths.Bin, "snowman-path-test")
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("enabled command was not published in PREFIX/bin: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(paths.LegacyBin, "snowman-path-test")); !os.IsNotExist(err) {
		t.Fatalf("command was unexpectedly published in legacy ~/snow/bin: %v", err)
	}
	loaded, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "main#snowman-path-test#1.0.0" {
		t.Fatalf("installed target was not persisted in enabled: %#v", loaded.Enabled)
	}

	t.Setenv("PATH", paths.Bin)
	resolved, err := exec.LookPath("snowman-path-test")
	if err != nil {
		t.Fatalf("enabled command is not discoverable through PATH: %v", err)
	}
	output, err := exec.Command(resolved).CombinedOutput()
	if err != nil || string(output) != "Termux PATH works\n" {
		t.Fatalf("published command did not execute: output=%q err=%v", output, err)
	}
}
func TestLegacyMigrationReplacesStaleSnowmanLinkInTermuxBin(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	oldEntrypoint := filepath.Join(paths.Store, "old-neofetch", "payload", "bin", "neofetch")
	newEntrypoint := filepath.Join(paths.Store, "new-neofetch", "payload", "bin", "neofetch")
	for _, entrypoint := range []string{oldEntrypoint, newEntrypoint} {
		if err := os.MkdirAll(filepath.Dir(entrypoint), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(entrypoint, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(paths.LegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(oldEntrypoint, filepath.Join(paths.LegacyBin, "neofetch")); err != nil {
		t.Fatal(err)
	}
	termuxLink := filepath.Join(paths.Bin, "neofetch")
	if err := os.Symlink(oldEntrypoint, termuxLink); err != nil {
		t.Fatal(err)
	}

	db := store.EmptyDatabase()
	db.Packages["neofetch"] = InstalledPackage{
		Name: "neofetch", Version: "2.0-1", Dir: "new-neofetch",
		Entrypoints: []string{"payload/bin/neofetch"},
	}
	db.Artifacts["new-neofetch"] = db.Packages["neofetch"]
	db.ProfileClosures["default.toml"] = map[string]string{"neofetch": "new-neofetch"}
	settings := Settings{Channels: []Channel{}, Enabled: []string{"neofetch#2.0-1"}, ProfileName: "default.toml"}
	if err := app.MigrateLegacyCommandLinks(paths, db, settings); err != nil {
		t.Fatalf("legacy link migration failed: %v", err)
	}
	target, err := os.Readlink(termuxLink)
	if err != nil || target != filepath.Join(paths.Profiles, ".farm", "current", "bin", "neofetch") {
		t.Fatalf("stale Snowman link in PREFIX/bin was not refreshed: target=%q err=%v", target, err)
	}
	if resolved, err := filepath.EvalSymlinks(termuxLink); err != nil || resolved != newEntrypoint {
		t.Fatalf("refreshed link does not resolve to the new entrypoint: resolved=%q err=%v", resolved, err)
	}
	if _, err := os.Lstat(filepath.Join(paths.LegacyBin, "neofetch")); !os.IsNotExist(err) {
		t.Fatalf("legacy Snowman link was not removed: %v", err)
	}
}

// LEG-04: a read-only command on a legacy layout must warn (sunset,
// removal next major) and must NOT migrate anything.
func TestReadOnlyLegacyLayoutWarnsAndDoesNotMigrate(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	entrypoint := filepath.Join(paths.Store, "demo-1.0", "payload", "bin", "demo")
	if err := os.MkdirAll(filepath.Dir(entrypoint), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.LegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyLink := filepath.Join(paths.LegacyBin, "demo")
	if err := os.Symlink(entrypoint, legacyLink); err != nil {
		t.Fatal(err)
	}

	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--json", "env", "list"})
	})
	if code != 0 {
		t.Fatalf("read-only env list failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "deprecated legacy layout") || !strings.Contains(stderr, paths.LegacyBin) || !strings.Contains(stderr, "next major") {
		t.Fatalf("read-only legacy layout must warn naming the location and the next-major removal: %q", stderr)
	}
	if target, err := os.Readlink(legacyLink); err != nil || target != entrypoint {
		t.Fatalf("read-only command must not migrate the legacy link: target=%q err=%v", target, err)
	}
	if _, err := os.Lstat(filepath.Join(paths.Bin, "demo")); !os.IsNotExist(err) {
		t.Fatalf("read-only command published a current-bin link: err=%v", err)
	}
}

func TestReadOnlyModernLayoutNoLegacyDeprecationWarning(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	_ = sandboxPathsForHome(t, home)

	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--json", "env", "list"})
	})
	if code != 0 {
		t.Fatalf("read-only env list failed: code=%d stderr=%s", code, stderr)
	}
	if strings.Contains(stderr, "deprecated legacy layout") {
		t.Fatalf("modern layout must not warn: %q", stderr)
	}
}

// LEG-04: a writable mutating env command migrates the legacy link as
// before (cli.go pre-dispatch migration) and emits no sunset warning.
func TestLegacyWritableFreezeMigratesWithoutWarning(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	artifact := makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho demo\n"))
	server := newTestRepository(t, map[string][]byte{"demo": artifact})
	defer server.Close()

	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"env", "install", "main#demo#1.0.0"}); code != 0 {
		t.Fatalf("initial install failed with exit code %d", code)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	dir := db.ProfileClosures["default.toml"]["demo"]
	entrypoint := filepath.Join(paths.Store, dir, "payload", "bin", "demo")
	if err := os.MkdirAll(paths.LegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyLink := filepath.Join(paths.LegacyBin, "demo")
	if err := os.Symlink(entrypoint, legacyLink); err != nil {
		t.Fatal(err)
	}

	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"env", "freeze", "demo#1.0.0"})
	})
	if code != 0 {
		t.Fatalf("env freeze failed: code=%d stderr=%s", code, stderr)
	}
	if strings.Contains(stderr, "deprecated legacy layout") {
		t.Fatalf("writable migration must not emit the sunset warning: %q", stderr)
	}
	if _, err := os.Lstat(legacyLink); !os.IsNotExist(err) {
		t.Fatalf("writable command did not migrate/remove the legacy link: err=%v", err)
	}
	// The desired link target is the generation launcher when the loaded
	// settings carry a GenerationID (it does after a real install), else
	// the store entrypoint; either is a valid migrated target.
	target, err := os.Readlink(filepath.Join(paths.Bin, "demo"))
	if err != nil || (target != entrypoint && !strings.HasPrefix(target, paths.Profiles)) {
		t.Fatalf("current-bin link wrong after migration: target=%q err=%v", target, err)
	}
}

func TestRuntimePathsStayUnderHomeNix(t *testing.T) {
	home := filepath.Join(t.TempDir(), "user-home")
	paths := sandboxPathsForHome(t, home)
	for _, path := range []string{paths.Store, paths.Settings, paths.Database, paths.Transaction} {
		rel, err := filepath.Rel(filepath.Join(home, "snow"), path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			t.Fatalf("runtime path escaped ~/snow: %s", path)
		}
	}
	if strings.Contains(paths.Store, "snowman-go") {
		t.Fatalf("store must not be inside source project: %s", paths.Store)
	}
}

func TestAtomicWriteFileReplacesContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "settings.toml")
	if err := platform.AtomicWriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicWriteFile(path, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "second" {
		t.Fatalf("atomic replacement failed: %q, %v", data, err)
	}
}
