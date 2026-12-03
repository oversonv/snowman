package snowman

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanMissingUnreferencedArtifacts(t *testing.T) {
	store := t.TempDir()
	present := "present"
	if err := os.Mkdir(filepath.Join(store, present), 0o755); err != nil {
		t.Fatal(err)
	}
	db := emptyDatabase()
	db.Artifacts["present"] = InstalledPackage{Dir: "present"}
	db.Artifacts["missing-orphan"] = InstalledPackage{Dir: "missing-orphan"}
	db.Artifacts["missing-profile"] = InstalledPackage{Dir: "missing-profile"}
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

func TestCharacterizeNullLegacyDatabaseMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "set", "store.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := loadDatabase(path)
	if err != nil {
		t.Fatalf("current migration behavior rejected null: %v", err)
	}
	if len(db.Packages) != 0 || len(db.Artifacts) != 0 {
		t.Fatalf("null did not become an empty database: %#v", db)
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(stored) == "null\n" {
		t.Fatal("characterized migration did not persist the empty database")
	}
}
