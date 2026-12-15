package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/transaction"
)

// PERF-14: BuildLinkChanges must keep the Bin scan (orphan detection),
// reuse the scanned results, share map builds when provably identical,
// and emit deterministically name-sorted changes.

func linkChangesFixture(t *testing.T) (platform.AppPaths, domain.Database, domain.Settings, map[string]string) {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	for _, dir := range []string{paths.Bin, paths.Store} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rec := domain.InstalledPackage{
		Name: "alpha", Version: "1.0.0", Dir: "alpha-id",
		Entrypoints: []string{"payload/bin/alpha", "payload/bin/zed"},
	}
	db := domain.Database{
		Artifacts:       map[string]domain.InstalledPackage{"alpha-id": rec},
		ProfileClosures: map[string]map[string]string{"main": {"alpha": "alpha-id"}},
	}
	settings := domain.Settings{ProfileName: "main", Enabled: []string{"alpha#1.0.0"}}
	targets := map[string]string{
		"alpha": filepath.Join(paths.Store, "alpha-id", "payload", "bin", "alpha"),
		"zed":   filepath.Join(paths.Store, "alpha-id", "payload", "bin", "zed"),
	}
	return paths, db, settings, targets
}

func TestBuildLinkChangesOrphanOrderingAndReuse(t *testing.T) {
	paths, db, settings, targets := linkChangesFixture(t)
	// alpha already correct; zed missing (creation); orphan is a
	// managed-target-shaped link in neither old nor new map (deletion).
	if err := os.Symlink(targets["alpha"], filepath.Join(paths.Bin, "alpha")); err != nil {
		t.Fatal(err)
	}
	orphanTarget := filepath.Join(paths.Store, "orphan-id", "payload", "bin", "orphan")
	if err := os.Symlink(orphanTarget, filepath.Join(paths.Bin, "m-orphan")); err != nil {
		t.Fatal(err)
	}
	// Foreign link not in any map must be ignored entirely.
	if err := os.Symlink("/usr/bin/foreign", filepath.Join(paths.Bin, "foreign")); err != nil {
		t.Fatal(err)
	}
	want := []transaction.Link{
		{Name: "m-orphan", OldTarget: orphanTarget, NewTarget: ""},
		{Name: "zed", OldTarget: "", NewTarget: targets["zed"]},
	}
	for attempt := 0; attempt < 10; attempt++ {
		// Identical old/new inputs also exercise the shared-map reuse path.
		got, err := BuildLinkChanges(paths, db, db, settings, settings)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("attempt %d: BuildLinkChanges = %+v, want %+v", attempt, got, want)
		}
	}
}

func TestBuildLinkChangesReuseWithChangedEnabled(t *testing.T) {
	paths, db, _, targets := linkChangesFixture(t)
	if err := os.Symlink(targets["alpha"], filepath.Join(paths.Bin, "alpha")); err != nil {
		t.Fatal(err)
	}
	oldSettings := domain.Settings{ProfileName: "main", Enabled: []string{"alpha#1.0.0"}}
	// Same closure and link-relevant fields; an irrelevant field differs,
	// so the new link map is built from the reused old packages map.
	newDB := domain.Database{
		Artifacts: map[string]domain.InstalledPackage{"alpha-id": {
			Name: "alpha", Version: "1.0.0", Dir: "alpha-id", Description: "changed",
			Entrypoints: []string{"payload/bin/alpha", "payload/bin/zed"},
		}},
		ProfileClosures: map[string]map[string]string{"main": {"alpha": "alpha-id"}},
	}
	newSettings := domain.Settings{ProfileName: "main", Enabled: []string{}}
	got, err := BuildLinkChanges(paths, db, newDB, oldSettings, newSettings)
	if err != nil {
		t.Fatal(err)
	}
	want := []transaction.Link{{Name: "alpha", OldTarget: targets["alpha"], NewTarget: ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildLinkChanges = %+v, want %+v", got, want)
	}
}

func TestBuildLinkChangesNonSymlinkConflict(t *testing.T) {
	paths, db, settings, _ := linkChangesFixture(t)
	// A regular file where a desired link belongs: the cached scan must
	// reproduce transaction.ReadLink's binary_conflict outcome.
	if err := os.WriteFile(filepath.Join(paths.Bin, "alpha"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildLinkChanges(paths, db, db, settings, settings); err == nil {
		t.Fatal("expected binary_conflict for non-symlink Bin entry")
	}
}

func TestBuildLinkChangesForeignConflict(t *testing.T) {
	paths, db, settings, _ := linkChangesFixture(t)
	// Foreign-owned symlink occupying a desired name must conflict, as
	// before (its scan result is cached but ownership check is unchanged).
	if err := os.Symlink("/usr/bin/foreign", filepath.Join(paths.Bin, "alpha")); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildLinkChanges(paths, db, db, settings, settings); err == nil {
		t.Fatal("expected binary_conflict for foreign-owned link")
	}
}
