package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

// envStorePkg builds a build-identity-valid InstalledPackage record.
func envStorePkg(name, version, fill string) domain.InstalledPackage {
	hash := strings.Repeat(fill, 64)
	return domain.InstalledPackage{
		Name: name, Version: version, Hash: hash,
		ManifestHash: strings.Repeat("b", 64), ChecksumsHash: strings.Repeat("c", 64),
		Dir:               store.PackageDirectory(hash, name, version),
		Source:            "fixture",
		Files:             []string{"payload/bin/" + name},
		Entrypoints:       []string{"payload/bin/" + name},
		Dependencies:      []string{},
		MaintainerScripts: []string{},
	}
}

func writeEnvStoreDir(t *testing.T, paths platform.AppPaths, pkg domain.InstalledPackage) {
	t.Helper()
	dir := filepath.Join(paths.Store, pkg.Dir, "payload", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pkg.Name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteUnreferencedRemovedArtifactsKeepsOtherProfileReference(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := envStorePkg("shared", "1.0.0", "a")
	writeEnvStoreDir(t, paths, shared)
	db := store.EmptyDatabase()
	db.Artifacts[shared.Dir] = shared
	db.ProfileClosures["other.toml"] = map[string]string{"shared": shared.Dir}
	if err := store.SaveDatabase(paths.Database, db); err != nil {
		t.Fatal(err)
	}
	if err := deleteUnreferencedRemovedArtifacts(paths, []domain.InstalledPackage{shared}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, shared.Dir)); err != nil {
		t.Fatalf("artifact referenced by another profile must survive: %v", err)
	}
	reloaded, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Artifacts[shared.Dir]; !ok {
		t.Fatal("artifact record referenced by another profile must survive")
	}
}

func TestDeleteUnreferencedRemovedArtifactsDeletesUnreferenced(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := envStorePkg("shared", "1.0.0", "a")
	writeEnvStoreDir(t, paths, shared)
	db := store.EmptyDatabase()
	db.Artifacts[shared.Dir] = shared
	// No closure references it (post-remove state).
	db.ProfileClosures["default.toml"] = map[string]string{}
	if err := store.SaveDatabase(paths.Database, db); err != nil {
		t.Fatal(err)
	}
	if err := deleteUnreferencedRemovedArtifacts(paths, []domain.InstalledPackage{shared}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, shared.Dir)); !os.IsNotExist(err) {
		t.Fatalf("unreferenced artifact dir must be gone, stat err=%v", err)
	}
	reloaded, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Artifacts[shared.Dir]; ok {
		t.Fatal("unreferenced artifact record must be gone")
	}
	for key, pkg := range reloaded.Packages {
		if pkg.Dir == shared.Dir {
			t.Fatalf("Packages entry %q for deleted dir must be gone", key)
		}
	}
}

// Regression (police ENV-STORE must-fix): a legacy-origin DB keeps the
// removed package's own Packages record (load copies Packages→Artifacts
// but never clears Packages). That record must not pin its own Dir, or
// physical deletion never happens. A DIFFERENT package's legacy Packages
// record still pins its Dir.
func TestDeleteUnreferencedRemovedArtifactsLegacyPackagesSelfPin(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := envStorePkg("shared", "1.0.0", "a")
	other := envStorePkg("other", "1.0.0", "d")
	writeEnvStoreDir(t, paths, shared)
	writeEnvStoreDir(t, paths, other)
	db := store.EmptyDatabase()
	db.Artifacts[shared.Dir] = shared
	db.Artifacts[other.Dir] = other
	// Legacy-origin shape: both Packages records present, no closure
	// references either Dir.
	db.Packages["shared"] = shared
	db.Packages["other"] = other
	db.ProfileClosures["default.toml"] = map[string]string{}
	if err := store.SaveDatabase(paths.Database, db); err != nil {
		t.Fatal(err)
	}
	// Duplicate target Dir (same artifact listed twice) must be handled
	// once, without error.
	if err := deleteUnreferencedRemovedArtifacts(paths, []domain.InstalledPackage{shared, shared}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, shared.Dir)); !os.IsNotExist(err) {
		t.Fatalf("legacy Packages record must not self-pin: dir still present, stat err=%v", err)
	}
	reloaded, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Artifacts[shared.Dir]; ok {
		t.Fatal("target Artifacts record must be gone")
	}
	for key, pkg := range reloaded.Packages {
		if pkg.Dir == shared.Dir {
			t.Fatalf("target Packages entry %q must be gone", key)
		}
	}
	// Companion: the non-target legacy record still pins its package.
	if _, err := os.Stat(filepath.Join(paths.Store, other.Dir)); err != nil {
		t.Fatalf("non-target legacy package dir must survive: %v", err)
	}
	if _, ok := reloaded.Artifacts[other.Dir]; !ok {
		t.Fatal("non-target Artifacts record must survive")
	}
	foundOther := false
	for _, pkg := range reloaded.Packages {
		if pkg.Dir == other.Dir {
			foundOther = true
		}
	}
	if !foundOther {
		t.Fatal("non-target Packages record must survive")
	}
}

func TestDeleteUnreferencedRemovedArtifactsRefusesUnsafeDir(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveDatabase(paths.Database, store.EmptyDatabase()); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(paths.Store, "..", "victim")
	if err := os.MkdirAll(filepath.Dir(victim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := deleteUnreferencedRemovedArtifacts(paths, []domain.InstalledPackage{{Name: "evil", Version: "1.0.0", Dir: "../victim"}})
	typed, ok := apperrors.As(err)
	if !ok || typed.Code != "io_error" {
		t.Fatalf("unsafe dir must fail io_error, got %v", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("unsafe dir target must not be removed: %v", err)
	}
}

// Dry-run must leave the artifact, the database file and the profile
// untouched: EnvRemoveManyLoaded returns before the physical-deletion
// pass when opts.DryRun is set.
func TestEnvRemoveDryRunLeavesEverything(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	pkg := writeDoctorFixture(t, paths, "demo")
	settings := domain.Settings{ProfileName: "default.toml", Enabled: []string{"demo#1.0.0"}}
	db := store.EmptyDatabase()
	db.Artifacts[pkg.Dir] = pkg
	db.ProfileClosures["default.toml"] = map[string]string{"demo": pkg.Dir}
	if err := store.SaveDatabase(paths.Database, db); err != nil {
		t.Fatal(err)
	}
	dbBefore, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnvRemoveManyLoaded(paths, []string{"demo#1.0.0"}, ExecutionOptions{DryRun: true}, nil, nil, settings, settings, db); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, pkg.Dir)); err != nil {
		t.Fatalf("dry-run must not delete artifact dir: %v", err)
	}
	dbAfter, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if string(dbBefore) != string(dbAfter) {
		t.Fatal("dry-run must not rewrite the database")
	}
}

func TestInspectFilesStoreWideFallback(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	settings := domain.Settings{ProfileName: "default.toml"}
	oldPkg := envStorePkg("foo", "1.0.0", "a")
	newPkg := envStorePkg("foo", "2.0.0", "d")
	db := store.EmptyDatabase()
	db.Artifacts[oldPkg.Dir] = oldPkg
	db.Artifacts[newPkg.Dir] = newPkg
	// No profile closure at all: store-only packages.
	report, err := InspectInstalledPackageFiles(paths, settings, db, "foo#1.0.0")
	if err != nil {
		t.Fatalf("store-only files lookup: %v", err)
	}
	if report.Version != "1.0.0" || report.StoreDir != filepath.Join(paths.Store, oldPkg.Dir) {
		t.Fatalf("unexpected report: %+v", report)
	}
	// No version: highest store version wins.
	report, err = InspectInstalledPackageFiles(paths, settings, db, "foo")
	if err != nil {
		t.Fatalf("no-version files lookup: %v", err)
	}
	if report.Version != "2.0.0" {
		t.Fatalf("no-version must pick highest version, got %q", report.Version)
	}
	// Version mismatch anywhere: not installed.
	if _, err := InspectInstalledPackageFiles(paths, settings, db, "foo#3.0.0"); err == nil {
		t.Fatal("version mismatch must fail")
	} else if typed, ok := apperrors.As(err); !ok || typed.Code != "package_not_installed" {
		t.Fatalf("version mismatch must be package_not_installed, got %v", err)
	}
	// Profile entry still wins over a higher store version.
	db.ProfileClosures["default.toml"] = map[string]string{"foo": oldPkg.Dir}
	report, err = InspectInstalledPackageFiles(paths, settings, db, "foo")
	if err != nil {
		t.Fatal(err)
	}
	if report.Version != "1.0.0" {
		t.Fatalf("profile version must win, got %q", report.Version)
	}
}

func TestFindPackageOwningCommandStoreWideFallback(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	settings := domain.Settings{ProfileName: "default.toml"}
	bar := envStorePkg("bar", "1.0.0", "a")
	bar.Entrypoints = []string{"payload/bin/barcmd"}
	db := store.EmptyDatabase()
	db.Artifacts[bar.Dir] = bar
	// Unreferenced store-only artifact: Profile must be empty.
	matches, err := FindPackageOwningCommand(paths, settings, db, "barcmd")
	if err != nil {
		t.Fatalf("store-only owns lookup: %v", err)
	}
	if len(matches) != 1 || matches[0].Package != "bar" || matches[0].Profile != "" {
		t.Fatalf("unexpected matches: %+v", matches)
	}
	// Referenced by another profile's closure: Profile names it.
	db.ProfileClosures["other.toml"] = map[string]string{"bar": bar.Dir}
	matches, err = FindPackageOwningCommand(paths, settings, db, "barcmd")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || matches[0].Profile != "other" {
		t.Fatalf("expected referencing profile 'other', got %+v", matches)
	}
}

func TestInspectWhyStoreWideFallback(t *testing.T) {
	settings := domain.Settings{ProfileName: "default.toml"}
	lib := envStorePkg("lib", "1.0.0", "a")
	appPkg := envStorePkg("app", "1.0.0", "d")
	appPkg.Dependencies = []string{"lib"}
	db := store.EmptyDatabase()
	db.Artifacts[lib.Dir] = lib
	db.Artifacts[appPkg.Dir] = appPkg
	// Neither package is in the active profile closure.
	report, err := InspectPackageReverseDependencies(settings, db, "lib#1.0.0")
	if err != nil {
		t.Fatalf("store-only why lookup: %v", err)
	}
	if report.Explicit {
		t.Fatal("store-only package must not be explicit")
	}
	if report.ProfileName != "default" {
		t.Fatalf("ProfileName keeps the settings profile, got %q", report.ProfileName)
	}
	if len(report.DeclaredBy) != 1 || report.DeclaredBy[0] != "app#1.0.0" {
		t.Fatalf("declarer from store-only package expected, got %v", report.DeclaredBy)
	}
	// Version mismatch anywhere: not installed.
	if _, err := InspectPackageReverseDependencies(settings, db, "lib#9.9.9"); err == nil {
		t.Fatal("version mismatch must fail")
	}
}
