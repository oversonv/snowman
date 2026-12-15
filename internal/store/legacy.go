package store

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	versionpkg "github.com/oversonv/snowman/internal/version"
)

// Legacy database formats, isolated here so the current-schema load path
// in database.go does not carry them. Removal only at a major version.
//
// LEG-02 sunset: LegacyPackages is a decode tombstone only. Records are
// promoted into Artifacts on load (and defensively on save) and the legacy
// map is cleared, so it is never persisted populated again. The flat
// loader is kept as a one-time promote-on-load: a flat DB can only survive
// if no current-schema snowman has run since the format was retired, and
// that cohort cannot be proven empty, so conversion stays (cheap, already
// validated) while its retention behavior is purged at conversion time.

// loadLegacyFlatDatabase converts a pre-schema flat {name: {name, version, dir}}
// database file into the current schema. The newest version per package
// becomes the active Packages record; superseded versions are promoted
// straight into Artifacts (LEG-02: formerly parked in LegacyPackages
// indefinitely, now ordinary retained artifacts).
func loadLegacyFlatDatabase(path string, raw []byte, readOnly bool) (domain.Database, error) {
	var legacy map[string]struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Dir     string `json:"dir"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return domain.Database{}, apperrors.New("invalid_json", err.Error())
	}
	db := EmptyDatabase()
	legacyRecords := make([]domain.InstalledPackage, 0, len(legacy))
	for _, old := range legacy {
		if old.Name == "" || !versionpkg.IsValid(old.Version) || !SafeStoreDirectoryName(old.Dir) || !versionpkg.IsValidPackageName(old.Name) {
			return domain.Database{}, apperrors.New("invalid_database", "legacy package record is incomplete or invalid")
		}
		hash := strings.SplitN(old.Dir, "-", 2)[0]
		legacyRecords = append(legacyRecords, domain.InstalledPackage{Name: old.Name, Version: old.Version, Hash: hash, Dir: old.Dir, Source: "legacy", Dependencies: []string{}, Files: []string{}, Entrypoints: []string{}})
	}
	sort.Slice(legacyRecords, func(i, j int) bool {
		return legacyPackageKey(legacyRecords[i].Name, legacyRecords[i].Version) < legacyPackageKey(legacyRecords[j].Name, legacyRecords[j].Version)
	})
	for _, record := range legacyRecords {
		key := versionpkg.NormalizePackageName(record.Name)
		previous, exists := db.Packages[key]
		if !exists {
			db.Packages[key] = record
			continue
		}
		cmp, _ := versionpkg.Compare(record.Version, previous.Version)
		if cmp > 0 {
			promoteLegacyRecord(&db, previous)
			db.Packages[key] = record
		} else {
			promoteLegacyRecord(&db, record)
		}
	}
	if !readOnly {
		if err := SaveDatabase(path, db); err != nil {
			return domain.Database{}, err
		}
	}
	return db, nil
}

func legacyPackageKey(name, version string) string {
	return versionpkg.FormatPackageVersion(versionpkg.NormalizePackageName(name), version)
}

// promoteLegacyRecord moves one legacy record into Artifacts keyed by its
// Dir. An existing Artifacts entry for the same Dir wins: Dir is the
// artifact identity, and Load/Save already treat Artifacts as keyed by Dir
// (two different records cannot be represented under one Dir).
func promoteLegacyRecord(db *domain.Database, pkg domain.InstalledPackage) {
	if pkg.Dir == "" || db.Artifacts == nil {
		return
	}
	if _, exists := db.Artifacts[pkg.Dir]; !exists {
		db.Artifacts[pkg.Dir] = pkg
	}
}

// promoteLegacyPackages sunsets LegacyPackages data (LEG-02): every legacy
// record is promoted into Artifacts and the legacy map is cleared, so a
// subsequent save no longer persists legacy_packages. It replaces the old
// migrateLegacyPackageKeys, which only canonicalized "<name>==<version>"
// keys (schema 4 and earlier) and retained the records indefinitely;
// promotion uses the record fields, so non-canonical legacy keys are
// handled without needing the rewrite. Returns true when the map held any
// records (the on-disk file needs a re-save to purge the key).
//
// Compatibility: the struct field remains so strict decoding (INT-08)
// still accepts existing store.json files containing "legacy_packages"
// (empty or populated). New saves omit the key (omitempty on an empty
// map), and a downgrade to a pre-fix binary reads such a file fine: the
// promoted records are ordinary Artifacts entries that predate this fix.
// Invalid promoted records still fail validateDatabase's artifact sweep
// loudly rather than being silently dropped.
func promoteLegacyPackages(db *domain.Database) bool {
	if db == nil || len(db.LegacyPackages) == 0 {
		return false
	}
	keys := make([]string, 0, len(db.LegacyPackages))
	for key := range db.LegacyPackages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if db.Artifacts == nil {
		db.Artifacts = map[string]domain.InstalledPackage{}
	}
	for _, key := range keys {
		promoteLegacyRecord(db, db.LegacyPackages[key])
	}
	db.LegacyPackages = map[string]domain.InstalledPackage{}
	return true
}
