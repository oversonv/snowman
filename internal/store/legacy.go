package store

import (
	"encoding/json"
	"fmt"
	"reflect"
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
			if err := promoteLegacyRecord(&db, previous); err != nil {
				return domain.Database{}, err
			}
			db.Packages[key] = record
		} else if err := promoteLegacyRecord(&db, record); err != nil {
			return domain.Database{}, err
		}
	}
	// Mirror the current-schema load's Packages->Artifacts copy (the
	// removed save used to perform it as a side effect).
	for _, pkg := range db.Packages {
		if pkg.Dir != "" {
			db.Artifacts[pkg.Dir] = pkg
		}
	}
	// Phase 3: loads never write. The converted current-schema view
	// reaches disk at the next commit's journaled DB write; until
	// then the flat file is re-converted identically on every load.
	_ = readOnly
	return db, nil
}

func legacyPackageKey(name, version string) string {
	return versionpkg.FormatPackageVersion(versionpkg.NormalizePackageName(name), version)
}

// checkPromotable validates one legacy record against the Artifacts and
// Packages entries already present in db plus the not-yet-applied batch
// insertions in planned, without mutating anything. "Identical" means
// reflect.DeepEqual on the full InstalledPackage record — the same
// criterion validateDatabase's dedupe uses for a shared Dir — so a
// nil-vs-empty slice difference counts as differing. A differing record
// under an already-used Dir cannot be represented in Artifacts (keyed by
// Dir) and must fail loudly instead of being silently dropped; likewise
// an empty/unsafe Dir restores the pre-LEG-02 legacy-sweep rejection
// (SafeStoreDirectoryName) that promotion would otherwise bypass.
func checkPromotable(db *domain.Database, planned map[string]domain.InstalledPackage, pkg domain.InstalledPackage) error {
	if !SafeStoreDirectoryName(pkg.Dir) {
		return apperrors.New("invalid_database", fmt.Sprintf("legacy package record has an invalid store directory %q", pkg.Dir))
	}
	if existing, ok := planned[pkg.Dir]; ok && !reflect.DeepEqual(existing, pkg) {
		return apperrors.New("invalid_database", fmt.Sprintf("legacy package record conflicts with another promoted record for store directory %q", pkg.Dir))
	}
	if existing, ok := db.Artifacts[pkg.Dir]; ok && !reflect.DeepEqual(existing, pkg) {
		return apperrors.New("invalid_database", fmt.Sprintf("legacy package record conflicts with existing artifact for store directory %q", pkg.Dir))
	}
	for _, active := range db.Packages {
		if active.Dir == pkg.Dir && !reflect.DeepEqual(active, pkg) {
			return apperrors.New("invalid_database", fmt.Sprintf("legacy package record conflicts with active package for store directory %q", pkg.Dir))
		}
	}
	return nil
}

// promoteLegacyRecord moves one legacy record into Artifacts keyed by its
// Dir, after checkPromotable passes against the live maps. An identical
// record already present under the Dir dedupes silently (see
// checkPromotable); anything else conflicting is an error, never a
// silent keep-first drop.
func promoteLegacyRecord(db *domain.Database, pkg domain.InstalledPackage) error {
	if db.Artifacts == nil {
		db.Artifacts = map[string]domain.InstalledPackage{}
	}
	if err := checkPromotable(db, nil, pkg); err != nil {
		return err
	}
	if _, exists := db.Artifacts[pkg.Dir]; !exists {
		db.Artifacts[pkg.Dir] = pkg
	}
	return nil
}

// promoteLegacyPackages sunsets LegacyPackages data (LEG-02): every legacy
// record is promoted into Artifacts and the legacy map is cleared, so a
// subsequent save no longer persists legacy_packages. It replaces the old
// migrateLegacyPackageKeys, which only canonicalized "<name>==<version>"
// keys (schema 4 and earlier) and retained the records indefinitely;
// promotion uses the record fields, so non-canonical legacy keys are
// handled without needing the rewrite. Returns true when the map held any
// records (the on-disk file needs a re-save to purge the key); see the
// no-silent-drop contract below for the error case.
//
// Compatibility: the struct field remains so strict decoding (INT-08)
// still accepts existing store.json files containing "legacy_packages"
// (empty or populated). New saves omit the key (omitempty on an empty
// map), and a downgrade to a pre-fix binary reads such a file fine: the
// promoted records are ordinary Artifacts entries that predate this fix.
//
// No silent drop (police LEG-02 follow-up): promotion is two-phase.
// Phase 1 runs checkPromotable for every legacy record against the live
// Artifacts/Packages maps and the planned batch; any empty/unsafe Dir or
// differing same-Dir collision returns an invalid_database error with db
// completely unmodified (map not cleared, no partial inserts). Only when
// every record checks out does phase 2 insert into Artifacts and clear
// the legacy map. Both callers (load, save) propagate the error, so load
// and save FAIL rather than discarding records — on load this runs before
// validateDatabase and regardless of readOnly, restoring the pre-fix
// legacy sweep's loud rejection on every path.
func promoteLegacyPackages(db *domain.Database) (bool, error) {
	if db == nil || len(db.LegacyPackages) == 0 {
		return false, nil
	}
	keys := make([]string, 0, len(db.LegacyPackages))
	for key := range db.LegacyPackages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	planned := make(map[string]domain.InstalledPackage, len(keys))
	for _, key := range keys {
		pkg := db.LegacyPackages[key]
		if err := checkPromotable(db, planned, pkg); err != nil {
			return false, err
		}
		planned[pkg.Dir] = pkg
	}
	if db.Artifacts == nil {
		db.Artifacts = map[string]domain.InstalledPackage{}
	}
	for dir, pkg := range planned {
		if _, exists := db.Artifacts[dir]; !exists {
			db.Artifacts[dir] = pkg
		}
	}
	db.LegacyPackages = map[string]domain.InstalledPackage{}
	return true, nil
}
