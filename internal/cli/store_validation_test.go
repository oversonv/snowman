package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

func TestLegacyDatabaseMigrationPreservesVersions(t *testing.T) {
	paths := sandboxPaths(t)
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]map[string]string{
		"old-one": {"name": "demo", "version": "1.0.0", "dir": "abc-demo-1.0.0"},
		"old-two": {"name": "demo", "version": "2.0.0", "dir": "def-demo-2.0.0"},
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Database, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(paths.Store, "abc-demo-1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(paths.Store, "def-demo-2.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	// LEG-02: legacy records are promoted into Artifacts on load and the
	// LegacyPackages map is purged (tombstone field kept for decode compat).
	if db.Packages["demo"].Version != "2.0.0" || len(db.LegacyPackages) != 0 {
		t.Fatalf("migration did not preserve both versions: %#v", db)
	}
	if db.Artifacts["abc-demo-1.0.0"].Version != "1.0.0" || db.Packages["demo"].Version != "2.0.0" {
		t.Fatalf("migration did not preserve active and legacy versions: active=%#v artifacts=%#v", db.Packages["demo"], db.Artifacts)
	}
}

func TestPackageManifestRejectsDuplicateFieldsAndUnknownSections(t *testing.T) {
	invalid := []string{
		"[package]\nname = \"demo\"\nname = \"other\"\nversion = \"1.0.0\"\n",
		"[package]\nname = \"demo\"\nversion = \"1.0.0\"\n[other]\nvalue = \"x\"\n",
	}
	for _, raw := range invalid {
		if _, err := store.ParsePackageTOML([]byte(raw)); err == nil {
			t.Errorf("expected invalid package metadata to be rejected: %s", raw)
		}
	}
}

func TestUnsafeStoreDirectoryNamesAreRejected(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../outside", "/tmp/store", `..\\outside`, "dir/subdir"} {
		if store.SafeStoreDirectoryName(name) {
			t.Errorf("unsafe store directory name accepted: %q", name)
		}
	}
}

func TestPackagePlatformAndArchitectureAreChecked(t *testing.T) {
	manifest := fmt.Sprintf("[package]\nname = \"demo\"\nversion = \"1.0.0\"\nplatform = %q\narchitecture = \"all\"\n", "plan9")
	if _, err := store.ParsePackageTOML([]byte(manifest)); err == nil {
		t.Fatal("package for an unsupported platform must be rejected")
	}
	manifest = fmt.Sprintf("[package]\nname = \"demo\"\nversion = \"1.0.0\"\nplatform = %q\narchitecture = %q\n", platform.GOOS, "unsupported-arch")
	if _, err := store.ParsePackageTOML([]byte(manifest)); err == nil {
		t.Fatal("package for an unsupported architecture must be rejected")
	}
}
