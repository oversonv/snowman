package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

func writeStoreJSON(t *testing.T, content string) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "set", "store.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, content
}

func TestLoadDatabaseRejectsNewerSchemaEmpty(t *testing.T) {
	content := fmt.Sprintf(`{"schema_version":%d}`, SchemaVersion+1)
	path, _ := writeStoreJSON(t, content)
	_, err := LoadDatabase(path)
	if err == nil {
		t.Fatalf("expected newer-schema empty database to be rejected, got no error")
	}
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "invalid_database" {
		t.Fatalf("expected invalid_database error, got %T: %v", err, err)
	}
	if !strings.Contains(appErr.Error(), "newer than supported") {
		t.Fatalf("expected too-new schema message, got %q", appErr.Error())
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != content {
		t.Fatalf("newer-schema database was modified: %q", after)
	}
}

func TestLoadDatabaseRejectsNewerSchemaWithPackages(t *testing.T) {
	content := fmt.Sprintf(`{"schema_version":%d,"packages":{}}`, SchemaVersion+1)
	path, _ := writeStoreJSON(t, content)
	if _, err := LoadDatabase(path); err == nil {
		t.Fatal("expected newer-schema database to be rejected")
	}
}

func TestLoadDatabaseRejectsUnknownTopLevelField(t *testing.T) {
	hash := strings.Repeat("a", 64)
	pkg := domain.InstalledPackage{
		Name: "demo", Version: "1.0", Hash: hash,
		ManifestHash: strings.Repeat("b", 64), ChecksumsHash: strings.Repeat("c", 64),
		Dir: PackageDirectory(hash, "demo", "1.0"), Source: "spkg",
		Dependencies: []string{}, Files: []string{}, Entrypoints: []string{},
	}
	db := EmptyDatabase()
	db.Packages["demo"] = pkg
	raw, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	var asMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &asMap); err != nil {
		t.Fatal(err)
	}
	asMap["future_field"] = json.RawMessage("123")
	withUnknown, err := json.Marshal(asMap)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := writeStoreJSON(t, string(withUnknown))
	_, err = LoadDatabase(path)
	if err == nil {
		t.Fatal("expected unknown top-level field to be rejected on load")
	}
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "invalid_database" {
		t.Fatalf("expected invalid_database error, got %T: %v", err, err)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(after), "future_field") {
		t.Fatalf("rejected database was modified/lost unknown field: %q", after)
	}
}

func TestLoadDatabaseEmptyCurrentSchema(t *testing.T) {
	content := fmt.Sprintf(`{"schema_version":%d}`, SchemaVersion)
	path, _ := writeStoreJSON(t, content)
	db, err := LoadDatabaseWithOptions(path, true)
	if err != nil {
		t.Fatalf("empty current-schema database: %v", err)
	}
	if db.SchemaVersion != SchemaVersion || len(db.Packages) != 0 {
		t.Fatalf("unexpected empty db: %+v", db)
	}
}

func TestLoadDatabaseLegacyFlatStillLoads(t *testing.T) {
	content := `{"demo":{"name":"demo","version":"1.0","dir":"abc123-demo-1.0"}}`
	path, _ := writeStoreJSON(t, content)
	db, err := LoadDatabaseWithOptions(path, true)
	if err != nil {
		t.Fatalf("legacy flat database: %v", err)
	}
	if db.SchemaVersion != SchemaVersion {
		t.Fatalf("legacy db schema = %d, want %d", db.SchemaVersion, SchemaVersion)
	}
	if _, ok := db.Packages["demo"]; !ok {
		t.Fatalf("legacy package not loaded: %+v", db.Packages)
	}
}

func TestLoadDatabaseSchemaZeroCurrentStillLoads(t *testing.T) {
	content := `{"schema_version":0,"packages":{}}`
	path, _ := writeStoreJSON(t, content)
	db, err := LoadDatabaseWithOptions(path, true)
	if err != nil {
		t.Fatalf("schema 0 current database: %v", err)
	}
	if db.SchemaVersion != SchemaVersion {
		t.Fatalf("schema = %d, want %d", db.SchemaVersion, SchemaVersion)
	}
}
