package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/console"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/profilefiles"
	versionpkg "github.com/oversonv/snowman/internal/version"
)

// Derived-database support (Phase 3, findings #4/#8): store.json is a
// cache, not the source of truth. The source of truth is the sealed
// generation manifests (per profile: Enabled, Closure name->Dir,
// Frozen, FrozenGlobal registry snapshot, Channels snapshot) plus the
// artifact directories on disk (package.toml + checksums.sha256 +
// payload tree). This file reconstructs the Database view from those
// sources when the cache is missing or corrupt, and reconciles a
// valid cache against current generations (manifest-wins closures;
// frozen filtered by the newest sealed global snapshot).
//
// Fields a rebuild cannot recover (not recorded in manifests or
// package.toml): InstalledPackage.Source (resolution preference
// degrades to channel order — every consumer guards Source != ""),
// Description, Size, Provides, and the stored Architecture value
// (install-time conversion drops it too). The cache-present path
// preserves records verbatim, so these losses apply only on rebuild.

// inspectStoredArtifact reconstructs an InstalledPackage from a store
// artifact directory. It cross-checks the directory identity
// (PackageDirectory layout) and the payload/checksum file set shape,
// but does NOT hash payload contents — content verification remains
// VerifyStoredPackage's job on the strict closure paths.
func inspectStoredArtifact(storePath, dir string) (domain.InstalledPackage, error) {
	if !SafeStoreDirectoryName(dir) {
		return domain.InstalledPackage{}, fmt.Errorf("invalid store directory %q", dir)
	}
	root := filepath.Join(storePath, dir)
	info, err := os.Lstat(root)
	if err != nil {
		return domain.InstalledPackage{}, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return domain.InstalledPackage{}, fmt.Errorf("stored package path %q is not a real directory", dir)
	}
	metadataRaw, err := os.ReadFile(filepath.Join(root, "package.toml"))
	if err != nil {
		return domain.InstalledPackage{}, err
	}
	manifest, err := ParsePackageTOML(metadataRaw)
	if err != nil {
		return domain.InstalledPackage{}, err
	}
	checksumsRaw, err := os.ReadFile(filepath.Join(root, "checksums.sha256"))
	if err != nil {
		return domain.InstalledPackage{}, err
	}
	manifestSum := sha256.Sum256(metadataRaw)
	checksumsSum := sha256.Sum256(checksumsRaw)

	// Hash identity: PackageDirectory(hash, name, version) is
	// "<hash>-<normalized name>-<sanitized version>". A well-formed
	// modern Dir starts with a 64-hex hash; recover it and verify the
	// full layout. Anything else is treated as a legacy Dir (pre-
	// hash-addressing records): hash = prefix before the first "-",
	// Source="legacy", mirroring the flat legacy loader.
	hash := ""
	legacy := true
	if len(dir) > 65 && dir[64] == '-' && isSHA256(dir[:64]) {
		candidate := dir[:64]
		if PackageDirectory(candidate, manifest.Name, manifest.Version) == dir {
			hash = candidate
			legacy = false
		}
	}
	source := ""
	if legacy {
		hash, _, _ = strings.Cut(dir, "-")
		source = "legacy"
	}

	// Files/Modes mirror artifact inspection: payload/* entries plus
	// package.toml and checksums.sha256, sorted. Declared maintainer
	// scripts live on disk too but are accounted separately by
	// VerifyStoredPackage, exactly as for install-time records.
	files := []string{"checksums.sha256", "package.toml"}
	modes := map[string]uint32{}
	walkErr := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root || entry.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		switch {
		case relSlash == "package.toml" || relSlash == "checksums.sha256":
			return nil
		case strings.HasPrefix(relSlash, "maintainer/"):
			return nil
		case strings.HasPrefix(relSlash, "payload/"):
			fileInfo, statErr := entry.Info()
			if statErr != nil {
				return statErr
			}
			// DirEntry.Info follows symlinks' target info via Lstat
			// semantics of os.Lstat here: use Lstat for mode accuracy.
			if lst, lstErr := os.Lstat(path); lstErr == nil {
				fileInfo = lst
			}
			if fileInfo.Mode()&os.ModeSymlink != 0 {
				modes[relSlash] = uint32(os.ModeSymlink)
			} else if fileInfo.Mode().IsRegular() {
				modes[relSlash] = uint32(fileInfo.Mode().Perm())
			} else {
				return fmt.Errorf("stored payload contains an unsupported file type: %s", relSlash)
			}
			files = append(files, relSlash)
			return nil
		default:
			return fmt.Errorf("stored package contains an unaccounted file: %s", relSlash)
		}
	})
	if walkErr != nil {
		return domain.InstalledPackage{}, walkErr
	}
	sort.Strings(files)

	return domain.InstalledPackage{
		Name: manifest.Name, Version: manifest.Version,
		Hash: hash, ManifestHash: hex.EncodeToString(manifestSum[:]),
		ChecksumsHash: hex.EncodeToString(checksumsSum[:]),
		Dir:           dir, Source: source,
		Dependencies: append([]string{}, manifest.Dependencies...),
		Files:        files, Entrypoints: append([]string{}, manifest.Entrypoints...),
		MaintainerScripts: append([]string{}, manifest.MaintainerScripts...),
		Modes:             modes,
	}, nil
}

// derivedView holds the generation-derived pieces of the database.
type derivedView struct {
	present bool
	// closures/frozen per profile filename, from CURRENT generations.
	closures map[string]map[string]string
	frozen   map[string]map[string]string
	// referencedDirs: every artifact Dir referenced by any retained
	// generation (closure key = normalized package name hint).
	referenced map[string]string // dir -> closure name (first seen)
	// sorted profile filenames for deterministic union order.
	profiles []string
	// globalFrozen is the newest sealed global freeze registry
	// snapshot among current generations (DERIVED-DB M-1), selected
	// by (CreatedAt, profile, ID) maximum for determinism. B9 Seq is
	// per-profile only — there is no cross-profile sequence — so this
	// cross-profile pick keeps CreatedAt ordering (digest IDs only
	// change the final tiebreak). Valid
	// only when hasGlobalSnapshot; absent everywhere (legacy cohort)
	// derivation falls back to the union of per-profile Frozen pins.
	globalFrozen      map[string]string
	hasGlobalSnapshot bool
}

// filterFrozenByGlobal drops per-profile pins that a later sealed
// global registry no longer carries (total unfreeze performed from
// another profile reseals only that profile's generation; without
// this filter the pin would resurrect from this profile's older
// generation on rebuild).
func filterFrozenByGlobal(frozen, global map[string]string) map[string]string {
	filtered := map[string]string{}
	for name, pinned := range frozen {
		if current, ok := global[versionpkg.NormalizePackageName(name)]; ok && versionpkg.Equal(current, pinned) {
			filtered[name] = pinned
		}
	}
	return filtered
}

// generationDerivedView scans retained generation manifests. A missing
// profiles directory yields present=false with empty maps.
func generationDerivedView(profilesDir string) (derivedView, error) {
	view := derivedView{
		closures:   map[string]map[string]string{},
		frozen:     map[string]map[string]string{},
		referenced: map[string]string{},
	}
	generationsByProfile, currentByProfile, err := profilefiles.ListAll(profilesDir)
	if err != nil {
		return view, err
	}
	if len(generationsByProfile) == 0 {
		return view, nil
	}
	view.present = true
	var bestSnapshotTime time.Time
	var bestSnapshotProfile, bestSnapshotID string
	for profile, generations := range generationsByProfile {
		view.profiles = append(view.profiles, profile)
		for _, generation := range generations {
			for name, dir := range generation.Closure {
				if _, ok := view.referenced[dir]; !ok {
					view.referenced[dir] = name
				}
			}
			if generation.ID == currentByProfile[profile] {
				view.closures[profile] = cloneStringMap(generation.Closure)
				frozen := cloneStringMap(generation.Frozen)
				if frozen == nil {
					frozen = map[string]string{}
				}
				view.frozen[profile] = frozen
				// DERIVED-DB M-1: track the newest sealed global
				// registry snapshot among CURRENT generations.
				// Snapshots are cumulative registry states sealed
				// at commit time, so the newest one is the exact
				// registry as of the last freeze-affecting commit
				// (or any later commit, which reseals it verbatim).
				if generation.FrozenGlobal != nil {
					newer := generation.CreatedAt.After(bestSnapshotTime) ||
						(generation.CreatedAt.Equal(bestSnapshotTime) &&
							(profile > bestSnapshotProfile ||
								(profile == bestSnapshotProfile && generation.ID > bestSnapshotID)))
					if !view.hasGlobalSnapshot || newer {
						view.hasGlobalSnapshot = true
						view.globalFrozen = cloneStringMap(*generation.FrozenGlobal)
						if view.globalFrozen == nil {
							view.globalFrozen = map[string]string{}
						}
						bestSnapshotTime = generation.CreatedAt
						bestSnapshotProfile = profile
						bestSnapshotID = generation.ID
					}
				}
			}
		}
	}
	sort.Strings(view.profiles)
	return view, nil
}

// supplementFromGenerations reconciles a valid cache against the
// generation manifests (DERIVED-DB should-fix #2, manifest-wins):
// ProfileClosures always come from the current generation when one
// exists, so a present-but-stale cache closure can no longer mask
// the sealed state. ProfileFrozen likewise comes from the current
// generation filtered by the newest sealed global registry when a
// global snapshot exists; in the legacy cohort (no snapshots) a
// cache frozen entry wins when present and is filled from the
// generation only when absent. Generation-referenced artifacts
// missing from the cache are reconstructed from disk when possible.
// Failures to inspect a missing artifact are skipped — the strict
// closure paths still report the missing/corrupt artifact exactly as
// before (the cache record, or its absence, is not this layer's error
// to invent).
func supplementFromGenerations(db *domain.Database, storePath string, view derivedView) {
	if !view.present {
		return
	}
	if db.ProfileClosures == nil {
		db.ProfileClosures = map[string]map[string]string{}
	}
	if db.ProfileFrozen == nil {
		db.ProfileFrozen = map[string]map[string]string{}
	}
	if db.Artifacts == nil {
		db.Artifacts = map[string]domain.InstalledPackage{}
	}
	for _, profile := range view.profiles {
		if closure, has := view.closures[profile]; has {
			db.ProfileClosures[profile] = cloneStringMap(closure)
		}
		if frozen, has := view.frozen[profile]; has {
			if view.hasGlobalSnapshot {
				db.ProfileFrozen[profile] = filterFrozenByGlobal(frozen, view.globalFrozen)
			} else if _, ok := db.ProfileFrozen[profile]; !ok {
				db.ProfileFrozen[profile] = cloneStringMap(frozen)
			}
		}
	}
	dirs := make([]string, 0, len(view.referenced))
	for dir := range view.referenced {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		if _, exists := db.Artifacts[dir]; exists {
			continue
		}
		if pkg, err := inspectStoredArtifact(storePath, dir); err == nil {
			if versionpkg.NormalizePackageName(pkg.Name) == versionpkg.NormalizePackageName(view.referenced[dir]) {
				db.Artifacts[dir] = pkg
			}
		}
	}
}

// rebuildDatabaseFromGenerations builds a Database view from scratch:
// current-generation closures/frozen per profile, the global frozen
// registry from the newest sealed snapshot when one exists
// (DERIVED-DB M-1; per-profile pins filtered against it so total
// unfreezes from another profile cannot resurrect), else the legacy
// union of current generations' frozen pins (sorted profile order,
// first pin wins on conflict), and artifacts
// reconstructed from every generation-referenced Dir plus a scan of
// the store directory. A generation-referenced Dir that cannot be
// inspected is fatal (store_corrupt): the cache that might have
// carried its record is gone, and silently dropping a retained
// generation's artifact would be a worse lie than refusing to load.
// Unreferenced store dirs that fail inspection are skipped (they are
// garbage-collection fodder, never part of the database view today).
func rebuildDatabaseFromGenerations(storePath, profilesDir string, view derivedView) (domain.Database, error) {
	db := EmptyDatabase()
	if view.hasGlobalSnapshot {
		db.FrozenPackages = cloneStringMap(view.globalFrozen)
		if db.FrozenPackages == nil {
			db.FrozenPackages = map[string]string{}
		}
	}
	for _, profile := range view.profiles {
		if closure, ok := view.closures[profile]; ok {
			db.ProfileClosures[profile] = cloneStringMap(closure)
		}
		if frozen, ok := view.frozen[profile]; ok {
			if view.hasGlobalSnapshot {
				db.ProfileFrozen[profile] = filterFrozenByGlobal(frozen, view.globalFrozen)
			} else {
				db.ProfileFrozen[profile] = cloneStringMap(frozen)
			}
		}
		if !view.hasGlobalSnapshot {
			for name, version := range view.frozen[profile] {
				key := versionpkg.NormalizePackageName(name)
				if _, exists := db.FrozenPackages[key]; !exists {
					db.FrozenPackages[key] = version
				}
			}
		}
	}
	dirs := make([]string, 0, len(view.referenced))
	for dir := range view.referenced {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		pkg, err := inspectStoredArtifact(storePath, dir)
		if err != nil {
			return domain.Database{}, apperrors.Wrap("store_corrupt",
				fmt.Sprintf("rebuild database: generation references artifact %s (%s)", view.referenced[dir], dir), err)
		}
		if versionpkg.NormalizePackageName(pkg.Name) != versionpkg.NormalizePackageName(view.referenced[dir]) {
			return domain.Database{}, apperrors.New("invalid_database",
				fmt.Sprintf("rebuild database: artifact %s is package %q, generation closure names %q", dir, pkg.Name, view.referenced[dir]))
		}
		db.Artifacts[dir] = pkg
	}
	if entries, err := os.ReadDir(storePath); err == nil {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		for _, dir := range names {
			if _, exists := db.Artifacts[dir]; exists {
				continue
			}
			if pkg, err := inspectStoredArtifact(storePath, dir); err == nil {
				db.Artifacts[dir] = pkg
			}
		}
	}
	return db, nil
}

// warnRebuild reports a cache rebuild on stderr. LoadDatabase has no
// context/logger plumbing; a single stderr line is the user-visible
// signal that an existing store.json was corrupt and the view was
// derived instead.
func warnRebuild(path, reason string) {
	console.RenderWarningTree(os.Stderr,
		fmt.Sprintf("store database %s is corrupt (%s); rebuilt cache from generation manifests and store artifacts", path, reason),
		"", "", console.ColorsEnabled(os.Stderr))
}
