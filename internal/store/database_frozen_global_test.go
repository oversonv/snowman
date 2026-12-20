package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
)

// sealFrozenGen writes a current generation for profile with explicit
// CreatedAt (deterministic newest-snapshot ordering) and, when
// global != nil, a sealed FrozenGlobal snapshot.
func sealFrozenGen(t *testing.T, paths platform.AppPaths, profile string, closure, frozen, global map[string]string, createdAt time.Time) domain.ProfileGeneration {
	t.Helper()
	generation, err := profilefiles.NewGeneration(nil, closure, frozen, profile)
	if err != nil {
		t.Fatal(err)
	}
	generation.CreatedAt = createdAt
	if global != nil {
		generation, err = profilefiles.WithFrozenGlobal(generation, global)
	} else {
		var digestErr error
		generation.Digest, digestErr = profilefiles.Digest(generation)
		err = digestErr
	}
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, profile, generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return generation
}

func frozenGlobalSetup(t *testing.T, profiles ...string) platform.AppPaths {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	for _, dir := range []string{paths.Store, paths.Profiles, filepath.Dir(paths.Database)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, profile := range profiles {
		if err := os.WriteFile(filepath.Join(paths.Profiles, profile), []byte("enabled = []\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func writeCurrentPointer(t *testing.T, paths platform.AppPaths, profile, id string) {
	t.Helper()
	pointerPath, err := profilefiles.PointerPath(paths.Profiles, profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointerPath, []byte(id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// M-1 (1): a global-only pin (package absent from the sealing
// profile, so no per-profile Frozen entry anywhere) is sealed in
// FrozenGlobal and survives cache deletion.
func TestFrozenGlobalOnlyPinSurvivesRebuild(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	paths := frozenGlobalSetup(t, "default.toml")
	gen := sealFrozenGen(t, paths, "default.toml", map[string]string{}, map[string]string{},
		map[string]string{"demo": "1.0.0"}, base)
	writeCurrentPointer(t, paths, "default.toml", gen.ID)

	rebuilt, err := LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		t.Fatalf("rebuild load: %v", err)
	}
	if rebuilt.FrozenPackages["demo"] != "1.0.0" {
		t.Fatalf("global-only pin lost on rebuild: %#v", rebuilt.FrozenPackages)
	}
	if !IsPackageFrozen(rebuilt, "default.toml", "demo", "1.0.0") {
		t.Fatal("global-only pin not effective after rebuild")
	}
}

// M-1 (2): total unfreeze sealed into profile A must not resurrect
// from profile B's older generation carrying the pin in both Frozen
// and its older FrozenGlobal snapshot.
func TestFrozenGlobalUnfreezeNoResurrection(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	paths := frozenGlobalSetup(t, "default.toml", "work.toml")
	workGen := sealFrozenGen(t, paths, "work.toml", map[string]string{},
		map[string]string{"demo": "1.0.0"}, map[string]string{"demo": "1.0.0"}, base)
	writeCurrentPointer(t, paths, "work.toml", workGen.ID)
	// A unfreezes later: newest generation seals the registry WITHOUT demo.
	defaultGen := sealFrozenGen(t, paths, "default.toml", map[string]string{},
		map[string]string{}, map[string]string{}, base.Add(time.Hour))
	writeCurrentPointer(t, paths, "default.toml", defaultGen.ID)

	// The sealed empty snapshot must be present-but-empty on disk.
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, "default.toml", defaultGen.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"frozen_global": {}`) {
		t.Fatalf("empty global snapshot must seal explicitly, manifest: %s", raw)
	}

	rebuilt, err := LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		t.Fatalf("rebuild load: %v", err)
	}
	if len(rebuilt.FrozenPackages) != 0 {
		t.Fatalf("unfrozen pin resurrected in global registry: %#v", rebuilt.FrozenPackages)
	}
	for _, profile := range []string{"default.toml", "work.toml"} {
		if IsPackageFrozen(rebuilt, profile, "demo", "1.0.0") {
			t.Fatalf("unfrozen pin resurrected for profile %s", profile)
		}
		if pinned := rebuilt.ProfileFrozen[profile]["demo"]; pinned != "" {
			t.Fatalf("profile %s frozen pin resurrected: %q", profile, pinned)
		}
	}
}

// M-1 (3): pins sealed by different profiles both survive rebuild
// (newest snapshot is cumulative; B's per-profile pin kept because
// the newest registry still carries it).
func TestFrozenGlobalBothProfilesPinsSurvive(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	paths := frozenGlobalSetup(t, "default.toml", "work.toml")
	workGen := sealFrozenGen(t, paths, "work.toml", map[string]string{},
		map[string]string{"other": "2.0.0"}, map[string]string{"other": "2.0.0"}, base)
	writeCurrentPointer(t, paths, "work.toml", workGen.ID)
	defaultGen := sealFrozenGen(t, paths, "default.toml", map[string]string{},
		map[string]string{}, map[string]string{"demo": "1.0.0", "other": "2.0.0"}, base.Add(time.Hour))
	writeCurrentPointer(t, paths, "default.toml", defaultGen.ID)

	rebuilt, err := LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		t.Fatalf("rebuild load: %v", err)
	}
	if rebuilt.FrozenPackages["demo"] != "1.0.0" || rebuilt.FrozenPackages["other"] != "2.0.0" {
		t.Fatalf("global registry incomplete after rebuild: %#v", rebuilt.FrozenPackages)
	}
	if !IsPackageFrozen(rebuilt, "default.toml", "demo", "1.0.0") {
		t.Fatal("demo pin lost after rebuild")
	}
	if !IsPackageFrozen(rebuilt, "work.toml", "other", "2.0.0") {
		t.Fatal("other pin lost after rebuild")
	}
	if rebuilt.ProfileFrozen["work.toml"]["other"] != "2.0.0" {
		t.Fatalf("work per-profile pin lost: %#v", rebuilt.ProfileFrozen["work.toml"])
	}
}

// Should-fix #2: a valid-but-stale cache (present-but-wrong closure
// and frozen) is reconciled manifest-wins at load.
func TestStaleCacheReconciledManifestWins(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	paths := frozenGlobalSetup(t, "default.toml")
	pkg := writeDerivedFixture(t, paths, "demo", "1.0.0")
	gen := sealFrozenGen(t, paths, "default.toml",
		map[string]string{"demo": pkg.Dir}, map[string]string{"demo": "1.0.0"},
		map[string]string{"demo": "1.0.0"}, base)
	writeCurrentPointer(t, paths, "default.toml", gen.ID)

	stale := EmptyDatabase()
	stale.Artifacts[pkg.Dir] = pkg
	stale.ProfileClosures["default.toml"] = map[string]string{} // present-but-stale
	stale.ProfileFrozen["default.toml"] = map[string]string{"demo": "9.9.9"}
	stale.FrozenPackages["demo"] = "1.0.0"
	if err := SaveDatabase(paths.Database, stale); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		t.Fatalf("stale-cache load: %v", err)
	}
	if got := loaded.ProfileClosures["default.toml"]["demo"]; got != pkg.Dir {
		t.Fatalf("stale closure not reconciled to manifest: %#v", loaded.ProfileClosures["default.toml"])
	}
	if got := loaded.ProfileFrozen["default.toml"]["demo"]; got != "1.0.0" {
		t.Fatalf("stale frozen not reconciled to manifest: %#v", loaded.ProfileFrozen["default.toml"])
	}
}
