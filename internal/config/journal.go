package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	"github.com/oversonv/snowman/internal/transaction"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

// ARCH-04: format-aware journal builders, link policy, and format
// validation live here in config (the composition root that already
// depends on transaction, profilefiles, settingsformat, and store).
// transaction keeps only generic journal mechanics and path safety;
// it receives the format knowledge below through transaction.Hooks.

// JournalHooks returns the hooks config/app/cli pass to transaction so
// the generic engine validates snowman file formats without importing
// the format packages itself.
func JournalHooks() transaction.Hooks {
	return transaction.Hooks{
		ValidateFileChange: validateJournalFileChange,
		ValidateLinkTarget: managedCommandTarget,
		ValidateJournal:    validateJournalFormat,
		SaveDatabase:       store.SaveDatabase,
		ResolveProfilePath: profilefiles.ProfilePath,
	}
}

// validateJournalFileChange is the format-specific half of file-change
// validation, moved verbatim from transaction.validateFileChange: it
// classifies the path, restricts executable mode to launchers, and
// validates non-delete content by kind.
func validateJournalFileChange(paths platform.AppPaths, change transaction.FileChange) error {
	profile, id, kind, err := profileMetadataPath(paths, change.Path)
	if err != nil {
		return err
	}
	if change.Mode == 0o755 && kind != "launcher" {
		return fmt.Errorf("executable mode is allowed only for profile launchers")
	}
	if !change.Delete {
		switch kind {
		case "profile":
			if _, err := settingsformat.ParseProfileTOML(string(change.Content)); err != nil {
				return fmt.Errorf("invalid profile content in transaction: %w", err)
			}
		case "profile-lock":
			filename := strings.TrimSpace(string(change.Content))
			path, err := profilefiles.ProfilePath(paths.Profiles, filename)
			if err != nil {
				return fmt.Errorf("invalid default profile in transaction: %w", err)
			}
			if info, statErr := os.Lstat(path); statErr != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("default profile in transaction does not exist")
			}
		case "current-profile":
			filename := strings.TrimSpace(string(change.Content))
			path, err := profilefiles.ProfilePath(paths.Profiles, filename)
			if err != nil {
				return fmt.Errorf("invalid current profile in transaction: %w", err)
			}
			if info, statErr := os.Lstat(path); statErr != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("current profile in transaction does not exist")
			}
		case "generation-pointer":
			if !profilefiles.ValidID(strings.TrimSpace(string(change.Content))) {
				return fmt.Errorf("invalid generation pointer in transaction")
			}
		case "generation-manifest":
			if err := profilefiles.ValidatePayload(change.Content, profile, id); err != nil {
				return err
			}
		case "launcher":
			if !strings.HasPrefix(string(change.Content), "#!/") || !strings.Contains(string(change.Content), "\nexec '") {
				return fmt.Errorf("invalid profile launcher content")
			}
		}
	}
	return nil
}

func profileMetadataPath(paths platform.AppPaths, path string) (profile, id, kind string, err error) {
	switch path {
	case paths.ProfilesLock:
		return "", "", "profile-lock", nil
	case paths.CurrentProfile:
		return "", "", "current-profile", nil
	}
	rel, err := filepath.Rel(paths.Profiles, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", "", "", fmt.Errorf("transaction metadata path is outside profiles")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 1 {
		filename, validateErr := profilefiles.Filename(strings.TrimSuffix(parts[0], ".toml"))
		if validateErr != nil || filename != parts[0] {
			return "", "", "", fmt.Errorf("invalid profile metadata path")
		}
		return filename, "", "profile", nil
	}
	profile, err = profilefiles.Filename(parts[0])
	if err != nil {
		return "", "", "", fmt.Errorf("invalid profile metadata path: %w", err)
	}
	if len(parts) == 2 && parts[1] == ".generation" {
		expected, pathErr := profilefiles.PointerPath(paths.Profiles, profile)
		if pathErr != nil || expected != path {
			return "", "", "", fmt.Errorf("invalid generation pointer path")
		}
		return profile, "", "generation-pointer", nil
	}
	if len(parts) == 3 && parts[1] == "generations" && strings.HasSuffix(parts[2], ".json") {
		id = strings.TrimSuffix(parts[2], ".json")
		expected, pathErr := profilefiles.ManifestPath(paths.Profiles, profile, id)
		if pathErr != nil || expected != path {
			return "", "", "", fmt.Errorf("invalid generation manifest path")
		}
		return profile, id, "generation-manifest", nil
	}
	if len(parts) == 4 && parts[1] == "launchers" {
		id = parts[2]
		if _, pathErr := profilefiles.LauncherPath(paths.Profiles, profile, id, parts[3]); pathErr != nil {
			return "", "", "", fmt.Errorf("invalid profile launcher path")
		}
		return profile, id, "launcher", nil
	}
	return "", "", "", fmt.Errorf("unsupported transaction profile metadata path")
}

// validateJournalFormat is the format-specific whole-journal validation
// moved verbatim from transaction.ValidateJournal: generation-pointer to
// manifest coherence, plus the settings/profile/current-profile singleton
// content checks.
func validateJournalFormat(paths platform.AppPaths, journal transaction.Journal) error {
	for _, change := range journal.Files {
		profile, _, kind, _ := profileMetadataPath(paths, change.Path)
		if kind != "generation-pointer" || change.Delete {
			continue
		}
		id := strings.TrimSpace(string(change.Content))
		manifestPath, pathErr := profilefiles.ManifestPath(paths.Profiles, profile, id)
		if pathErr != nil {
			return pathErr
		}
		manifestInTransaction := false
		for _, candidate := range journal.Files {
			if candidate.Path == manifestPath && !candidate.Delete {
				manifestInTransaction = true
				break
			}
		}
		if !manifestInTransaction {
			if _, readErr := profilefiles.ReadManifest(manifestPath, profile, id); readErr != nil {
				return fmt.Errorf("generation pointer references an unavailable manifest: %w", readErr)
			}
		}
	}
	if journal.SettingsChanged {
		settings, err := settingsformat.ParseSettingsTOML(string(journal.SettingsContent))
		if err != nil {
			return fmt.Errorf("invalid settings content in transaction: %w", err)
		}
		if err := settingsformat.NormalizeSettings(&settings); err != nil {
			return fmt.Errorf("invalid settings content in transaction: %w", err)
		}
	}
	if journal.ProfileChanged {
		_, err := profilefiles.ProfilePath(paths.Profiles, journal.ProfileName)
		if err != nil {
			return fmt.Errorf("invalid profile in transaction: %w", err)
		}
		if _, err := settingsformat.ParseProfileTOML(string(journal.ProfileContent)); err != nil {
			return fmt.Errorf("invalid profile content in transaction: %w", err)
		}
	}
	if journal.CurrentProfileChanged {
		filename := strings.TrimSpace(string(journal.CurrentProfileContent))
		path, err := profilefiles.ProfilePath(paths.Profiles, filename)
		if err != nil {
			return fmt.Errorf("invalid current profile in transaction: %w", err)
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("current profile in transaction does not exist")
		}
	}
	return nil
}

// ManagedCommandTargetWithLegacy is the legacy (pre-/snow root)
// command-target recognition, isolated here; removal only at a major version.
func ManagedCommandTargetWithLegacy(paths platform.AppPaths, command, target string) bool {
	if managedCommandTarget(paths, command, target) {
		return true
	}
	if paths.LegacyRoot == "" {
		return false
	}
	legacyPaths := paths
	legacyPaths.Root = paths.LegacyRoot
	legacyPaths.Store = filepath.Join(paths.LegacyRoot, "store")
	legacyPaths.Profiles = filepath.Join(paths.LegacyRoot, "profiles")
	return managedCommandTarget(legacyPaths, command, target)
}

func BuildLinkChanges(paths platform.AppPaths, oldDB, newDB domain.Database, oldSettings, newSettings domain.Settings) ([]transaction.Link, error) {
	return buildLinkChanges(paths, oldDB, newDB, oldSettings, newSettings, false)
}

// BuildLinkChangesRepairTolerant is BuildLinkChanges with a lenient
// NEW-side link map (first claimant wins, collisions ignored). Only
// commitPackagePlan's repair-progress path (collisions.go) may use
// it, after validation has established the commit strictly reduces
// the pre-existing collision owners per path; every other caller
// keeps the strict new side.
func BuildLinkChangesRepairTolerant(paths platform.AppPaths, oldDB, newDB domain.Database, oldSettings, newSettings domain.Settings) ([]transaction.Link, error) {
	return buildLinkChanges(paths, oldDB, newDB, oldSettings, newSettings, true)
}

func buildLinkChanges(paths platform.AppPaths, oldDB, newDB domain.Database, oldSettings, newSettings domain.Settings, lenientNew bool) ([]transaction.Link, error) {
	oldPackages := store.PackagesForProfile(oldDB, oldSettings.ProfileName)
	// PROFILE-P3: the OLD map is computed leniently (first claimant
	// wins, collisions ignored) so a commit that repairs a legacy
	// colliding closure — e.g. removing one collider, allowed by
	// validatePlanLinkCollisions' repair-progress rule — can compute
	// its link diff. The NEW map stays strict unless lenientNew
	// (repair-tolerant caller, see BuildLinkChangesRepairTolerant).
	oldLinks, err := packageLinkMapFromPackagesLenient(paths, oldPackages, oldSettings)
	if err != nil {
		return nil, err
	}
	var newLinks map[string]string
	if linkPackagesReusable(oldDB, newDB, oldSettings.ProfileName, newSettings.ProfileName) {
		// PackagesForProfile is a pure function of the profile closure and
		// the artifacts it references; when those and every field the link
		// map reads (Name for its filter, Version, Dir, Entrypoints) are
		// equal across old/new DBs, the old packages map yields the same
		// link map inputs as rebuilding it for newDB (PERF-14). When the
		// settings fields the link map reads are also equal, the link maps
		// themselves are identical.
		if oldSettings.ProfileName == newSettings.ProfileName &&
			oldSettings.GenerationID == newSettings.GenerationID &&
			equalStrings(oldSettings.Enabled, newSettings.Enabled) {
			newLinks = oldLinks
		} else {
			if lenientNew {
				newLinks, err = packageLinkMapFromPackagesLenient(paths, oldPackages, newSettings)
			} else {
				newLinks, err = packageLinkMapFromPackages(paths, oldPackages, newSettings)
			}
			if err != nil {
				return nil, err
			}
		}
	} else {
		if lenientNew {
			newLinks, err = packageLinkMapFromPackagesLenient(paths, store.PackagesForProfile(newDB, newSettings.ProfileName), newSettings)
		} else {
			newLinks, err = PackageLinkMap(paths, newDB, newSettings)
		}
		if err != nil {
			return nil, err
		}
	}
	all := map[string]bool{}
	for name := range oldLinks {
		all[name] = true
	}
	for name := range newLinks {
		all[name] = true
	}
	// Include stale links created by older Snowman versions, which published
	// every installed package regardless of settings.enabled. This scan is
	// load-bearing (PERF-14): it is the only source of managed-target-shaped
	// names present in Bin but in neither link map, i.e. orphan detection.
	// Its per-entry results are cached below so the candidate loop does not
	// Lstat+Readlink (and re-validate the target) a second time.
	type binEntry struct {
		symlink bool
		target  string
		managed bool
	}
	scanned := map[string]binEntry{}
	entries, readDirErr := os.ReadDir(paths.Bin)
	if readDirErr != nil && !os.IsNotExist(readDirErr) {
		return nil, readDirErr
	}
	for _, entry := range entries {
		path := filepath.Join(paths.Bin, entry.Name())
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return nil, statErr
		}
		if info.Mode()&os.ModeSymlink == 0 {
			scanned[entry.Name()] = binEntry{}
			continue
		}
		target, linkErr := os.Readlink(path)
		if linkErr != nil {
			return nil, linkErr
		}
		managed := filepath.IsAbs(target) && ManagedCommandTargetWithLegacy(paths, "", target)
		scanned[entry.Name()] = binEntry{symlink: true, target: target, managed: managed}
		if managed {
			all[entry.Name()] = true
		}
	}

	changes := make([]transaction.Link, 0, len(all))
	for name := range all {
		oldExpected := oldLinks[name]
		newTarget := newLinks[name]
		entry, wasScanned := scanned[name]
		var current string
		managed := false
		if wasScanned {
			if !entry.symlink {
				// Exactly transaction.ReadLink's outcome for a
				// non-symlink at this path.
				return nil, apperrors.New("binary_conflict", filepath.Base(filepath.Join(paths.Bin, name)))
			}
			current = entry.target
			managed = entry.managed
		} else {
			currentTarget, readErr := transaction.ReadLink(filepath.Join(paths.Bin, name))
			if readErr != nil {
				return nil, readErr
			}
			current = currentTarget
			managed = filepath.IsAbs(current) && ManagedCommandTargetWithLegacy(paths, "", current)
		}
		if current != "" && current != oldExpected {
			if !managed {
				if newTarget != "" {
					return nil, apperrors.New("binary_conflict", name)
				}
				continue
			}
		}
		if current != newTarget {
			changes = append(changes, transaction.Link{Name: name, OldTarget: current, NewTarget: newTarget})
		}
	}
	// Names are unique (keys of `all`), so this total order needs no stable
	// tie-breaking; output is deterministic.
	sort.Slice(changes, func(i, j int) bool { return changes[i].Name < changes[j].Name })
	return changes, nil
}

// linkPackagesReusable reports whether PackagesForProfile(newDB,
// newProfile) would produce a packages map whose link-relevant fields are
// identical to PackagesForProfile(oldDB, oldProfile)'s. PackagesForProfile
// depends only on the profile's closure (name→artifactID) and, per closure
// entry, the referenced artifact record (missing→skip, Name normalized
// filter→skip). The link map in turn reads only Name (via that filter),
// Version, Dir, and Entrypoints from each package, so equality of those
// fields for every closure-referenced artifact is sufficient.
func linkPackagesReusable(oldDB, newDB domain.Database, oldProfile, newProfile string) bool {
	if oldProfile != newProfile {
		return false
	}
	oldClosure := oldDB.ProfileClosures[oldProfile]
	newClosure := newDB.ProfileClosures[newProfile]
	if len(oldClosure) != len(newClosure) {
		return false
	}
	for name, oldID := range oldClosure {
		newID, ok := newClosure[name]
		if !ok || newID != oldID {
			return false
		}
		oldPkg, oldExists := oldDB.Artifacts[oldID]
		newPkg, newExists := newDB.Artifacts[newID]
		if oldExists != newExists {
			return false
		}
		if !oldExists {
			continue
		}
		if oldPkg.Name != newPkg.Name || oldPkg.Version != newPkg.Version ||
			oldPkg.Dir != newPkg.Dir || !equalStrings(oldPkg.Entrypoints, newPkg.Entrypoints) {
			return false
		}
	}
	return true
}

func equalStrings(a, b []string) bool {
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

func PackageLinkMap(paths platform.AppPaths, db domain.Database, settings domain.Settings) (map[string]string, error) {
	return packageLinkMapFromPackages(paths, store.PackagesForProfile(db, settings.ProfileName), settings)
}

// LinkCollision is one destination path (a bin/<name> link — the only
// shared destination payload files ever map to; store payloads are
// namespaced per package under Store/<pkgDir>/payload) claimed by two
// or more different packages in a profile closure.
type LinkCollision struct {
	Path       string   // "bin/<binaryName>"
	BinaryName string   // base name of the destination
	Packages   []string // owning name#version specs, sorted, deduplicated
}

// Detail renders the collision for an error detail string.
func (c LinkCollision) Detail() string {
	return c.Path + " owned by " + strings.Join(c.Packages, ", ")
}

// LinkCollisions computes destination-path collisions for a profile
// closure using exactly the link-map computation the commit applies
// (settings.Enabled ∩ installed closure, entrypoints under
// payload/bin/). It is the single source of truth for PROFILE-P3
// collision detection: PackageLinkMap builds its map from the same
// walk and refuses the first collision found here. Directories are
// never destinations (only entrypoint files become bin links), and a
// package claiming a bin name twice internally is not a collision.
func LinkCollisions(paths platform.AppPaths, db domain.Database, settings domain.Settings) ([]LinkCollision, error) {
	_, collisions, err := linkMapFromPackages(paths, store.PackagesForProfile(db, settings.ProfileName), settings)
	return collisions, err
}

// packageLinkMapFromPackagesLenient is the old-side variant used by
// BuildLinkChanges: collisions in the pre-commit closure do not fail
// the diff (first claimant wins, as linkMapFromPackages records).
func packageLinkMapFromPackagesLenient(paths platform.AppPaths, packages map[string]domain.InstalledPackage, settings domain.Settings) (map[string]string, error) {
	result, _, err := linkMapFromPackages(paths, packages, settings)
	return result, err
}

func packageLinkMapFromPackages(paths platform.AppPaths, packages map[string]domain.InstalledPackage, settings domain.Settings) (map[string]string, error) {
	result, collisions, err := linkMapFromPackages(paths, packages, settings)
	if err != nil {
		return nil, err
	}
	if len(collisions) > 0 {
		return nil, apperrors.New("binary_conflict", collisions[0].Detail())
	}
	return result, nil
}

func linkMapFromPackages(paths platform.AppPaths, packages map[string]domain.InstalledPackage, settings domain.Settings) (map[string]string, []LinkCollision, error) {
	result := map[string]string{}
	owners := map[string]string{} // binaryName -> name#version of first claimant
	collisionPackages := map[string]map[string]bool{}
	for _, spec := range settings.Enabled {
		name, version, err := pkgversion.ParseStoredPackageVersion(spec)
		if err != nil {
			return nil, nil, apperrors.New("invalid_config", "enabled entry must be name#version: "+spec)
		}
		pkg, installed := packages[pkgversion.NormalizePackageName(name)]
		if !installed || !pkgversion.Equal(pkg.Version, version) {
			continue
		}
		owner := pkgversion.FormatPackageVersion(pkg.Name, pkg.Version)
		for _, entry := range pkg.Entrypoints {
			clean := filepath.ToSlash(entry)
			if !strings.HasPrefix(clean, "payload/bin/") {
				return nil, nil, fmt.Errorf("invalid entrypoint in database: %s", entry)
			}
			binaryName := filepath.Base(clean)
			target := filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(clean))
			if settings.GenerationID != "" {
				target, err = profilefiles.LauncherPath(paths.Profiles, settings.ProfileName, settings.GenerationID, binaryName)
				if err != nil {
					return nil, nil, err
				}
			}
			if previousOwner, claimed := owners[binaryName]; claimed {
				if previousOwner != owner {
					set := collisionPackages[binaryName]
					if set == nil {
						set = map[string]bool{previousOwner: true}
						collisionPackages[binaryName] = set
					}
					set[owner] = true
				}
				// First claimant wins the map entry; a same-package
				// duplicate claim is not a collision (PROFILE-P3).
				continue
			}
			owners[binaryName] = owner
			result[binaryName] = target
		}
	}
	if len(collisionPackages) == 0 {
		return result, nil, nil
	}
	collisions := make([]LinkCollision, 0, len(collisionPackages))
	for binaryName, set := range collisionPackages {
		ownersList := make([]string, 0, len(set))
		for owner := range set {
			ownersList = append(ownersList, owner)
		}
		sort.Strings(ownersList)
		collisions = append(collisions, LinkCollision{
			Path:       "bin/" + binaryName,
			BinaryName: binaryName,
			Packages:   ownersList,
		})
	}
	sort.Slice(collisions, func(i, j int) bool { return collisions[i].BinaryName < collisions[j].BinaryName })
	return result, collisions, nil
}

func managedCommandTarget(paths platform.AppPaths, command, target string) bool {
	if command != "" && (filepath.Base(command) != command || strings.ContainsAny(command, `/\\`) || command == "." || command == "..") {
		return false
	}
	if platform.PathWithin(paths.Store, target) {
		rel, err := filepath.Rel(paths.Store, target)
		if err != nil {
			return false
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 4 || !store.SafeStoreDirectoryName(parts[0]) || parts[1] != "payload" || parts[2] != "bin" || (command != "" && parts[len(parts)-1] != command) || !platform.SafeArchivePath(filepath.ToSlash(filepath.Join(parts[1:]...))) {
			return false
		}
		if info, statErr := os.Lstat(target); statErr == nil {
			return !info.IsDir()
		} else if !os.IsNotExist(statErr) {
			return false
		}
		return true
	}
	rel, err := filepath.Rel(paths.Profiles, target)
	if err != nil || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || rel == ".." {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 4 || parts[1] != "launchers" || (command != "" && parts[3] != command) {
		return false
	}
	returnTarget, pathErr := profilefiles.LauncherPath(paths.Profiles, parts[0]+".toml", parts[2], parts[3])
	return pathErr == nil && returnTarget == target
}

// GenerationPointerChange captures a change of the current-generation
// pointer file for profile to generation id.
func GenerationPointerChange(paths platform.AppPaths, profile, id string) (transaction.FileChange, error) {
	path, err := profilefiles.PointerPath(paths.Profiles, profile)
	if err != nil {
		return transaction.FileChange{}, err
	}
	if !profilefiles.ValidID(id) {
		return transaction.FileChange{}, apperrors.New("invalid_config", "invalid profile generation ID")
	}
	return transaction.CaptureFileChange(path, []byte(id+"\n"), 0o600, false)
}

// GenerationManifestChange captures creation of the manifest file for
// generation, which must not already exist.
func GenerationManifestChange(paths platform.AppPaths, generation domain.ProfileGeneration) (transaction.FileChange, error) {
	path, err := profilefiles.ManifestPath(paths.Profiles, generation.Profile, generation.ID)
	if err != nil {
		return transaction.FileChange{}, err
	}
	if _, err := os.Lstat(path); err == nil {
		return transaction.FileChange{}, apperrors.New("invalid_database", "profile generation ID already exists")
	} else if !os.IsNotExist(err) {
		return transaction.FileChange{}, apperrors.Wrap("io_error", "check profile generation path", err)
	}
	content, err := profilefiles.Encode(generation)
	if err != nil {
		return transaction.FileChange{}, err
	}
	return transaction.CaptureFileChange(path, content, 0o644, false)
}
