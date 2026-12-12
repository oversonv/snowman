package snowman

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
)

const databaseSchemaVersion = 5

type (
	InstalledPackage = domain.InstalledPackage
	Database         = domain.Database
)

func emptyDatabase() Database {
	return Database{
		SchemaVersion: databaseSchemaVersion, Packages: map[string]InstalledPackage{},
		LegacyPackages: map[string]InstalledPackage{}, Artifacts: map[string]InstalledPackage{},
		ProfileClosures: map[string]map[string]string{}, ProfileFrozen: map[string]map[string]string{},
	}
}

func loadDatabase(path string) (Database, error) {
	return loadDatabaseWithOptions(path, false)
}

// loadDatabaseWithOptions validates database state without repairing or
// migrating files when readOnly is true. Read-only CLI commands must not
// mutate package metadata as a side effect of inspecting it.
func loadDatabaseWithOptions(path string, readOnly bool) (Database, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return emptyDatabase(), nil
	}
	if err != nil {
		return Database{}, appError("io_error", err.Error())
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return Database{}, appError("invalid_database", "legacy database must be a JSON object")
	}
	var db Database
	if err := json.Unmarshal(raw, &db); err == nil && (db.Packages != nil || db.Artifacts != nil || db.ProfileClosures != nil) {
		if db.SchemaVersion > databaseSchemaVersion {
			return Database{}, appError("invalid_database", fmt.Sprintf("database schema %d is newer than supported schema %d", db.SchemaVersion, databaseSchemaVersion))
		}
		if db.SchemaVersion == 0 {
			db.SchemaVersion = databaseSchemaVersion
		}
		if db.LegacyPackages == nil {
			db.LegacyPackages = map[string]InstalledPackage{}
		}
		if db.Packages == nil {
			db.Packages = map[string]InstalledPackage{}
		}
		if db.Artifacts == nil {
			db.Artifacts = map[string]InstalledPackage{}
		}
		if db.ProfileClosures == nil {
			db.ProfileClosures = map[string]map[string]string{}
		}
		if db.ProfileFrozen == nil {
			db.ProfileFrozen = map[string]map[string]string{}
		}
		for _, pkg := range db.Packages {
			if pkg.Dir != "" {
				db.Artifacts[pkg.Dir] = pkg
			}
		}
		migratedLegacyKeys := migrateLegacyPackageKeys(&db)
		storePath := filepath.Join(filepath.Dir(filepath.Dir(path)), "store")
		if err := validateDatabase(db, storePath); err != nil {
			return Database{}, appError("invalid_database", err.Error())
		}
		changed := migratedLegacyKeys
		if !readOnly && cleanMissingUnreferencedArtifacts(storePath, &db) {
			changed = true
		}
		if changed && !readOnly {
			if err := saveDatabase(path, db); err != nil {
				return Database{}, err
			}
		}
		return db, nil
	}
	var legacy map[string]struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Dir     string `json:"dir"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return Database{}, appError("invalid_json", err.Error())
	}
	db = emptyDatabase()
	legacyRecords := make([]InstalledPackage, 0, len(legacy))
	for _, old := range legacy {
		if old.Name == "" || !isValidVersion(old.Version) || !safeStoreDirectoryName(old.Dir) || !isValidPackageName(old.Name) {
			return Database{}, appError("invalid_database", "legacy package record is incomplete or invalid")
		}
		hash := strings.SplitN(old.Dir, "-", 2)[0]
		legacyRecords = append(legacyRecords, InstalledPackage{Name: old.Name, Version: old.Version, Hash: hash, Dir: old.Dir, Source: "legacy", Dependencies: []string{}, Files: []string{}, Entrypoints: []string{}})
	}
	sort.Slice(legacyRecords, func(i, j int) bool {
		return legacyPackageKey(legacyRecords[i].Name, legacyRecords[i].Version) < legacyPackageKey(legacyRecords[j].Name, legacyRecords[j].Version)
	})
	for _, record := range legacyRecords {
		key := normalizePackageName(record.Name)
		previous, exists := db.Packages[key]
		if !exists {
			db.Packages[key] = record
			continue
		}
		cmp, _ := compareVersions(record.Version, previous.Version)
		if cmp > 0 {
			db.LegacyPackages[legacyPackageKey(previous.Name, previous.Version)] = previous
			db.Packages[key] = record
		} else {
			db.LegacyPackages[legacyPackageKey(record.Name, record.Version)] = record
		}
	}
	if !readOnly {
		if err := saveDatabase(path, db); err != nil {
			return Database{}, err
		}
	}
	return db, nil
}

func legacyPackageKey(name, version string) string {
	return formatPackageVersion(normalizePackageName(name), version)
}

// migrateLegacyPackageKeys rewrites legacy "<name>==<version>" keys from
// database schema 4 and earlier to the canonical "<name>#<version>" form.
func migrateLegacyPackageKeys(db *Database) bool {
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

// cleanMissingUnreferencedArtifacts removes stale database records only when
// their Store directory is already gone and no profile closure refers to them.
// Existing Store artifacts are retained even when currently unreferenced.
func cleanMissingUnreferencedArtifacts(storePath string, db *Database) bool {
	if db == nil {
		return false
	}
	missing := map[string]bool{}
	root := filepath.Dir(storePath)
	paths := AppPaths{Root: root, Store: storePath, Profiles: filepath.Join(root, "profiles")}
	for id := range db.Artifacts {
		if artifactReferencedByClosure(db.ProfileClosures, id) {
			continue
		}
		if referenced, err := artifactReferencedByGenerations(paths, id); err != nil || referenced {
			continue
		}
		if _, err := os.Lstat(filepath.Join(storePath, id)); os.IsNotExist(err) {
			missing[id] = true
		}
	}
	if len(missing) == 0 {
		return false
	}
	for id := range missing {
		delete(db.Artifacts, id)
	}
	for key, pkg := range db.Packages {
		if missing[pkg.Dir] {
			delete(db.Packages, key)
		}
	}
	for key, pkg := range db.LegacyPackages {
		if missing[pkg.Dir] {
			delete(db.LegacyPackages, key)
		}
	}
	return true
}

func artifactReferencedByClosure(closures map[string]map[string]string, artifactID string) bool {
	for _, closure := range closures {
		for _, referenced := range closure {
			if referenced == artifactID {
				return true
			}
		}
	}
	return false
}

func saveDatabase(path string, db Database) error {
	db.SchemaVersion = databaseSchemaVersion
	if db.Packages == nil {
		db.Packages = map[string]InstalledPackage{}
	}
	if db.LegacyPackages == nil {
		db.LegacyPackages = map[string]InstalledPackage{}
	}
	if db.Artifacts == nil {
		db.Artifacts = map[string]InstalledPackage{}
	}
	if db.ProfileClosures == nil {
		db.ProfileClosures = map[string]map[string]string{}
	}
	if db.ProfileFrozen == nil {
		db.ProfileFrozen = map[string]map[string]string{}
	}
	for _, pkg := range db.Packages {
		if pkg.Dir != "" {
			db.Artifacts[pkg.Dir] = pkg
		}
	}
	if err := atomicWriteJSON(path, db); err != nil {
		return appError("io_error", err.Error())
	}
	return nil
}

func databasePackageKey(name string) string { return normalizePackageName(name) }

func cloneDatabase(db Database) Database {
	clone := Database{
		SchemaVersion: databaseSchemaVersion,
		Packages:      map[string]InstalledPackage{}, LegacyPackages: map[string]InstalledPackage{},
		Artifacts: map[string]InstalledPackage{}, ProfileClosures: map[string]map[string]string{},
		ProfileFrozen: map[string]map[string]string{},
	}
	for key, pkg := range db.Packages {
		clone.Packages[key] = pkg
	}
	for key, pkg := range db.LegacyPackages {
		clone.LegacyPackages[key] = pkg
	}
	for key, pkg := range db.Artifacts {
		clone.Artifacts[key] = pkg
	}
	for profile, closure := range db.ProfileClosures {
		clone.ProfileClosures[profile] = map[string]string{}
		for name, artifactID := range closure {
			clone.ProfileClosures[profile][name] = artifactID
		}
	}
	for profile, frozen := range db.ProfileFrozen {
		clone.ProfileFrozen[profile] = map[string]string{}
		for name, value := range frozen {
			clone.ProfileFrozen[profile][name] = value
		}
	}
	return clone
}

func databaseForProfile(db Database, settings Settings) Database {
	return Database{
		Packages:       packagesForProfile(db, settings.ProfileName),
		LegacyPackages: map[string]InstalledPackage{}, Artifacts: db.Artifacts,
	}
}

func packagesForProfile(db Database, profile string) map[string]InstalledPackage {
	packages := map[string]InstalledPackage{}
	if profile == "" {
		return packages
	}
	closure, hasClosure := db.ProfileClosures[profile]
	if !hasClosure {
		return packages
	}
	for name, artifactID := range closure {
		pkg, exists := db.Artifacts[artifactID]
		if !exists || normalizePackageName(pkg.Name) != normalizePackageName(name) {
			continue
		}
		pkg.Frozen = versionsEqual(db.ProfileFrozen[profile][normalizePackageName(name)], pkg.Version)
		packages[normalizePackageName(name)] = pkg
	}
	return packages
}

func ensureProfileClosure(paths AppPaths, db *Database, settings Settings) error {
	return ensureProfileClosureWithMissingArtifacts(paths, db, settings, false)
}

func ensureProfileClosureWithMissingArtifacts(paths AppPaths, db *Database, settings Settings, allowMissing bool) error {
	if db == nil || settings.ProfileName == "" {
		return appError("invalid_database", "profile identity is missing while validating its package closure")
	}
	if settings.GenerationID != "" {
		generation, err := readProfileGeneration(paths, settings.ProfileName, settings.GenerationID)
		if err != nil {
			return err
		}
		if !sameEnabledSpecs(generation.Enabled, settings.Enabled) {
			return appError("invalid_database", "profile roots do not match the active generation")
		}
		if !sameArtifactReferences(generation.Closure, db.ProfileClosures[settings.ProfileName]) {
			return appError("invalid_database", "profile closure does not match the active generation")
		}
		if !sameArtifactReferences(generation.Frozen, db.ProfileFrozen[settings.ProfileName]) {
			return appError("invalid_database", "profile freeze state does not match the active generation")
		}
	}
	closure, exists := db.ProfileClosures[settings.ProfileName]
	if !exists {
		if len(settings.Enabled) == 0 {
			return nil
		}
		return appError("invalid_database", "profile package closure is missing; run profiles update to rebuild it")
	}

	packages := make(map[string]InstalledPackage, len(closure))
	for name, artifactID := range closure {
		key := normalizePackageName(name)
		pkg, found := db.Artifacts[artifactID]
		if !found || artifactID != pkg.Dir || key == "" || key != normalizePackageName(pkg.Name) {
			return appError("invalid_database", fmt.Sprintf("profile %s has an invalid artifact reference for %s", settings.ProfileName, name))
		}
		if allowMissing {
			_, statErr := os.Lstat(filepath.Join(paths.Store, pkg.Dir))
			if os.IsNotExist(statErr) {
				packages[key] = pkg
				continue
			}
			if statErr != nil {
				return wrapAppError("store_corrupt", "profile "+settings.ProfileName+" artifact "+name, statErr)
			}
		}
		if err := verifyStoredPackage(paths, pkg); err != nil {
			if !allowMissing {
				return wrapAppError("store_corrupt", "profile "+settings.ProfileName+" artifact "+name, err)
			}
			// Package installation can repair an existing but corrupted artifact.
			// Keep its metadata in the plan so the resolver can fetch and replace it.
		}
		packages[key] = pkg
	}

	for _, spec := range settings.Enabled {
		name, version, err := parseStoredPackageVersion(spec)
		if err != nil {
			return wrapAppError("invalid_config", "invalid enabled package in profile "+settings.ProfileName, err)
		}
		pkg, found := packages[normalizePackageName(name)]
		if !found || !versionsEqual(pkg.Version, version) {
			return appError("invalid_database", "profile closure does not contain enabled root "+spec)
		}
	}
	for name, version := range db.ProfileFrozen[settings.ProfileName] {
		pkg, found := packages[normalizePackageName(name)]
		if !found || !versionsEqual(pkg.Version, version) {
			return appError("invalid_database", "profile freeze state references an absent or different package: "+name)
		}
	}

	reachable := make(map[string]bool, len(packages))
	visiting := make(map[string]bool, len(packages))
	var visit func(string) error
	visit = func(key string) error {
		if reachable[key] {
			return nil
		}
		if visiting[key] {
			return appError("dependency_cycle", key)
		}
		pkg, found := packages[key]
		if !found {
			return appError("invalid_database", "profile dependency is absent from its closure: "+key)
		}
		visiting[key] = true
		for _, dependency := range pkg.Dependencies {
			alternatives, err := parseDependencyGroup(dependency)
			if err != nil {
				return wrapAppError("invalid_database", "invalid dependency in stored package "+pkg.Name, err)
			}
			satisfied := false
			var selectedKey string
			for _, alternative := range alternatives {
				name, constraint := alternative[0], alternative[1]
				if candidate, ok := packages[normalizePackageName(name)]; ok {
					if matches, versionErr := versionSatisfies(candidate.Version, constraint); versionErr == nil && matches {
						satisfied, selectedKey = true, normalizePackageName(name)
						break
					}
				}
				if version, ok := systemPackageVersion(name); ok {
					if matches, versionErr := versionSatisfies(version, constraint); versionErr == nil && matches {
						satisfied = true
						break
					}
				}
			}
			if !satisfied {
				return appError("invalid_database", fmt.Sprintf("profile closure does not satisfy %s required by %s", dependency, pkg.Name))
			}
			if selectedKey != "" {
				if err := visit(selectedKey); err != nil {
					return err
				}
			}
		}
		delete(visiting, key)
		reachable[key] = true
		return nil
	}
	for _, spec := range settings.Enabled {
		name, _, _ := parseStoredPackageVersion(spec)
		if err := visit(normalizePackageName(name)); err != nil {
			return err
		}
	}
	if len(reachable) != len(packages) {
		return appError("invalid_database", "profile closure contains artifacts that are not reachable from enabled roots")
	}
	return nil
}

func sameArtifactReferences(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for name, id := range a {
		if b[name] != id {
			return false
		}
	}
	return true
}

func setProfileClosure(db *Database, profile string, packages map[string]InstalledPackage) {
	if db.Artifacts == nil {
		db.Artifacts = map[string]InstalledPackage{}
	}
	if db.ProfileClosures == nil {
		db.ProfileClosures = map[string]map[string]string{}
	}
	if db.ProfileFrozen == nil {
		db.ProfileFrozen = map[string]map[string]string{}
	}
	closure := make(map[string]string, len(packages))
	for name, pkg := range packages {
		key := normalizePackageName(name)
		artifactID := pkg.Dir
		closure[key] = artifactID
		db.Artifacts[artifactID] = pkg
	}
	db.ProfileClosures[profile] = closure
	if frozen, exists := db.ProfileFrozen[profile]; exists {
		for name, frozenVersion := range frozen {
			pkg, selected := packages[name]
			if !selected || !versionsEqual(pkg.Version, frozenVersion) {
				delete(frozen, name)
			}
		}
	}
}

func isSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func canonicalStoredSpec(spec string) string {
	name, version, err := parseStoredPackageVersion(spec)
	if err != nil {
		return spec
	}
	return formatPackageVersion(name, version)
}

func sameEnabledSpecs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if canonicalStoredSpec(a[i]) != canonicalStoredSpec(b[i]) {
			return false
		}
	}
	return true
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func safeStoreDirectoryName(name string) bool {
	return name != "" && name != "." && name != ".." && !filepath.IsAbs(name) && filepath.Base(name) == name && !strings.Contains(name, "\\")
}
func listInstalled(db Database) []string {
	keys := make([]string, 0, len(db.Packages))
	for key := range db.Packages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		p := db.Packages[key]
		suffix := ""
		if p.Frozen {
			suffix = " [frozen]"
		}
		lines = append(lines, formatPackageVersion(p.Name, p.Version)+suffix)
	}
	legacyKeys := make([]string, 0, len(db.LegacyPackages))
	for key := range db.LegacyPackages {
		legacyKeys = append(legacyKeys, key)
	}
	sort.Strings(legacyKeys)
	for _, key := range legacyKeys {
		p := db.LegacyPackages[key]
		lines = append(lines, formatPackageVersion(p.Name, p.Version)+" [legacy]")
	}
	return lines
}
func frozenPackages(db Database) []string {
	keys := make([]string, 0)
	for key, p := range db.Packages {
		if p.Frozen {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		p := db.Packages[key]
		lines = append(lines, formatPackageVersion(p.Name, p.Version))
	}
	return lines
}

func validateDatabase(db Database, storePath string) error {
	validateRecord := func(key string, p InstalledPackage, legacy bool) error {
		if !isValidPackageName(p.Name) || databasePackageKey(p.Name) == "" || !isValidVersion(p.Version) || !safeStoreDirectoryName(p.Dir) {
			return fmt.Errorf("invalid package database record %q", key)
		}
		if !legacy && databasePackageKey(p.Name) != key {
			return fmt.Errorf("package database key does not match package name: %q", key)
		}
		if legacy && key != legacyPackageKey(p.Name, p.Version) {
			return fmt.Errorf("invalid legacy package database key: %q", key)
		}
		if !legacy && p.Source != "legacy" {
			if !isSHA256(p.Hash) || p.Dir != packageDirectory(p.Hash, p.Name, p.Version) || !isSHA256(p.ManifestHash) || !isSHA256(p.ChecksumsHash) {
				return fmt.Errorf("invalid package build identity in database: %q", key)
			}
		}
		for _, file := range p.Files {
			if !safeArchivePath(file) {
				return fmt.Errorf("invalid package file path in database: %q", file)
			}
		}
		for _, entry := range p.Entrypoints {
			if !safeArchivePath(entry) || !strings.HasPrefix(entry, "payload/bin/") {
				return fmt.Errorf("invalid package entrypoint in database: %q", entry)
			}
		}
		for _, script := range p.MaintainerScripts {
			if !isKnownDebianMaintainerScript(script) {
				return fmt.Errorf("invalid maintainer script in package database: %q", script)
			}
		}
		knownFiles := make(map[string]bool, len(p.Files))
		for _, file := range p.Files {
			knownFiles[file] = true
		}
		for file, mode := range p.Modes {
			if !safeArchivePath(file) || !strings.HasPrefix(file, "payload/") || !knownFiles[file] || (mode != uint32(os.ModeSymlink) && mode > 0o777) {
				return fmt.Errorf("invalid package mode record: %q", file)
			}
		}
		for _, dep := range p.Dependencies {
			if _, err := parseDependencyGroup(dep); err != nil {
				return fmt.Errorf("invalid dependency in package database: %w", err)
			}
		}
		if _, err := os.Lstat(filepath.Join(storePath, p.Dir)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	for key, p := range db.Packages {
		if err := validateRecord(key, p, false); err != nil {
			return err
		}
	}
	for key, p := range db.LegacyPackages {
		if err := validateRecord(key, p, true); err != nil {
			return err
		}
	}
	for artifactID, pkg := range db.Artifacts {
		if artifactID != pkg.Dir {
			return fmt.Errorf("artifact identifier does not match Store path: %q", artifactID)
		}
		if err := validateRecord(databasePackageKey(pkg.Name), pkg, false); err != nil {
			return err
		}
	}
	for profile, closure := range db.ProfileClosures {
		name := strings.TrimSuffix(profile, ".toml")
		if filename, err := profileFilename(name); err != nil || filename != profile {
			return fmt.Errorf("invalid profile closure name %q", profile)
		}
		for packageName, artifactID := range closure {
			pkg, exists := db.Artifacts[artifactID]
			if !exists || databasePackageKey(pkg.Name) != packageName {
				return fmt.Errorf("profile %q references an invalid artifact for %q", profile, packageName)
			}
		}
	}
	return nil
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyStoredPackage(paths AppPaths, p InstalledPackage) error {
	root := filepath.Join(paths.Store, p.Dir)
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("package store path is not a real directory")
	}
	metadataRaw, err := os.ReadFile(filepath.Join(root, "package.toml"))
	if err != nil {
		return err
	}
	manifest, err := parsePackageTOML(metadataRaw)
	if err != nil {
		return err
	}
	if normalizePackageName(manifest.Name) != normalizePackageName(p.Name) || !versionsEqual(manifest.Version, p.Version) {
		return fmt.Errorf("stored package identity mismatch")
	}
	if p.Hash != "" && p.Dir != packageDirectory(p.Hash, p.Name, p.Version) {
		return fmt.Errorf("stored package build identity mismatch")
	}
	if !sameStrings(manifest.Dependencies, p.Dependencies) || !sameStrings(manifest.Entrypoints, p.Entrypoints) || !sameStrings(manifest.MaintainerScripts, p.MaintainerScripts) {
		return fmt.Errorf("stored package metadata does not match database")
	}
	checksums, err := os.ReadFile(filepath.Join(root, "checksums.sha256"))
	if err != nil {
		return err
	}
	if p.ManifestHash != "" {
		sum := sha256.Sum256(metadataRaw)
		if hex.EncodeToString(sum[:]) != p.ManifestHash {
			return fmt.Errorf("stored package manifest checksum mismatch")
		}
	}
	if p.ChecksumsHash != "" {
		sum := sha256.Sum256(checksums)
		if hex.EncodeToString(sum[:]) != p.ChecksumsHash {
			return fmt.Errorf("stored checksum manifest checksum mismatch")
		}
	}
	checked, err := verifyStoredChecksums(root, p, checksums)
	if err != nil {
		return err
	}
	return verifyStoredDirectoryTree(root, p, checked)
}

func verifyStoredChecksums(root string, p InstalledPackage, checksums []byte) (map[string]bool, error) {
	checked := map[string]bool{}
	for _, line := range strings.Split(string(checksums), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid stored checksum record")
		}
		digest := strings.TrimPrefix(parts[0], "*")
		name := strings.TrimPrefix(parts[1], "*")
		if !strings.HasPrefix(name, "payload/") || !safeArchivePath(name) || len(digest) != 64 {
			return nil, fmt.Errorf("invalid stored checksum path or digest")
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, fmt.Errorf("invalid stored checksum digest")
		}
		name = filepath.ToSlash(name)
		if checked[name] {
			return nil, fmt.Errorf("duplicate stored checksum path: %s", name)
		}
		filePath := filepath.Join(root, filepath.FromSlash(name))
		fileInfo, err := os.Lstat(filePath)
		if err != nil {
			return nil, err
		}
		if expectedMode, hasMode := p.Modes[name]; hasMode {
			if expectedMode&uint32(os.ModeSymlink) != 0 {
				if fileInfo.Mode()&os.ModeSymlink == 0 {
					return nil, fmt.Errorf("stored file type does not match package metadata: %s", name)
				}
			} else if !fileInfo.Mode().IsRegular() || uint32(fileInfo.Mode().Perm()) != expectedMode {
				return nil, fmt.Errorf("stored file permissions do not match package metadata: %s", name)
			}
		}
		var actualDigest string
		if fileInfo.Mode()&os.ModeSymlink != 0 {
			target, readErr := os.Readlink(filePath)
			if readErr != nil {
				return nil, readErr
			}
			if !safeSymlinkTarget(name, target) {
				return nil, fmt.Errorf("stored payload contains an unsafe symlink: %s", name)
			}
			sum := sha256.Sum256([]byte(target))
			actualDigest = hex.EncodeToString(sum[:])
		} else if fileInfo.Mode().IsRegular() {
			actualDigest, err = hashFileSHA256(filePath)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, fmt.Errorf("stored payload contains an unsupported file type: %s", name)
		}
		if actualDigest != strings.ToLower(digest) {
			return nil, fmt.Errorf("stored file checksum mismatch: %s", name)
		}
		checked[name] = true
	}
	return checked, nil
}

func verifyStoredDirectoryTree(root string, p InstalledPackage, checked map[string]bool) error {
	actual := map[string]bool{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root || entry.IsDir() {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, readErr := os.Readlink(path)
			if readErr != nil {
				return readErr
			}
			relativePath, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			if !safeSymlinkTarget(filepath.ToSlash(relativePath), linkTarget) {
				return fmt.Errorf("stored package contains an unsafe symlink: %s", path)
			}
		} else if !info.Mode().IsRegular() {
			return fmt.Errorf("stored package contains an unsupported file type: %s", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		actual[filepath.ToSlash(rel)] = true
		return nil
	}); err != nil {
		return err
	}
	expectedFiles := map[string]bool{}
	for _, name := range p.Files {
		if !safeArchivePath(name) || expectedFiles[name] {
			return fmt.Errorf("invalid or duplicate file record: %s", name)
		}
		expectedFiles[name] = true
		if !actual[name] {
			return fmt.Errorf("stored file is missing: %s", name)
		}
		if strings.HasPrefix(name, "payload/") && !checked[name] {
			return fmt.Errorf("stored file is missing from checksum manifest: %s", name)
		}
	}
	if len(actual) != len(expectedFiles) {
		return fmt.Errorf("stored package file set does not match database")
	}
	for name := range actual {
		if !expectedFiles[name] {
			return fmt.Errorf("unregistered file in package store: %s", name)
		}
	}
	return nil
}
