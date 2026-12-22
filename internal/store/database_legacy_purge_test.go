package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

// LEG-02 fixtures: legacy retention is purged by promotion to Artifacts on
// load/save, while existing files carrying "legacy_packages" still decode
// under strict (DisallowUnknownFields) loading.

func makeStoreDirs(t *testing.T, dbPath string, dirs ...string) {
	t.Helper()
	storePath := filepath.Join(filepath.Dir(filepath.Dir(dbPath)), "store")
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(storePath, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func savedTopLevelKeys(t *testing.T, dbPath string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	return top
}

func validCurrentPkg() domain.InstalledPackage {
	hash := strings.Repeat("a", 64)
	return domain.InstalledPackage{
		Name: "demo", Version: "2.0.0", Hash: hash,
		ManifestHash: strings.Repeat("b", 64), ChecksumsHash: strings.Repeat("c", 64),
		Dir: PackageDirectory(hash, "demo", "2.0.0"), Source: "spkg",
		Dependencies: []string{}, Files: []string{}, Entrypoints: []string{},
	}
}

// (i) Flat pre-schema DB: loads, newest version active, superseded version
// promoted to Artifacts (not LegacyPackages), saved as current schema, and
// a second load is stable.
func TestLegacyFlatPromotesSupersededToArtifacts(t *testing.T) {
	content := `{"old-one":{"name":"demo","version":"1.0.0","dir":"abc-demo-1.0.0"},"old-two":{"name":"demo","version":"2.0.0","dir":"def-demo-2.0.0"}}`
	path, _ := writeStoreJSON(t, content)
	makeStoreDirs(t, path, "abc-demo-1.0.0", "def-demo-2.0.0")

	db, err := LoadDatabase(path)
	if err != nil {
		t.Fatalf("flat load: %v", err)
	}
	if db.Packages["demo"].Version != "2.0.0" {
		t.Fatalf("active package = %+v, want demo 2.0.0", db.Packages["demo"])
	}
	if len(db.LegacyPackages) != 0 {
		t.Fatalf("legacy map not purged: %+v", db.LegacyPackages)
	}
	old, ok := db.Artifacts["abc-demo-1.0.0"]
	if !ok || old.Version != "1.0.0" || old.Source != "legacy" {
		t.Fatalf("superseded record not promoted to Artifacts: %+v ok=%v", old, ok)
	}
	if _, ok := db.Artifacts["def-demo-2.0.0"]; !ok {
		t.Fatalf("active record missing from Artifacts: %+v", db.Artifacts)
	}
	if _, present := savedTopLevelKeys(t, path)["legacy_packages"]; present {
		t.Fatal("saved flat-converted DB still carries legacy_packages")
	}

	db2, err := LoadDatabase(path)
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if len(db2.Artifacts) != 2 || db2.Packages["demo"].Version != "2.0.0" || len(db2.LegacyPackages) != 0 {
		t.Fatalf("second load not stable: packages=%+v artifacts=%+v legacy=%+v", db2.Packages, db2.Artifacts, db2.LegacyPackages)
	}
}

// writeCurrentWithLegacy builds a current-schema store.json carrying a
// populated legacy_packages section under a non-canonical schema<=4 key
// ("demo==1.0.0"), plus a profile closure referencing the legacy artifact.
func writeCurrentWithLegacy(t *testing.T) string {
	t.Helper()
	db := EmptyDatabase()
	active := validCurrentPkg()
	db.Packages[active.Name] = active
	db.ProfileClosures["default.toml"] = map[string]string{"demo": "abc-old-1.0.0"}
	raw, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	var asMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &asMap); err != nil {
		t.Fatal(err)
	}
	legacyPkg := domain.InstalledPackage{
		Name: "demo", Version: "1.0.0", Hash: "abc", Dir: "abc-old-1.0.0",
		Source: "legacy", Dependencies: []string{}, Files: []string{}, Entrypoints: []string{},
	}
	legacyRaw, err := json.Marshal(map[string]domain.InstalledPackage{"demo==1.0.0": legacyPkg})
	if err != nil {
		t.Fatal(err)
	}
	asMap["legacy_packages"] = legacyRaw
	withLegacy, err := json.Marshal(asMap)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := writeStoreJSON(t, string(withLegacy))
	makeStoreDirs(t, path, "abc-old-1.0.0", active.Dir)
	return path
}

// (ii) Current-schema DB with legacy_packages populated: strict load
// succeeds (tombstone field), the record is promoted to Artifacts and
// visible via PackagesForProfile through its closure, and the re-saved
// file no longer carries legacy_packages.
func TestCurrentSchemaLegacyPackagesPromotedAndPurged(t *testing.T) {
	path := writeCurrentWithLegacy(t)

	db, err := LoadDatabase(path)
	if err != nil {
		t.Fatalf("current-schema load with legacy_packages: %v", err)
	}
	if len(db.LegacyPackages) != 0 {
		t.Fatalf("legacy map not purged on load: %+v", db.LegacyPackages)
	}
	promoted, ok := db.Artifacts["abc-old-1.0.0"]
	if !ok || promoted.Version != "1.0.0" {
		t.Fatalf("legacy record lost instead of promoted: %+v ok=%v", promoted, ok)
	}
	profilePkgs := PackagesForProfile(db, "default.toml")
	if got, ok := profilePkgs["demo"]; !ok || got.Version != "1.0.0" {
		t.Fatalf("PackagesForProfile cannot see promoted record: %+v", profilePkgs)
	}
	// Phase 3: loads never write, so the legacy key survives on disk
	// until the next commit/save purges it.
	if _, present := savedTopLevelKeys(t, path)["legacy_packages"]; !present {
		t.Fatal("load must not rewrite store.json (legacy key should remain until next save)")
	}
	if err := SaveDatabase(path, db); err != nil {
		t.Fatalf("save after load: %v", err)
	}
	if _, present := savedTopLevelKeys(t, path)["legacy_packages"]; present {
		t.Fatal("re-saved DB still carries legacy_packages")
	}

	// Reloaded file is stable and the record is still not lost.
	db2, err := LoadDatabase(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := db2.Artifacts["abc-old-1.0.0"]; !ok || len(db2.LegacyPackages) != 0 {
		t.Fatalf("reload lost promoted record: artifacts=%+v legacy=%+v", db2.Artifacts, db2.LegacyPackages)
	}
}

// Read-only load promotes in memory but must not rewrite the file.
func TestCurrentSchemaLegacyPackagesReadOnlyDoesNotRewrite(t *testing.T) {
	path := writeCurrentWithLegacy(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := LoadDatabaseWithOptions(path, true)
	if err != nil {
		t.Fatalf("read-only load: %v", err)
	}
	if _, ok := db.Artifacts["abc-old-1.0.0"]; !ok {
		t.Fatalf("read-only load did not promote in memory: %+v", db.Artifacts)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("read-only load rewrote the database file")
	}
}

// SaveDatabase defensively purges even a hand-constructed legacy map.
func TestSaveDatabasePurgesLegacyPackages(t *testing.T) {
	db := EmptyDatabase()
	active := validCurrentPkg()
	db.Packages[active.Name] = active
	db.LegacyPackages["demo#1.0.0"] = domain.InstalledPackage{
		Name: "demo", Version: "1.0.0", Hash: "abc", Dir: "abc-old-1.0.0",
		Source: "legacy", Dependencies: []string{}, Files: []string{}, Entrypoints: []string{},
	}
	path, _ := writeStoreJSON(t, "{}")
	if err := SaveDatabase(path, db); err != nil {
		t.Fatal(err)
	}
	if _, present := savedTopLevelKeys(t, path)["legacy_packages"]; present {
		t.Fatal("SaveDatabase persisted populated legacy_packages")
	}
	loaded, err := LoadDatabaseWithOptions(path, true)
	if err != nil {
		t.Fatalf("reload after purge-save: %v", err)
	}
	if _, ok := loaded.Artifacts["abc-old-1.0.0"]; !ok {
		t.Fatalf("record lost by purge-save: %+v", loaded.Artifacts)
	}
}

// (iii) Current-schema DB without the legacy key loads unchanged; an
// explicitly empty legacy_packages section also loads (tombstone decode).
func TestCurrentSchemaWithoutLegacyKeyUnchanged(t *testing.T) {
	db := EmptyDatabase()
	active := validCurrentPkg()
	db.Packages[active.Name] = active
	raw, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := writeStoreJSON(t, string(raw))
	makeStoreDirs(t, path, active.Dir)

	loaded, err := LoadDatabaseWithOptions(path, true)
	if err != nil {
		t.Fatalf("load without legacy key: %v", err)
	}
	if len(loaded.Packages) != 1 || loaded.Packages["demo"].Version != "2.0.0" || len(loaded.LegacyPackages) != 0 {
		t.Fatalf("unexpected db without legacy key: %+v", loaded)
	}

	emptyLegacy := strings.Replace(string(raw), `"schema_version":5`, `"schema_version":5,"legacy_packages":{}`, 1)
	if emptyLegacy == string(raw) {
		t.Fatal("fixture construction failed: schema_version anchor missing")
	}
	path2, _ := writeStoreJSON(t, emptyLegacy)
	makeStoreDirs(t, path2, active.Dir)
	loaded2, err := LoadDatabaseWithOptions(path2, true)
	if err != nil {
		t.Fatalf("load with empty legacy_packages: %v", err)
	}
	if len(loaded2.Packages) != 1 || len(loaded2.LegacyPackages) != 0 {
		t.Fatalf("unexpected db with empty legacy_packages: %+v", loaded2)
	}
}

// writeCurrentWithLegacyMap builds a current-schema store.json with the
// active demo 2.0.0 package (unless withActive is false) and an injected
// legacy_packages section holding exactly the given records.
func writeCurrentWithLegacyMap(t *testing.T, legacy map[string]domain.InstalledPackage, withActive bool) string {
	t.Helper()
	db := EmptyDatabase()
	if withActive {
		active := validCurrentPkg()
		db.Packages[active.Name] = active
	}
	raw, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	var asMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &asMap); err != nil {
		t.Fatal(err)
	}
	legacyRaw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	asMap["legacy_packages"] = legacyRaw
	withLegacy, err := json.Marshal(asMap)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := writeStoreJSON(t, string(withLegacy))
	return path
}

func assertInvalidDatabase(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected invalid_database error, got nil")
	}
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "invalid_database" {
		t.Fatalf("expected invalid_database error, got %T: %v", err, err)
	}
}

func assertFileUnchanged(t *testing.T, path string, before []byte) {
	t.Helper()
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("store.json modified by failed operation:\nbefore: %s\nafter:  %s", before, after)
	}
}

// Police LEG-02 follow-up (a): a legacy record with an empty Dir must fail
// loudly on load (readOnly and writable, restoring the pre-fix legacy
// sweep) and on save, never be silently dropped by promotion+clear.
func TestLegacyEmptyDirFailsLoudlyAndPreservesFile(t *testing.T) {
	legacy := map[string]domain.InstalledPackage{
		"demo#1.0.0": {Name: "demo", Version: "1.0.0", Dir: "", Source: "legacy",
			Dependencies: []string{}, Files: []string{}, Entrypoints: []string{}},
	}
	path := writeCurrentWithLegacyMap(t, legacy, true)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDatabaseWithOptions(path, true); err == nil {
		t.Fatal("read-only load silently accepted empty-Dir legacy record")
	} else {
		assertInvalidDatabase(t, err)
	}
	assertFileUnchanged(t, path, before)
	if _, err := LoadDatabase(path); err == nil {
		t.Fatal("writable load silently dropped empty-Dir legacy record")
	} else {
		assertInvalidDatabase(t, err)
	}
	assertFileUnchanged(t, path, before)

	// Save path: promotion must refuse before writing anything.
	db := EmptyDatabase()
	active := validCurrentPkg()
	db.Packages[active.Name] = active
	db.LegacyPackages = legacy
	savePath, _ := writeStoreJSON(t, "sentinel")
	if err := SaveDatabase(savePath, db); err == nil {
		t.Fatal("SaveDatabase silently dropped empty-Dir legacy record")
	} else {
		assertInvalidDatabase(t, err)
	}
	assertFileUnchanged(t, savePath, []byte("sentinel"))
	if len(db.LegacyPackages) != 1 {
		t.Fatalf("failed save destroyed caller legacy records: %+v", db.LegacyPackages)
	}
}

// Police LEG-02 follow-up (b): a legacy record whose Dir collides with a
// DIFFERING existing Artifacts/Packages record (or a differing same-batch
// promotion) must fail loudly — no overwrite, no silent keep-first.
func TestLegacyDifferingCollisionFailsLoudlyAndPreservesFile(t *testing.T) {
	active := validCurrentPkg()
	differing := active
	differing.Version = "1.0.0" // same Dir as active, different record
	path := writeCurrentWithLegacyMap(t, map[string]domain.InstalledPackage{
		"demo#1.0.0": differing,
	}, true)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDatabaseWithOptions(path, true); err == nil {
		t.Fatal("read-only load silently dropped differing-collision legacy record")
	} else {
		assertInvalidDatabase(t, err)
	}
	assertFileUnchanged(t, path, before)
	if _, err := LoadDatabase(path); err == nil {
		t.Fatal("writable load silently dropped differing-collision legacy record")
	} else {
		assertInvalidDatabase(t, err)
	}
	assertFileUnchanged(t, path, before)

	// Within-batch collision: two legacy records, same Dir, differing.
	batch := map[string]domain.InstalledPackage{
		"demo#1.0.0": differing,
		"demo#1.0.1": {Name: "demo", Version: "1.0.1", Hash: "abc", Dir: differing.Dir, Source: "legacy",
			Dependencies: []string{}, Files: []string{}, Entrypoints: []string{}},
	}
	batchPath := writeCurrentWithLegacyMap(t, batch, false)
	if _, err := LoadDatabaseWithOptions(batchPath, true); err == nil {
		t.Fatal("load silently dropped within-batch differing-collision legacy record")
	} else {
		assertInvalidDatabase(t, err)
	}

	// Save path: differing collision vs Artifacts must refuse pre-write.
	db := EmptyDatabase()
	db.Packages[active.Name] = active
	db.Artifacts[active.Dir] = active
	db.LegacyPackages = map[string]domain.InstalledPackage{"demo#1.0.0": differing}
	savePath, _ := writeStoreJSON(t, "sentinel")
	if err := SaveDatabase(savePath, db); err == nil {
		t.Fatal("SaveDatabase silently dropped differing-collision legacy record")
	} else {
		assertInvalidDatabase(t, err)
	}
	assertFileUnchanged(t, savePath, []byte("sentinel"))
	if len(db.LegacyPackages) != 1 {
		t.Fatalf("failed save destroyed caller legacy records: %+v", db.LegacyPackages)
	}
}

// Identical collision (reflect.DeepEqual full record) dedupes benignly:
// the legacy entry is the same record as the active package under the
// same Dir, so promotion is a no-op for Artifacts and load/save succeed.
func TestLegacyIdenticalCollisionDedupes(t *testing.T) {
	active := validCurrentPkg()
	path := writeCurrentWithLegacyMap(t, map[string]domain.InstalledPackage{
		"demo#2.0.0": active,
	}, true)
	makeStoreDirs(t, path, active.Dir)
	db, err := LoadDatabase(path)
	if err != nil {
		t.Fatalf("identical-collision load rejected: %v", err)
	}
	if len(db.LegacyPackages) != 0 {
		t.Fatalf("legacy map not purged: %+v", db.LegacyPackages)
	}
	if got, ok := db.Artifacts[active.Dir]; !ok || got.Version != "2.0.0" {
		t.Fatalf("identical record lost: %+v ok=%v", got, ok)
	}
	// Phase 3: load does not write; the purge lands at the next save.
	if _, present := savedTopLevelKeys(t, path)["legacy_packages"]; !present {
		t.Fatal("load must not rewrite store.json (legacy key should remain until next save)")
	}
	if err := SaveDatabase(path, db); err != nil {
		t.Fatalf("save after load: %v", err)
	}
	if _, present := savedTopLevelKeys(t, path)["legacy_packages"]; present {
		t.Fatal("re-saved DB still carries legacy_packages")
	}
}
