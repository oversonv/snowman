package store

import (
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/profilefiles"
	"os"
	"path/filepath"
	"testing"
)

func TestCleanMissingUnreferencedArtifacts(t *testing.T) {
	store := t.TempDir()
	if err := os.Mkdir(filepath.Join(filepath.Dir(store), "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	present := "present"
	if err := os.Mkdir(filepath.Join(store, present), 0o755); err != nil {
		t.Fatal(err)
	}
	db := EmptyDatabase()
	db.Artifacts["present"] = domain.InstalledPackage{Dir: "present"}
	db.Artifacts["missing-orphan"] = domain.InstalledPackage{Dir: "missing-orphan"}
	db.Artifacts["missing-profile"] = domain.InstalledPackage{Dir: "missing-profile"}
	db.ProfileClosures["default.toml"] = map[string]string{"demo": "missing-profile"}

	if !cleanMissingUnreferencedArtifacts(store, &db) {
		t.Fatal("expected stale artifact records to be cleaned")
	}
	if _, exists := db.Artifacts["missing-orphan"]; exists {
		t.Fatal("missing unreferenced artifact record was retained")
	}
	if _, exists := db.Artifacts["missing-profile"]; !exists {
		t.Fatal("profile-referenced artifact record was removed before repair")
	}
	if _, exists := db.Artifacts["present"]; !exists {
		t.Fatal("existing Store artifact was removed despite having no profile reference")
	}
}

// TestCleanMissingUnreferencedArtifactsHonoursGenerations exercises the
// single-pass referenced set: an artifact missing from disk but retained by
// a (non-current) generation must survive cleanup, while a missing orphan
// is removed and an existing unreferenced artifact is retained.
func TestCleanMissingUnreferencedArtifactsHonoursGenerations(t *testing.T) {
	root := t.TempDir()
	storePath := filepath.Join(root, "store")
	profilesDir := filepath.Join(root, "profiles")
	if err := os.MkdirAll(storePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(profilesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, "default.toml"), []byte("# profile\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(storePath, "present"), 0o755); err != nil {
		t.Fatal(err)
	}

	generation, err := profilefiles.NewGeneration([]string{"demo"}, map[string]string{"demo": "hist-art"}, map[string]string{}, "default.toml")
	if err != nil {
		t.Fatalf("NewGeneration: %v", err)
	}
	manifestPath, err := profilefiles.ManifestPath(profilesDir, "default.toml", generation.ID)
	if err != nil {
		t.Fatalf("ManifestPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	pointerPath, err := profilefiles.PointerPath(profilesDir, "default.toml")
	if err != nil {
		t.Fatalf("PointerPath: %v", err)
	}
	if err := os.WriteFile(pointerPath, []byte(generation.ID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	db := EmptyDatabase()
	db.Artifacts["hist-art"] = domain.InstalledPackage{Dir: "hist-art"}
	db.Artifacts["orphan"] = domain.InstalledPackage{Dir: "orphan"}
	db.Artifacts["present"] = domain.InstalledPackage{Dir: "present"}

	if !cleanMissingUnreferencedArtifacts(storePath, &db) {
		t.Fatal("expected orphan cleanup")
	}
	if _, exists := db.Artifacts["hist-art"]; !exists {
		t.Fatal("generation-referenced missing artifact was removed")
	}
	if _, exists := db.Artifacts["orphan"]; exists {
		t.Fatal("missing orphan was retained")
	}
	if _, exists := db.Artifacts["present"]; !exists {
		t.Fatal("existing artifact was removed")
	}
}

func TestRejectNullLegacyDatabaseWithoutOverwriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "set", "store.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDatabase(path); err == nil {
		t.Fatal("expected JSON null legacy database to be rejected")
	} else {
		appErr, ok := apperrors.As(err)
		if !ok || appErr.Code != "invalid_database" {
			t.Fatalf("expected invalid_database error, got %T: %v", err, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("invalid database was modified: before %q, after %q", before, after)
	}
}
