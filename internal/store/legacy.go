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

// loadLegacyFlatDatabase converts a pre-schema flat {name: {name, version, dir}}
// database file into the current schema, keeping superseded versions in
// LegacyPackages.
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
			db.LegacyPackages[legacyPackageKey(previous.Name, previous.Version)] = previous
			db.Packages[key] = record
		} else {
			db.LegacyPackages[legacyPackageKey(record.Name, record.Version)] = record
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

// migrateLegacyPackageKeys rewrites legacy "<name>==<version>" keys from
// database schema 4 and earlier to the canonical "<name>#<version>" form.
func migrateLegacyPackageKeys(db *domain.Database) bool {
	if db == nil || len(db.LegacyPackages) == 0 {
		return false
	}
	migrated := false
	for key, pkg := range db.LegacyPackages {
		canonical := legacyPackageKey(pkg.Name, pkg.Version)
		if key == canonical {
			continue
		}
		delete(db.LegacyPackages, key)
		db.LegacyPackages[canonical] = pkg
		migrated = true
	}
	return migrated
}
