package store

import (
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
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
