package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/repository/apt"
)

// LOCK-P1 integration tests: seal at index v1, mutate the mutable
// signed repo to v2-only, and verify profiles update resolves from
// the lock snapshot (default), the live index (--refresh / missing
// snapshot), never silently from mismatched bytes.

type lockFixture struct {
	paths            platform.AppPaths
	repo             *mutableAPTRepo
	debLib1, debLib2 []byte
	debA1, debA2     []byte
	debB1, debB2     []byte
}

func newLockFixture(t *testing.T) lockFixture {
	t.Helper()
	fix := lockFixture{
		debLib1: makeTestPackage(t, "pkglib", "1.0.0", nil, []byte("#!/bin/sh\necho pkglib-v1\n")),
		debLib2: makeTestPackage(t, "pkglib", "2.0.0", nil, []byte("#!/bin/sh\necho pkglib-v2\n")),
		debA1:   makeTestPackage(t, "pkga", "1.0.0", []string{"pkglib>=1.0.0"}, []byte("#!/bin/sh\necho pkga-v1\n")),
		debA2:   makeTestPackage(t, "pkga", "2.0.0", []string{"pkglib>=2.0.0"}, []byte("#!/bin/sh\necho pkga-v2\n")),
		debB1:   makeTestPackage(t, "pkgb", "1.0.0", nil, []byte("#!/bin/sh\necho pkgb-v1\n")),
		debB2:   makeTestPackage(t, "pkgb", "2.0.0", nil, []byte("#!/bin/sh\necho pkgb-v2\n")),
	}
	server, repo := newMutableAPTRepo(t, map[string][]byte{"a1": fix.debA1, "lib1": fix.debLib1, "b1": fix.debB1})
	fix.repo = repo
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PREFIX", t.TempDir())
	fix.paths = platform.PathsForHome(home)
	settings := domain.Settings{Channels: []domain.Channel{{
		Name: "fixture", URL: server.URL, Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture(),
	}}, Enabled: []string{}}
	if err := config.SaveSettings(fix.paths.Settings, settings); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	return fix
}

func (f lockFixture) install(t *testing.T, spec string) {
	t.Helper()
	opts := app.ExecutionOptions{CacheDir: f.paths.Cache, ForceRefresh: true, Yes: true}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(f.paths, []string{spec}, "", opts, nil, nil); err != nil {
		t.Fatalf("install %s: %v", spec, err)
	}
}

func (f lockFixture) update(t *testing.T, opts app.ExecutionOptions) error {
	t.Helper()
	if opts.CacheDir == "" {
		opts.CacheDir = f.paths.Cache
	}
	opts.Yes = true
	return app.UpdateProfileWithPlanWithOptions(f.paths, "", true, opts, nil)
}

func (f lockFixture) installed(t *testing.T) map[string]domain.InstalledPackage {
	t.Helper()
	return seedClosureFixture{paths: f.paths}.installed(t)
}

func (f lockFixture) currentGeneration(t *testing.T) domain.ProfileGeneration {
	t.Helper()
	settings, err := config.LoadSettings(f.paths)
	if err != nil {
		t.Fatal(err)
	}
	id, err := profilefiles.ReadCurrent(f.paths.Profiles, settings.ProfileName)
	if err != nil || id == "" {
		t.Fatalf("ReadCurrent = %q, %v", id, err)
	}
	path, err := profilefiles.ManifestPath(f.paths.Profiles, settings.ProfileName, id)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := profilefiles.ReadManifest(path, settings.ProfileName, id)
	if err != nil {
		t.Fatal(err)
	}
	return gen
}

func (f lockFixture) snapshotPath(identity string) string {
	return filepath.Join(apt.IndexSnapshotDir(f.paths.Cache), identity+".json")
}

// Seal at v1, mutate to v2-only: locked profiles update keeps the
// v1 closure exactly (Dirs unchanged); --refresh bypasses the lock
// but resolves the same exact 1.0.0 from the live index (and fails
// when 1.0.0 has left the live index).
func TestLockProfilesUpdateUsesSnapshotUntilRefresh(t *testing.T) {
	fix := newLockFixture(t)
	fix.install(t, "fixture#pkga#1.0.0")

	before := fix.installed(t)
	if before["pkga"].Version != "1.0.0" || before["pkglib"].Version != "1.0.0" {
		t.Fatalf("v1 seal = pkga %q pkglib %q, want 1.0.0/1.0.0", before["pkga"].Version, before["pkglib"].Version)
	}
	gen := fix.currentGeneration(t)
	if len(gen.Channels) != 1 || gen.Channels[0].IndexIdentity == "" {
		t.Fatalf("sealed generation has no lock snapshot: %+v", gen.Channels)
	}
	if _, err := os.Lstat(fix.snapshotPath(gen.Channels[0].IndexIdentity)); err != nil {
		t.Fatalf("snapshot store missing sealed identity: %v", err)
	}

	// Live index now serves ONLY v2 packages.
	fix.repo.set(t, map[string][]byte{"a2": fix.debA2, "lib2": fix.debLib2})

	if err := fix.update(t, app.ExecutionOptions{}); err != nil {
		t.Fatalf("locked profiles update: %v", err)
	}
	after := fix.installed(t)
	if after["pkga"].Version != "1.0.0" || after["pkga"].Dir != before["pkga"].Dir {
		t.Fatalf("locked update moved pkga: %+v (was %+v)", after["pkga"], before["pkga"])
	}
	if after["pkglib"].Version != "1.0.0" || after["pkglib"].Dir != before["pkglib"].Dir {
		t.Fatalf("locked update moved pkglib: %+v (was %+v)", after["pkglib"], before["pkglib"])
	}

	// --refresh bypasses the lock (live index) but keeps EXACT stored
	// versions: with 1.0.0 and 2.0.0 both live, refresh must stay at
	// 1.0.0 (a latest-bump would pick 2.0.0 — this leg discriminates).
	fix.repo.set(t, map[string][]byte{"a1": fix.debA1, "a2": fix.debA2, "lib1": fix.debLib1, "lib2": fix.debLib2})
	if err := fix.update(t, app.ExecutionOptions{ForceRefresh: true}); err != nil {
		t.Fatalf("refresh profiles update: %v", err)
	}
	after = fix.installed(t)
	if after["pkga"].Version != "1.0.0" || after["pkga"].Dir != before["pkga"].Dir {
		t.Fatalf("refresh (exact) moved pkga: %+v, want exact 1.0.0 %+v", after["pkga"], before["pkga"])
	}
	if after["pkglib"].Version != "1.0.0" || after["pkglib"].Dir != before["pkglib"].Dir {
		t.Fatalf("refresh (exact) moved pkglib: %+v, want exact 1.0.0 %+v", after["pkglib"], before["pkglib"])
	}

	// --refresh against a v2-only live index: exact 1.0.0 is gone, so
	// refresh must FAIL (version_not_found) rather than bump to 2.0.0,
	// and the locked closure stays untouched.
	fix.repo.set(t, map[string][]byte{"a2": fix.debA2, "lib2": fix.debLib2})
	err := fix.update(t, app.ExecutionOptions{ForceRefresh: true})
	if err == nil {
		t.Fatal("refresh profiles update against v2-only index succeeded, want exact-version failure")
	}
	if !strings.Contains(err.Error(), "pkga 1.0.0") {
		t.Fatalf("refresh failure must name exact pkga 1.0.0: %v", err)
	}
	if got := fix.installed(t); got["pkga"].Version != "1.0.0" || got["pkglib"].Version != "1.0.0" {
		t.Fatalf("failed refresh changed closure: %+v", got)
	}
}

// Corrupt snapshot bytes: locked profiles update hard-errors naming
// the channel and leaves the closure untouched.
func TestLockSnapshotTamperHardError(t *testing.T) {
	fix := newLockFixture(t)
	fix.install(t, "fixture#pkga#1.0.0")
	gen := fix.currentGeneration(t)
	snapPath := fix.snapshotPath(gen.Channels[0].IndexIdentity)
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), raw...)
	idx := len(tampered) / 2
	if tampered[idx] == 'A' {
		tampered[idx] = 'B'
	} else {
		tampered[idx] = 'A'
	}
	if err := os.WriteFile(snapPath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	fix.repo.set(t, map[string][]byte{"a2": fix.debA2, "lib2": fix.debLib2})

	err = fix.update(t, app.ExecutionOptions{})
	if err == nil {
		t.Fatal("profiles update with tampered snapshot succeeded, want hard error")
	}
	if !strings.Contains(err.Error(), "fixture") || !strings.Contains(err.Error(), "lock snapshot") {
		t.Fatalf("tamper error must name channel + lock: %v", err)
	}
	if got := fix.installed(t); got["pkga"].Version != "1.0.0" || got["pkglib"].Version != "1.0.0" {
		t.Fatalf("tamper refusal changed closure: %+v", got)
	}
}

// Missing snapshot (pruned store): profiles update falls back to the
// live index with a visible warning.
func TestLockMissingSnapshotFallsBackLiveWithWarning(t *testing.T) {
	fix := newLockFixture(t)
	fix.install(t, "fixture#pkga#1.0.0")
	if err := os.RemoveAll(apt.IndexSnapshotDir(fix.paths.Cache)); err != nil {
		t.Fatal(err)
	}
	// Live index still serves 1.0 (plus 2.0): exact fallback succeeds.
	fix.repo.set(t, map[string][]byte{"a1": fix.debA1, "a2": fix.debA2, "lib1": fix.debLib1, "lib2": fix.debLib2})

	var warnings []string
	restore := config.SetWarningSink(func(msg string) { warnings = append(warnings, msg) })
	err := fix.update(t, app.ExecutionOptions{})
	restore()
	if err != nil {
		t.Fatalf("profiles update with missing snapshot: %v", err)
	}
	found := false
	for _, w := range warnings {
		if strings.Contains(w, "lock snapshot missing for channel fixture") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing-snapshot warning not emitted; warnings=%q", warnings)
	}
	if got := fix.installed(t); got["pkga"].Version != "1.0.0" {
		t.Fatalf("fallback update pkga = %q, want live-exact 1.0.0", got["pkga"].Version)
	}
}

// Pre-P2 generation (manifest without Channels): live resolution,
// existing behavior, and NO missing-snapshot warning (decided).
func TestLockPreP2GenerationResolvesLiveWithoutWarning(t *testing.T) {
	fix := newLockFixture(t)
	fix.install(t, "fixture#pkga#1.0.0")

	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatal(err)
	}
	gen := fix.currentGeneration(t)
	gen.Channels = nil
	digest, err := profilefiles.Digest(gen)
	if err != nil {
		t.Fatal(err)
	}
	gen.Digest = digest
	encoded, err := profilefiles.Encode(gen)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := profilefiles.ManifestPath(fix.paths.Profiles, settings.ProfileName, gen.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(apt.IndexSnapshotDir(fix.paths.Cache)); err != nil {
		t.Fatal(err)
	}
	// Live index retains 1.0 alongside 2.0.
	fix.repo.set(t, map[string][]byte{"a1": fix.debA1, "a2": fix.debA2, "lib1": fix.debLib1, "lib2": fix.debLib2})

	var warnings []string
	restore := config.SetWarningSink(func(msg string) { warnings = append(warnings, msg) })
	err = fix.update(t, app.ExecutionOptions{})
	restore()
	if err != nil {
		t.Fatalf("pre-P2 profiles update: %v", err)
	}
	for _, w := range warnings {
		if strings.Contains(w, "lock snapshot missing") {
			t.Fatalf("pre-P2 generation must not warn about missing snapshot: %q", warnings)
		}
	}
	if got := fix.installed(t); got["pkga"].Version != "1.0.0" {
		t.Fatalf("pre-P2 update pkga = %q, want 1.0.0", got["pkga"].Version)
	}
}

// Dry-run profiles update under lock: no writes anywhere (tree hash,
// selector, snapshot store), no selector change.
func TestLockProfilesUpdateDryRunWritesNothing(t *testing.T) {
	fix := newLockFixture(t)
	fix.install(t, "fixture#pkga#1.0.0")
	genBefore := fix.currentGeneration(t)
	fix.repo.set(t, map[string][]byte{"a2": fix.debA2, "lib2": fix.debLib2})

	before := profileGateHashTree(t, fix.paths.Root)
	if err := fix.update(t, app.ExecutionOptions{DryRun: true}); err != nil {
		t.Fatalf("dry-run locked profiles update: %v", err)
	}
	if after := profileGateHashTree(t, fix.paths.Root); after != before {
		t.Fatal("dry-run profiles update changed the tree (incl. snapshot store)")
	}
	if gen := fix.currentGeneration(t); gen.ID != genBefore.ID {
		t.Fatalf("dry-run moved selector: %q -> %q", genBefore.ID, gen.ID)
	}
	if got := fix.installed(t); got["pkga"].Version != "1.0.0" {
		t.Fatalf("dry-run changed pkga to %q", got["pkga"].Version)
	}
}

// Env install of a NEW package after index mutation resolves live
// (newest), never from the lock snapshot.
func TestLockEnvInstallNewPackageResolvesLive(t *testing.T) {
	fix := newLockFixture(t)
	fix.install(t, "fixture#pkga#1.0.0")
	// Live index: v2-only world, pkgb 2.0 is the newest pkgb.
	fix.repo.set(t, map[string][]byte{"a2": fix.debA2, "lib2": fix.debLib2, "b2": fix.debB2})

	fix.install(t, "fixture#pkgb#latest")
	installed := fix.installed(t)
	if got := installed["pkgb"]; got.Version != "2.0.0" {
		t.Fatalf("env install pkgb#latest after mutation = %q, want live newest 2.0.0", got.Version)
	}
	if got := installed["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("env install disturbed seeded pkga: %q, want 1.0.0", got.Version)
	}
}
