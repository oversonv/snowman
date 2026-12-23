package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	versionpkg "github.com/oversonv/snowman/internal/version"
)

// SchemaVersion is the store.json schema version.
const SchemaVersion = 5

const databaseSchemaVersion = SchemaVersion

func EmptyDatabase() domain.Database {
	return domain.Database{
		SchemaVersion: databaseSchemaVersion, Packages: map[string]domain.InstalledPackage{},
		LegacyPackages: map[string]domain.InstalledPackage{}, Artifacts: map[string]domain.InstalledPackage{},
		ProfileClosures: map[string]map[string]string{}, ProfileFrozen: map[string]map[string]string{},
		FrozenPackages: map[string]string{},
	}
}

func LoadDatabase(path string) (domain.Database, error) {
	return LoadDatabaseWithOptions(path, false)
}

// loadDatabaseWithOptions loads the store database view. store.json is
// a derived cache (Phase 3): loads NEVER write the file. Legacy
// promotion and stale-record cleaning happen in memory only and reach
// disk at the next commit's journaled DB write. A missing or corrupt
// (unparseable / failing validation) cache is rebuilt from generation
// manifests + store artifacts; corrupt existing caches warn on
// mutating loads only (see LoadDatabaseWithOptions), while a cache
// that has never been created is a normal state and stays silent.
// Deliberately still fatal: a newer schema_version, an unknown
// top-level field (both signal a newer binary's format, where silent
// rebuild would downgrade data), a JSON null tombstone, and legacy
// promotion conflicts (differing same-Dir records would lose data).
// readOnly suppresses the corrupt-cache derivation warning: a
// read-only load never rewrites the cache, so warning on every such
// command (env list etc.) would repeat forever. Mutating loads keep
// the warning — their commit rewrites the cache, making it
// one-time-ish. Doctor reports corrupt caches via its own check
// item (LoadDatabaseWithCacheStatus) instead of the stderr warning.
// Every load is read-only with respect to the filesystem regardless.
func LoadDatabaseWithOptions(path string, readOnly bool) (domain.Database, error) {
	db, _, _, err := LoadDatabaseWithCacheStatus(path, readOnly)
	return db, err
}

// cacheLoadStatus records whether a load found a present-but-corrupt
// cache and rebuilt the view from generations/store.
type cacheLoadStatus struct {
	corrupt bool
	reason  string
}

// LoadDatabaseWithCacheStatus is LoadDatabaseWithOptions plus the
// corrupt-cache verdict, for doctor's report item. A missing cache
// is not corrupt (it is a normal, silent state).
func LoadDatabaseWithCacheStatus(path string, readOnly bool) (domain.Database, bool, string, error) {
	status := &cacheLoadStatus{}
	db, err := loadDatabaseWithOptions(path, readOnly, status)
	return db, status.corrupt, status.reason, err
}

func loadDatabaseWithOptions(path string, readOnly bool, status *cacheLoadStatus) (domain.Database, error) {
	root := filepath.Dir(filepath.Dir(path))
	storePath := filepath.Join(root, "store")
	profilesDir := filepath.Join(root, "profiles")

	rebuild := func(reason string, warn bool) (domain.Database, error) {
		view, viewErr := generationDerivedView(profilesDir)
		if viewErr != nil {
			return domain.Database{}, viewErr
		}
		db, rebuildErr := rebuildDatabaseFromGenerations(storePath, profilesDir, view)
		if rebuildErr != nil {
			return domain.Database{}, rebuildErr
		}
		if err := validateDatabase(db, storePath); err != nil {
			return domain.Database{}, apperrors.New("invalid_database", err.Error())
		}
		if warn {
			if status != nil {
				status.corrupt = true
				status.reason = reason
			}
			if !readOnly {
				warnRebuild(path, reason)
			}
		}
		return db, nil
	}

	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		// Missing cache: semantically a no-op. Derivation from
		// generations/store yields the identical view; with no
		// evidence on disk it is simply the empty database. Only
		// warn when there was something to rebuild from.
		return rebuild("missing", false)
	}
	if err != nil {
		return domain.Database{}, apperrors.New("io_error", err.Error())
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return domain.Database{}, apperrors.New("invalid_database", "legacy database must be a JSON object")
	}
	// Probe schema_version alone, before any content-based fallthrough:
	// a newer-schema file must be rejected as too new even when its
	// content maps are absent/null, instead of reaching the legacy loader
	// or the rebuild path (rebuilding would silently downgrade it).
	var probe struct {
		SchemaVersion *int `json:"schema_version"`
	}
	probeErr := json.Unmarshal(raw, &probe)
	if probeErr == nil && probe.SchemaVersion != nil && *probe.SchemaVersion > databaseSchemaVersion {
		return domain.Database{}, apperrors.New("invalid_database", fmt.Sprintf("database schema %d is newer than supported schema %d", *probe.SchemaVersion, databaseSchemaVersion))
	}
	var topLevel map[string]json.RawMessage
	topLevelErr := json.Unmarshal(raw, &topLevel)
	// Current-schema files are identified by schema_version or any known
	// top-level Database key. Legacy flat files (arbitrary package-name
	// keys) are not current-schema and keep the legacy loader below.
	isCurrentSchema := probeErr == nil && probe.SchemaVersion != nil
	if !isCurrentSchema && topLevelErr == nil {
		for key := range topLevel {
			switch key {
			case "schema_version", "packages", "legacy_packages", "artifacts", "profile_closures", "profile_frozen", "frozen_packages":
				isCurrentSchema = true
			}
		}
	}
	if !isCurrentSchema {
		// Not a current-schema file. If it is not even a JSON object
		// (garbage/truncated), the cache is corrupt: rebuild. A valid
		// flat legacy object keeps the legacy loader.
		if topLevelErr != nil {
			return rebuild(topLevelErr.Error(), true)
		}
		return loadLegacyFlatDatabase(path, raw, readOnly)
	}
	// Strict decoding: unknown fields (e.g. written by a newer
	// snowman) must fail loudly instead of being silently dropped
	// by the struct re-marshal in SaveDatabase.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var db domain.Database
	if err := decoder.Decode(&db); err != nil {
		if isUnknownFieldError(err) {
			return domain.Database{}, apperrors.New("invalid_database", err.Error())
		}
		// Syntax/type corruption: the cache is rebuildable by design.
		return rebuild(err.Error(), true)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("trailing data after database JSON value")
		}
		return rebuild(err.Error(), true)
	}
	if db.SchemaVersion > databaseSchemaVersion {
		return domain.Database{}, apperrors.New("invalid_database", fmt.Sprintf("database schema %d is newer than supported schema %d", db.SchemaVersion, databaseSchemaVersion))
	}
	if db.SchemaVersion == 0 {
		db.SchemaVersion = databaseSchemaVersion
	}
	if db.LegacyPackages == nil {
		db.LegacyPackages = map[string]domain.InstalledPackage{}
	}
	if db.Packages == nil {
		db.Packages = map[string]domain.InstalledPackage{}
	}
	if db.Artifacts == nil {
		db.Artifacts = map[string]domain.InstalledPackage{}
	}
	if db.ProfileClosures == nil {
		db.ProfileClosures = map[string]map[string]string{}
	}
	if db.ProfileFrozen == nil {
		db.ProfileFrozen = map[string]map[string]string{}
	}
	if db.FrozenPackages == nil {
		db.FrozenPackages = map[string]string{}
	}
	for _, pkg := range db.Packages {
		if pkg.Dir != "" {
			db.Artifacts[pkg.Dir] = pkg
		}
	}
	// LEG-02: promote any legacy_packages records into Artifacts and
	// clear the map before validation, so validation sees them as
	// ordinary artifacts and the next save purges the legacy key. A
	// promotion error (empty/unsafe Dir, differing same-Dir collision)
	// fails the load loudly on every path incl. readOnly — restoring
	// the pre-fix legacy sweep's rejection — and leaves the file and
	// db untouched (two-phase promotion, see legacy.go).
	if _, promoteErr := promoteLegacyPackages(&db); promoteErr != nil {
		return domain.Database{}, promoteErr
	}
	if err := validateDatabase(db, storePath); err != nil {
		// Corrupt cache content (invalid records, dangling closure
		// references): rebuild from generations/store rather than
		// bricking every command. Artifact *content* corruption is
		// untouched here — VerifyStoredPackage paths still fail.
		return rebuild(err.Error(), true)
	}
	// Valid cache: supplement any generation-derived gaps (profiles
	// the cache has no closure for, generation-referenced artifacts
	// it lacks), then clean stale records in memory only. The file
	// is never written by a load; the next commit persists the view.
	if view, viewErr := generationDerivedView(profilesDir); viewErr == nil {
		supplementFromGenerations(&db, storePath, view)
	}
	cleanMissingUnreferencedArtifacts(storePath, &db)
	return db, nil
}

// isUnknownFieldError reports whether a strict-decode error is an
// unknown-field rejection (newer-format signal, kept fatal).
func isUnknownFieldError(err error) bool {
	return strings.Contains(err.Error(), "unknown field")
}

// cleanMissingUnreferencedArtifacts removes stale database records only when
// their Store directory is already gone and no profile closure refers to them.
// Existing Store artifacts are retained even when currently unreferenced.
func cleanMissingUnreferencedArtifacts(storePath string, db *domain.Database) bool {
	if db == nil {
		return false
	}
	missing := map[string]bool{}
	root := filepath.Dir(storePath)
	paths := platform.AppPaths{Root: root, Store: storePath, Profiles: filepath.Join(root, "profiles")}
	// Only artifacts absent from every current closure and already gone
	// from the Store can be cleaned. Collect those first so the retained
	// generations are scanned at most once (and not at all when no
	// candidate exists), instead of re-listing every generation manifest
	// per artifact.
	var candidates []string
	for id := range db.Artifacts {
		if ArtifactReferencedByClosure(db.ProfileClosures, id) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(storePath, id)); os.IsNotExist(err) {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) > 0 {
		referenced, err := profilefiles.ReferencedArtifactIDs(paths.Profiles)
		if err != nil {
			// Preserve the previous per-artifact behaviour: a broken
			// generation skips cleanup for every candidate rather than
			// deleting records that might still be retained by history.
			return false
		}
		for _, id := range candidates {
			if !referenced[id] {
				missing[id] = true
			}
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
	// LEG-02: legacy records were promoted into Artifacts on load, so the
	// Artifacts loop above already covers their missing-dir cleanup.
	return true
}

func ArtifactReferencedByClosure(closures map[string]map[string]string, artifactID string) bool {
	for _, closure := range closures {
		for _, referenced := range closure {
			if referenced == artifactID {
				return true
			}
		}
	}
	return false
}

func SaveDatabase(path string, db domain.Database) error {
	db.SchemaVersion = databaseSchemaVersion
	if db.Packages == nil {
		db.Packages = map[string]domain.InstalledPackage{}
	}
	if db.LegacyPackages == nil {
		db.LegacyPackages = map[string]domain.InstalledPackage{}
	}
	if db.Artifacts == nil {
		db.Artifacts = map[string]domain.InstalledPackage{}
	}
	if db.ProfileClosures == nil {
		db.ProfileClosures = map[string]map[string]string{}
	}
	if db.ProfileFrozen == nil {
		db.ProfileFrozen = map[string]map[string]string{}
	}
	if db.FrozenPackages == nil {
		db.FrozenPackages = map[string]string{}
	}
	for _, pkg := range db.Packages {
		if pkg.Dir != "" {
			db.Artifacts[pkg.Dir] = pkg
		}
	}
	// LEG-02: never persist a populated legacy_packages section, whatever
	// the caller's in-memory state. Promotion inserts into the caller's
	// Artifacts map (shared, as with the Packages loop above); the cleared
	// legacy map applies to this copy that is written to disk. A promotion
	// error (empty/unsafe Dir, differing same-Dir collision) aborts the
	// save BEFORE anything is written, so store.json stays intact.
	if _, err := promoteLegacyPackages(&db); err != nil {
		return err
	}
	if err := platform.AtomicWriteJSON(path, db); err != nil {
		return apperrors.New("io_error", err.Error())
	}
	return nil
}

func databasePackageKey(name string) string { return versionpkg.NormalizePackageName(name) }

// cloneInstalledPackage deep-copies the slice and map fields of a
// package record; a plain struct copy would share their backing
// storage with the source. Nil slices/maps stay nil.
func cloneInstalledPackage(pkg domain.InstalledPackage) domain.InstalledPackage {
	pkg.Dependencies = cloneStrings(pkg.Dependencies)
	pkg.Files = cloneStrings(pkg.Files)
	pkg.Entrypoints = cloneStrings(pkg.Entrypoints)
	pkg.MaintainerScripts = cloneStrings(pkg.MaintainerScripts)
	if pkg.Modes != nil {
		modes := make(map[string]uint32, len(pkg.Modes))
		for name, mode := range pkg.Modes {
			modes[name] = mode
		}
		pkg.Modes = modes
	}
	return pkg
}

func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// CloneDatabase returns a deep copy of db: every top-level and inner
// (profile closure/frozen) map is new, and each InstalledPackage's
// slices and Modes map are copied, so mutating the clone — inserting,
// deleting or replacing map entries, calling SetProfileClosure, or
// editing a package's Files/Dependencies/Entrypoints/
// MaintainerScripts/Modes in place — never alters the source.
// Records appearing under several keys/maps are cloned independently
// per entry (equal values, no shared backing storage).
func CloneDatabase(db domain.Database) domain.Database {
	clone := domain.Database{
		SchemaVersion: databaseSchemaVersion,
		Packages:      map[string]domain.InstalledPackage{}, LegacyPackages: map[string]domain.InstalledPackage{},
		Artifacts: map[string]domain.InstalledPackage{}, ProfileClosures: map[string]map[string]string{},
		ProfileFrozen: map[string]map[string]string{}, FrozenPackages: map[string]string{},
	}
	for key, pkg := range db.Packages {
		clone.Packages[key] = cloneInstalledPackage(pkg)
	}
	for key, pkg := range db.LegacyPackages {
		clone.LegacyPackages[key] = cloneInstalledPackage(pkg)
	}
	for key, pkg := range db.Artifacts {
		clone.Artifacts[key] = cloneInstalledPackage(pkg)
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
	for name, value := range db.FrozenPackages {
		clone.FrozenPackages[name] = value
	}
	return clone
}

// DatabaseForProfile returns a profile-scoped view of db. The
// Packages and Artifacts maps are new: inserting, deleting or
// replacing entries in them does not alter db. The InstalledPackage
// entries themselves are shallow copies — their slices and Modes map
// are shared with db and must be treated as read-only (use
// CloneDatabase for a mutable deep copy).
func DatabaseForProfile(db domain.Database, settings domain.Settings) domain.Database {
	artifacts := make(map[string]domain.InstalledPackage, len(db.Artifacts))
	for id, pkg := range db.Artifacts {
		artifacts[id] = pkg
	}
	view := domain.Database{
		Packages:       PackagesForProfile(db, settings.ProfileName),
		LegacyPackages: map[string]domain.InstalledPackage{}, Artifacts: artifacts,
		FrozenPackages: cloneStringMap(db.FrozenPackages),
	}
	// Preserve this profile's frozen map (copied) so plan resolution on
	// the profile-scoped view can consult the canonical source; the view
	// otherwise drops ProfileFrozen.
	if frozen, ok := db.ProfileFrozen[settings.ProfileName]; ok {
		view.ProfileFrozen = map[string]map[string]string{settings.ProfileName: cloneStringMap(frozen)}
	}
	return view
}

// IsPackageFrozen reports whether name==version is frozen, by union
// of the global registry (db.FrozenPackages) and the per-profile pins
// (db.ProfileFrozen[profile]). An empty version matches any pin for
// the name. Per-profile pins from before the global registry remain
// effective forever (no forced migration).
func IsPackageFrozen(db domain.Database, profile, name, version string) bool {
	key := versionpkg.NormalizePackageName(name)
	if pinned, ok := db.FrozenPackages[key]; ok && pinned != "" {
		if version == "" || versionpkg.Equal(pinned, version) {
			return true
		}
	}
	if pinned := db.ProfileFrozen[profile][key]; pinned != "" {
		if version == "" || versionpkg.Equal(pinned, version) {
			return true
		}
	}
	return false
}

func PackagesForProfile(db domain.Database, profile string) map[string]domain.InstalledPackage {
	packages := map[string]domain.InstalledPackage{}
	if profile == "" {
		return packages
	}
	closure, hasClosure := db.ProfileClosures[profile]
	if !hasClosure {
		return packages
	}
	// PERF-10: size the result once and normalise each closure name a
	// single time (previously up to 3x per entry). A raw-equal
	// pkg.Name needs no second normalisation: equal strings normalise
	// equally. No cross-call caching is done here — callers mutate db
	// maps in place between calls (e.g. SetProfileClosure during
	// commit, before the post-commit PackagesForProfile(newDB) read),
	// so a memo keyed on the by-value Database would serve stale views.
	packages = make(map[string]domain.InstalledPackage, len(closure))
	for name, artifactID := range closure {
		pkg, exists := db.Artifacts[artifactID]
		if !exists {
			continue
		}
		key := versionpkg.NormalizePackageName(name)
		if pkg.Name != name && versionpkg.NormalizePackageName(pkg.Name) != key {
			continue
		}
		packages[key] = pkg
	}
	return packages
}

// closureCheckOptions parameterizes ensureProfileClosure. The zero
// value is the strict check.
type closureCheckOptions struct {
	allowMissing         bool // tolerate absent/corrupt artifacts (install repair)
	verifyContent        bool // hash-verify artifacts vs Lstat-only (Light)
	staged               bool // PROFILE-P1: enabled may differ from closure
	allowUnsatisfiedDeps bool // mutation loads: tolerate unsatisfied deps
	verified             map[string]error
}

func EnsureProfileClosure(paths platform.AppPaths, db *domain.Database, settings domain.Settings) error {
	return ensureProfileClosure(paths, db, settings, closureCheckOptions{verifyContent: true})
}

// EnsureProfileClosureWithCache is EnsureProfileClosure sharing one
// invocation-wide verification cache (see VerifyStoredPackageWithCache)
// across every strict pass in the same command, so a package already
// hashed once is not re-hashed by a later pass. A nil cache preserves
// the uncached behavior.
func EnsureProfileClosureWithCache(paths platform.AppPaths, db *domain.Database, settings domain.Settings, verified map[string]error) error {
	return ensureProfileClosure(paths, db, settings, closureCheckOptions{verifyContent: true, verified: verified})
}

// EnsureProfileClosureLight performs every structural check of
// EnsureProfileClosure (generation cross-checks, artifact references,
// enabled roots, frozen state and dependency reachability) but verifies
// only that each artifact directory exists (os.Lstat), without hashing
// file contents. A missing artifact directory yields the same
// store_corrupt error the strict path produces for a missing artifact.
// Suitable only for read-only/inspect callers; mutating paths must use
// EnsureProfileClosureForMutation (content-verifying, unsatisfied-dep
// tolerant) or the strict EnsureProfileClosure.
func EnsureProfileClosureLight(paths platform.AppPaths, db *domain.Database, settings domain.Settings) error {
	return ensureProfileClosure(paths, db, settings, closureCheckOptions{})
}

// EnsureProfileClosureStaged is EnsureProfileClosure for the staged
// case (PROFILE-P1): the profile file's enabled list validly differs
// from the installed closure (manual additions not yet installed
// and/or manual removals still installed). The structural checks
// (generation manifest readable, artifact references, artifact
// verification/existence, frozen state) still run, but the two
// checks that equate enabled with the installed closure are skipped:
// every enabled root must be present in the closure, and every
// closure package must be reachable from the enabled roots. Callers
// (env install/remove) compute the staged state themselves from the
// raw enabled list and operate on the installed state instead.
func EnsureProfileClosureStaged(paths platform.AppPaths, db *domain.Database, settings domain.Settings, allowMissing bool, verified map[string]error) error {
	return ensureProfileClosure(paths, db, settings, closureCheckOptions{allowMissing: allowMissing, verifyContent: true, verified: verified, staged: true})
}

// EnsureProfileClosureForMutation is the load-time closure check for
// mutating operations (env install/remove/update, freeze): every
// structural and artifact-integrity check of the strict variant runs,
// but unsatisfied dependencies and unreachable-from-roots closure
// members do not refuse. A profile committed under --no-deps
// (requirer installed without its dependency, or orphans retained by
// env remove --no-deps) must stay loadable so the user can heal it
// (install the missing dependency) or remove the broken requirer;
// dependency satisfaction of the RESULTING closure is still enforced
// at commit time (full validation, or F2-scoped forgiveness for
// --no-deps plans), and strict surfaces (doctor's Light check,
// profiles use/delete, ValidateProfileGeneration) keep refusing.
// Dependency cycles over satisfied edges are still detected.
func EnsureProfileClosureForMutation(paths platform.AppPaths, db *domain.Database, settings domain.Settings, allowMissing bool, verified map[string]error) error {
	return ensureProfileClosure(paths, db, settings, closureCheckOptions{allowMissing: allowMissing, verifyContent: true, verified: verified, allowUnsatisfiedDeps: true})
}

func ensureProfileClosure(paths platform.AppPaths, db *domain.Database, settings domain.Settings, opts closureCheckOptions) error {
	allowMissing := opts.allowMissing
	verifyContent := opts.verifyContent
	verified := opts.verified
	staged := opts.staged
	if db == nil || settings.ProfileName == "" {
		return apperrors.New("invalid_database", "profile identity is missing while validating its package closure")
	}
	if settings.GenerationID != "" {
		manifestPath, err := profilefiles.ManifestPath(paths.Profiles, settings.ProfileName, settings.GenerationID)
		if err != nil {
			return err
		}
		generation, err := profilefiles.ReadManifest(manifestPath, settings.ProfileName, settings.GenerationID)
		if err != nil {
			return err
		}
		// ARCH-06 B1-lite: the generation manifest is a subordinate
		// snapshot, not a co-authority for current state. R1 Enabled +
		// R2 (ProfileClosures/ProfileFrozen) win on load; divergence
		// between them and the pointed-at manifest no longer bricks —
		// the manifest is not compared and never mutated here (healing
		// is deferred to the next mutating commit, which seals a fresh
		// generation, or a future repair command). The manifest is
		// still read above so a corrupt/missing pointed-at manifest
		// errors exactly as before.
		//
		// The one divergence that must STILL brick is a missing R2
		// closure while the manifest records a non-empty profile:
		// tolerating that would silently load an empty profile and
		// lose the closure the snapshot proves existed. (Missing R2
		// with non-empty Enabled bricks below regardless; R2 present
		// but internally inconsistent bricks in the checks below.)
		if _, exists := db.ProfileClosures[settings.ProfileName]; !exists &&
			(len(generation.Closure) > 0 || len(generation.Enabled) > 0) {
			return apperrors.New("invalid_database", "profile package closure is missing; run profiles update to rebuild it")
		}
	}
	closure, exists := db.ProfileClosures[settings.ProfileName]
	if !exists {
		if len(settings.Enabled) == 0 {
			return nil
		}
		return apperrors.New("invalid_database", "profile package closure is missing; run profiles update to rebuild it")
	}

	packages := make(map[string]domain.InstalledPackage, len(closure))
	for name, artifactID := range closure {
		key := versionpkg.NormalizePackageName(name)
		pkg, found := db.Artifacts[artifactID]
		if !found || artifactID != pkg.Dir || key == "" || key != versionpkg.NormalizePackageName(pkg.Name) {
			return apperrors.New("invalid_database", fmt.Sprintf("profile %s has an invalid artifact reference for %s", settings.ProfileName, name))
		}
		if !verifyContent {
			// Light path: existence only, no content hashing. A missing
			// artifact fails with the same store_corrupt wrapping the
			// strict path applies when VerifyStoredPackage cannot
			// Lstat the artifact directory.
			if _, statErr := os.Lstat(filepath.Join(paths.Store, pkg.Dir)); statErr != nil {
				return apperrors.Wrap("store_corrupt", "profile "+settings.ProfileName+" artifact "+name, statErr)
			}
			packages[key] = pkg
			continue
		}
		if allowMissing {
			_, statErr := os.Lstat(filepath.Join(paths.Store, pkg.Dir))
			if os.IsNotExist(statErr) {
				packages[key] = pkg
				continue
			}
			if statErr != nil {
				return apperrors.Wrap("store_corrupt", "profile "+settings.ProfileName+" artifact "+name, statErr)
			}
		}
		if err := VerifyStoredPackageWithCache(paths, pkg, verified); err != nil {
			if !allowMissing {
				return apperrors.Wrap("store_corrupt", "profile "+settings.ProfileName+" artifact "+name, err)
			}
			// Package installation can repair an existing but corrupted artifact.
			// Keep its metadata in the plan so the resolver can fetch and replace it.
		}
		packages[key] = pkg
	}

	if staged {
		// Staged edits: enabled may name packages that are not
		// installed yet (manual additions) and the closure may
		// contain packages no longer enabled (manual removals).
		// Neither is corruption here — env install/remove operate
		// on the installed state and preserve the staged entries.
		// Frozen-state and artifact checks above/below still apply
		// to what IS installed.
		for name, version := range db.ProfileFrozen[settings.ProfileName] {
			pkg, found := packages[versionpkg.NormalizePackageName(name)]
			if !found || !versionpkg.Equal(pkg.Version, version) {
				return apperrors.New("invalid_database", "profile freeze state references an absent or different package: "+name)
			}
		}
		return nil
	}
	for _, spec := range settings.Enabled {
		name, version, err := versionpkg.ParseStoredPackageVersion(spec)
		if err != nil {
			return apperrors.Wrap("invalid_config", "invalid enabled package in profile "+settings.ProfileName, err)
		}
		pkg, found := packages[versionpkg.NormalizePackageName(name)]
		// A legacy stored "latest" spec (tolerated by
		// ParseStoredPackageVersion) matches whatever concrete version
		// the closure actually contains; concrete specs must match
		// exactly. Without this, any install bricks on such profiles
		// instead of seeding the untouched root from the installed
		// artifact (see seedInstalledRootClosure).
		if !found || (!strings.EqualFold(version, "latest") && !versionpkg.Equal(pkg.Version, version)) {
			return apperrors.New("invalid_database", "profile closure does not contain enabled root "+spec)
		}
	}
	for name, version := range db.ProfileFrozen[settings.ProfileName] {
		pkg, found := packages[versionpkg.NormalizePackageName(name)]
		if !found || !versionpkg.Equal(pkg.Version, version) {
			return apperrors.New("invalid_database", "profile freeze state references an absent or different package: "+name)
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
			return apperrors.New("dependency_cycle", key)
		}
		pkg, found := packages[key]
		if !found {
			return apperrors.New("invalid_database", "profile dependency is absent from its closure: "+key)
		}
		visiting[key] = true
		for _, dependency := range pkg.Dependencies {
			alternatives, err := ParseDependencyGroup(dependency)
			if err != nil {
				return apperrors.Wrap("invalid_database", "invalid dependency in stored package "+pkg.Name, err)
			}
			satisfied := false
			var selectedKey string
			for _, alternative := range alternatives {
				name, constraint := alternative[0], alternative[1]
				if candidate, ok := packages[versionpkg.NormalizePackageName(name)]; ok {
					if matches, versionErr := versionpkg.Satisfies(candidate.Version, constraint); versionErr == nil && matches {
						satisfied, selectedKey = true, versionpkg.NormalizePackageName(name)
						break
					}
				}
			}
			if !satisfied {
				if opts.allowUnsatisfiedDeps {
					// Mutation load (see EnsureProfileClosureForMutation):
					// an unsatisfied dependency may be pre-existing
					// --no-deps breakage that this operation heals or
					// removes; commit-time validation still governs
					// the resulting closure.
					continue
				}
				return apperrors.New("invalid_database", fmt.Sprintf("profile closure does not satisfy %s required by %s", dependency, pkg.Name))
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
		name, _, _ := versionpkg.ParseStoredPackageVersion(spec)
		if err := visit(versionpkg.NormalizePackageName(name)); err != nil {
			return err
		}
	}
	if !opts.allowUnsatisfiedDeps && len(reachable) != len(packages) {
		return apperrors.New("invalid_database", "profile closure contains artifacts that are not reachable from enabled roots")
	}
	return nil
}

func SetProfileClosure(db *domain.Database, profile string, packages map[string]domain.InstalledPackage) {
	if db.Artifacts == nil {
		db.Artifacts = map[string]domain.InstalledPackage{}
	}
	if db.ProfileClosures == nil {
		db.ProfileClosures = map[string]map[string]string{}
	}
	if db.ProfileFrozen == nil {
		db.ProfileFrozen = map[string]map[string]string{}
	}
	closure := make(map[string]string, len(packages))
	for name, pkg := range packages {
		key := versionpkg.NormalizePackageName(name)
		artifactID := pkg.Dir
		closure[key] = artifactID
		// Artifacts is shared across profiles and frozen state is
		// per-profile (ProfileFrozen), so no per-package frozen state is
		// stored here; readers consult ProfileFrozen via IsPackageFrozen.
		db.Artifacts[artifactID] = pkg
	}
	db.ProfileClosures[profile] = closure
	if frozen, exists := db.ProfileFrozen[profile]; exists {
		for name, frozenVersion := range frozen {
			pkg, selected := packages[name]
			if !selected || !versionpkg.Equal(pkg.Version, frozenVersion) {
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

func SameStrings(a, b []string) bool {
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

func SafeStoreDirectoryName(name string) bool {
	return name != "" && name != "." && name != ".." && !filepath.IsAbs(name) && filepath.Base(name) == name && !strings.Contains(name, "\\")
}

// ListInstalled lists profile's installed packages, marking those
// frozen per db.ProfileFrozen[profile].
// AllInstalledPackages returns every physically installed package in
// the store (all artifacts, plus any legacy-decoded records not yet
// promoted), deduplicated by name#version and sorted by display key.
// Unlike PackagesForProfile it ignores profile closures entirely:
// `env list` is a store inventory, not a profile view.
func AllInstalledPackages(db domain.Database) []domain.InstalledPackage {
	byKey := map[string]domain.InstalledPackage{}
	for _, pkg := range db.Packages {
		byKey[versionpkg.FormatPackageVersion(pkg.Name, pkg.Version)] = pkg
	}
	for _, pkg := range db.Artifacts {
		byKey[versionpkg.FormatPackageVersion(pkg.Name, pkg.Version)] = pkg
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	packages := make([]domain.InstalledPackage, 0, len(keys))
	for _, key := range keys {
		packages = append(packages, byKey[key])
	}
	return packages
}

// ListAllInstalled renders the store-wide inventory as display lines;
// the frozen suffix reflects the given (active) profile's frozen set.
func ListAllInstalled(db domain.Database, profile string) []string {
	lines := make([]string, 0)
	for _, pkg := range AllInstalledPackages(db) {
		suffix := ""
		if IsPackageFrozen(db, profile, pkg.Name, pkg.Version) {
			suffix = " [frozen]"
		}
		lines = append(lines, versionpkg.FormatPackageVersion(pkg.Name, pkg.Version)+suffix)
	}
	return lines
}

func ListInstalled(db domain.Database, profile string) []string {
	packages := PackagesForProfile(db, profile)
	keys := make([]string, 0, len(packages))
	for key := range packages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		p := packages[key]
		suffix := ""
		if IsPackageFrozen(db, profile, key, p.Version) {
			suffix = " [frozen]"
		}
		lines = append(lines, versionpkg.FormatPackageVersion(p.Name, p.Version)+suffix)
	}
	// LEG-02: legacy records are promoted to Artifacts on load, so there
	// is no separate [legacy] listing anymore; promoted records not
	// referenced by this profile's closure are retained artifacts, like
	// any other unreferenced artifact, and are not listed.
	return lines
}

// FrozenPackages lists every frozen package store-wide: the union of
// the global registry (db.FrozenPackages) and all profiles'
// per-profile pins, deduplicated by name#version and sorted. The
// profile argument is retained for caller compatibility; the listing
// is global (freeze is a store property, not a profile filter).
func FrozenPackages(db domain.Database, _ string) []string {
	seen := map[string]bool{}
	lines := make([]string, 0)
	add := func(name, version string) {
		if name == "" || version == "" {
			return
		}
		line := versionpkg.FormatPackageVersion(name, version)
		if !seen[line] {
			seen[line] = true
			lines = append(lines, line)
		}
	}
	for name, version := range db.FrozenPackages {
		add(name, version)
	}
	for _, frozen := range db.ProfileFrozen {
		for name, version := range frozen {
			add(name, version)
		}
	}
	sort.Strings(lines)
	return lines
}

func validateDatabase(db domain.Database, storePath string) error {
	// Records duplicated across Packages/Artifacts (LoadDatabase copies
	// every Packages entry into Artifacts by Dir) are body-validated once:
	// the expensive checks (file/mode maps, dependency parsing, Lstat)
	// are skipped for an identical record that already passed in this
	// sweep. The cheap per-entry checks above the dedupe point (name/
	// version/Dir, map-key match, build identity) still run for every
	// entry. LEG-02: there is no legacy sweep anymore — load promotes
	// legacy records into Artifacts first, and promoted records carry
	// Source=="legacy", which exempts them from the build-identity check
	// below exactly as the old legacy sweep did.
	type validatedRecordKey struct {
		dir string
	}
	validated := map[validatedRecordKey]domain.InstalledPackage{}
	validateRecord := func(key string, p domain.InstalledPackage) error {
		if !versionpkg.IsValidPackageName(p.Name) || databasePackageKey(p.Name) == "" || !versionpkg.IsValid(p.Version) || !SafeStoreDirectoryName(p.Dir) {
			return fmt.Errorf("invalid package database record %q", key)
		}
		if databasePackageKey(p.Name) != key {
			return fmt.Errorf("package database key does not match package name: %q", key)
		}
		if p.Source != "legacy" {
			// Dual-read identity (B7): legacy records address Dir by
			// source Hash; content-addressed records by TreeHash.
			// Either derivation is structurally valid here — the
			// tree-hash prefix is content-verified by
			// VerifyStoredPackage on strict paths.
			legacyDir := p.Dir == PackageDirectory(p.Hash, p.Name, p.Version)
			treeDir := p.TreeHash != "" && isSHA256(p.TreeHash) && p.Dir == PackageDirectory(p.TreeHash, p.Name, p.Version)
			if !isSHA256(p.Hash) || (!legacyDir && !treeDir) || !isSHA256(p.ManifestHash) || !isSHA256(p.ChecksumsHash) {
				return fmt.Errorf("invalid package build identity in database: %q", key)
			}
		}
		seenKey := validatedRecordKey{dir: p.Dir}
		if prev, ok := validated[seenKey]; ok && reflect.DeepEqual(prev, p) {
			return nil
		}
		for _, file := range p.Files {
			if !platform.SafeArchivePath(file) {
				return fmt.Errorf("invalid package file path in database: %q", file)
			}
		}
		for _, entry := range p.Entrypoints {
			if !platform.SafeArchivePath(entry) || !strings.HasPrefix(entry, "payload/bin/") {
				return fmt.Errorf("invalid package entrypoint in database: %q", entry)
			}
		}
		for _, script := range p.MaintainerScripts {
			if !isSupportedSPKGMaintainerScript(script) {
				return fmt.Errorf("invalid maintainer script in package database: %q", script)
			}
		}
		knownFiles := make(map[string]bool, len(p.Files))
		for _, file := range p.Files {
			knownFiles[file] = true
		}
		for file, mode := range p.Modes {
			if !platform.SafeArchivePath(file) || !strings.HasPrefix(file, "payload/") || !knownFiles[file] || (mode != uint32(os.ModeSymlink) && mode > 0o777) {
				return fmt.Errorf("invalid package mode record: %q", file)
			}
		}
		for _, dep := range p.Dependencies {
			if _, err := ParseDependencyGroup(dep); err != nil {
				return fmt.Errorf("invalid dependency in package database: %w", err)
			}
		}
		if _, err := os.Lstat(filepath.Join(storePath, p.Dir)); err != nil && !os.IsNotExist(err) {
			return err
		}
		validated[seenKey] = p
		return nil
	}
	for key, p := range db.Packages {
		if err := validateRecord(key, p); err != nil {
			return err
		}
	}
	for artifactID, pkg := range db.Artifacts {
		if artifactID != pkg.Dir {
			return fmt.Errorf("artifact identifier does not match Store path: %q", artifactID)
		}
		if err := validateRecord(databasePackageKey(pkg.Name), pkg); err != nil {
			return err
		}
	}
	for profile, closure := range db.ProfileClosures {
		name := strings.TrimSuffix(profile, ".toml")
		if filename, err := profilefiles.Filename(name); err != nil || filename != profile {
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

// verifiedPackageKey identifies one stored-artifact record for the
// invocation-wide verification cache. It includes the record fields
// VerifyStoredPackage checks, so a cache hit only applies to the same
// artifact record, never to a different record that happens to share
// a directory.
func verifiedPackageKey(p domain.InstalledPackage) string {
	return strings.Join([]string{p.Dir, p.Name, p.Version, p.Hash, p.ManifestHash, p.ChecksumsHash}, "\x00")
}

// VerifyStoredPackageWithCache behaves exactly like VerifyStoredPackage,
// but when verified is non-nil it memoizes the result keyed by
// verifiedPackageKey: within one command invocation an artifact is
// hashed at most once per distinct record. The cache must only be
// shared within a single invocation (no artifact mutation happens
// between the passes of one mutating command before commit).
func VerifyStoredPackageWithCache(paths platform.AppPaths, p domain.InstalledPackage, verified map[string]error) error {
	if verified == nil {
		return VerifyStoredPackage(paths, p)
	}
	key := verifiedPackageKey(p)
	if err, ok := verified[key]; ok {
		return err
	}
	err := VerifyStoredPackage(paths, p)
	verified[key] = err
	return err
}

// SuccessfulVerifiedDirs lists the artifact dirs whose verification
// succeeded in cache, for seeding a per-plan Dir-keyed cache.
func SuccessfulVerifiedDirs(verified map[string]error) []string {
	dirs := make([]string, 0, len(verified))
	seen := map[string]bool{}
	for key, err := range verified {
		if err != nil {
			continue
		}
		dir, _, _ := strings.Cut(key, "\x00")
		if dir != "" && !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func VerifyStoredPackage(paths platform.AppPaths, p domain.InstalledPackage) error {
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
	manifest, err := ParsePackageTOML(metadataRaw)
	if err != nil {
		return err
	}
	if versionpkg.NormalizePackageName(manifest.Name) != versionpkg.NormalizePackageName(p.Name) || !versionpkg.Equal(manifest.Version, p.Version) {
		return fmt.Errorf("stored package identity mismatch")
	}
	if p.Hash != "" && p.Dir != PackageDirectory(p.Hash, p.Name, p.Version) {
		// Content-addressed record (B7): the Dir prefix must be the
		// recomputed payload+maintainer tree hash of what's on disk.
		// Legacy-shaped records (including derived records whose Hash
		// carries the Dir prefix) take the branch above and keep the
		// checksum verification below as their content check.
		if p.TreeHash == "" || p.Dir != PackageDirectory(p.TreeHash, p.Name, p.Version) {
			return fmt.Errorf("stored package build identity mismatch")
		}
		recomputed, treeErr := TreeHashFromDir(root)
		if treeErr != nil {
			return treeErr
		}
		if recomputed != p.TreeHash {
			return fmt.Errorf("stored package build identity mismatch")
		}
	}
	if !SameStrings(manifest.Dependencies, p.Dependencies) || !SameStrings(manifest.Entrypoints, p.Entrypoints) || !SameStrings(manifest.MaintainerScripts, p.MaintainerScripts) {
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

func verifyStoredChecksums(root string, p domain.InstalledPackage, checksums []byte) (map[string]bool, error) {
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
		if !strings.HasPrefix(name, "payload/") || !platform.SafeArchivePath(name) || len(digest) != 64 {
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
			if !platform.SafeSymlinkTarget(name, target) {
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

func verifyStoredDirectoryTree(root string, p domain.InstalledPackage, checked map[string]bool) error {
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
			if !platform.SafeSymlinkTarget(filepath.ToSlash(relativePath), linkTarget) {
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
	// Maintainer scripts are a separately validated set (INT-01: extracted
	// for transparency, never executed). Artifact inspection records only
	// payload/* + package.toml + checksums.sha256 in Files (see
	// inspectPackageZip/extractPackageZip in package.go), while extraction
	// writes declared maintainer/<script> files to disk — so legacy DB
	// records (and current ones) omit maintainer/* from Files even though
	// the files exist. Account for them from p.MaintainerScripts (already
	// cross-checked against the on-disk manifest in VerifyStoredPackage):
	// the accounted set is Files ∪ declared maintainer files. Every
	// declared script must be present as a regular file, every
	// maintainer/* entry in Files must be declared, and the on-disk set
	// must match the accounted set exactly — an extra/undeclared
	// maintainer file (or any other unregistered file) still fails.
	// Maintainer scripts carry no checksum record (checksums.sha256 is
	// payload-only by construction), so content integrity is limited to
	// presence, declared name, and regular-file type.
	declaredMaintainer := map[string]bool{}
	for _, script := range p.MaintainerScripts {
		if !isSupportedSPKGMaintainerScript(script) {
			return fmt.Errorf("invalid maintainer script record: %s", script)
		}
		name := "maintainer/" + script
		if declaredMaintainer[name] {
			return fmt.Errorf("duplicate maintainer script record: %s", script)
		}
		declaredMaintainer[name] = true
	}
	expectedFiles := map[string]bool{}
	for _, name := range p.Files {
		if !platform.SafeArchivePath(name) || expectedFiles[name] {
			return fmt.Errorf("invalid or duplicate file record: %s", name)
		}
		if strings.HasPrefix(name, "maintainer/") && !declaredMaintainer[name] {
			return fmt.Errorf("undeclared maintainer file record: %s", name)
		}
		expectedFiles[name] = true
		if !actual[name] {
			return fmt.Errorf("stored file is missing: %s", name)
		}
		if strings.HasPrefix(name, "payload/") && !checked[name] {
			return fmt.Errorf("stored file is missing from checksum manifest: %s", name)
		}
	}
	accounted := make(map[string]bool, len(expectedFiles)+len(declaredMaintainer))
	for name := range expectedFiles {
		accounted[name] = true
	}
	for name := range declaredMaintainer {
		accounted[name] = true
		if !actual[name] {
			return fmt.Errorf("stored maintainer script is missing: %s", name)
		}
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("stored maintainer script is not a regular file: %s", name)
		}
	}
	if len(actual) != len(accounted) {
		return fmt.Errorf("stored package file set does not match database")
	}
	for name := range actual {
		if !accounted[name] {
			return fmt.Errorf("unregistered file in package store: %s", name)
		}
	}
	return nil
}

// ValidateProfileGeneration delegates owner/digest/frozen checks to
// profilefiles and closure reachability to EnsureProfileClosure.
func ValidateProfileGeneration(paths platform.AppPaths, generation domain.ProfileGeneration, db domain.Database) error {
	if generation.SchemaVersion != profilefiles.SchemaVersion || !profilefiles.ValidID(generation.ID) {
		return apperrors.New("invalid_database", "profile generation schema or ID is invalid")
	}
	if _, err := profilefiles.ProfilePath(paths.Profiles, generation.Profile); err != nil {
		return apperrors.Wrap("invalid_database", "invalid profile generation owner", err)
	}
	if err := profilefiles.Validate(generation, db.Artifacts); err != nil {
		return err
	}
	// Canonicalize a copy of the sealed manifest's enabled specs
	// (LEG-03): a pre-1.0.1 generation may carry name==version entries
	// that cannot be rewritten in place without breaking its digest.
	// Unparseable entries pass through so EnsureProfileClosure reports
	// them through the existing invalid_config path.
	enabled := append([]string(nil), generation.Enabled...)
	for i, spec := range enabled {
		if canonical, _, err := versionpkg.CanonicalizeStoredSpec(spec); err == nil {
			enabled[i] = canonical
		}
	}
	settings := domain.Settings{ProfileName: generation.Profile, Enabled: enabled}
	// EnsureProfileClosure only reads db, so a shallow view suffices:
	// copy the two outer profile maps (never the package records) and
	// override this profile's closure/frozen in the copy. This avoids a
	// full CloneDatabase deep copy of every record per validation.
	checkDB := db
	checkDB.ProfileClosures = make(map[string]map[string]string, len(db.ProfileClosures)+1)
	for profile, closure := range db.ProfileClosures {
		checkDB.ProfileClosures[profile] = closure
	}
	checkDB.ProfileClosures[generation.Profile] = cloneStringMap(generation.Closure)
	checkDB.ProfileFrozen = make(map[string]map[string]string, len(db.ProfileFrozen)+1)
	for profile, frozen := range db.ProfileFrozen {
		checkDB.ProfileFrozen[profile] = frozen
	}
	checkDB.ProfileFrozen[generation.Profile] = cloneStringMap(generation.Frozen)
	return EnsureProfileClosure(paths, &checkDB, settings)
}
