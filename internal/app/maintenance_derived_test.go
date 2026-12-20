package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
)

// Phase 3 GC roots: only retained generation closures keep artifacts
// alive. An artifact referenced solely by (stale/phantom) DB records
// is collected; one referenced by a retained generation is kept even
// when the DB cache is empty.
func TestCollectStoreGCRootsFromGenerationsOnly(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	for _, dir := range []string{paths.Store, paths.Profiles, paths.Cache, paths.Staging} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(paths.Profiles, "default.toml"), []byte("enabled = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	referenced := writeDoctorFixture(t, paths, "demo")
	phantomDir := "phantom-only-in-db"
	if err := os.MkdirAll(filepath.Join(paths.Store, phantomDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.Store, phantomDir, "payload.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	generation, err := profilefiles.NewGeneration([]string{"demo#1.0.0"},
		map[string]string{"demo": referenced.Dir}, map[string]string{}, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, "default.toml", generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	pointerPath, err := profilefiles.PointerPath(paths.Profiles, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointerPath, []byte(generation.ID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The DB claims the phantom is live (Packages + stale closure);
	// generation roots must win and the phantom must be collected.
	db := store.EmptyDatabase()
	db.Packages["phantom"] = domain.InstalledPackage{Name: "phantom", Version: "9.9.9", Dir: phantomDir}
	db.Artifacts[phantomDir] = db.Packages["phantom"]
	db.ProfileClosures["default.toml"] = map[string]string{"phantom": phantomDir}

	report, err := CollectStoreGC(paths, db, false)
	if err != nil {
		t.Fatalf("CollectStoreGC: %v", err)
	}
	if report.RemovedItems != 1 {
		t.Fatalf("GC removed %d items, want exactly the phantom", report.RemovedItems)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, phantomDir)); !os.IsNotExist(err) {
		t.Fatalf("phantom artifact referenced only by DB must be collected, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, referenced.Dir)); err != nil {
		t.Fatalf("generation-referenced artifact must be kept: %v", err)
	}
}
