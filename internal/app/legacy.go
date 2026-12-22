package app

import (
	"os"
	"path/filepath"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/transaction"
)

// Legacy command-link migration, isolated here; removal only at a major version.

// LegacyLayoutPresent reports the legacy layout locations that still need
// the root/command-link migration above (LEG-04 sunset detector). It is
// strictly read-only (Lstat/ReadDir/Readlink only) and best-effort: an
// unreadable legacy directory is skipped, never an error, so that warning
// about a legacy layout can never fail a read-only command. The read-only
// CLI path uses it to emit the deprecation warning: after any qualifying
// writable run the legacy layout is gone (root renamed, links removed), so
// a non-empty result means the user has only run read-only commands since
// the move and would otherwise never learn the migration is pending.
// Removal of the whole legacy layout is scheduled for the next major
// version, mirroring LEG-01 (legacy settings.toml) and LEG-03.
//
// Reported locations:
//   - LegacyRoot (Linux root only): ~/snow still present beside /snow —
//     AcquirePathsLock would rename it on the next writable run.
//   - LegacyBin (/snow/bin for root, ~/snow/bin otherwise): a source != the
//     current Bin holding at least one Snowman-managed symlink (same
//     recognition MigrateLegacyCommandLinks applies).
//   - LegacyLocalBin (~/.local/bin, root only): a source != the current Bin
//     holding a managed symlink aimed at the LEGACY root's store/profiles.
//     The legacy-target restriction avoids a false positive for the
//     PrepareWritablePaths fallback, where ~/.local/bin legitimately IS the
//     current Bin for writable runs and holds current-target links.
func LegacyLayoutPresent(paths platform.AppPaths) []string {
	present := []string{}
	seen := map[string]bool{}
	add := func(dir string) {
		key := filepath.Clean(dir)
		if dir != "" && !seen[key] {
			seen[key] = true
			present = append(present, dir)
		}
	}
	if paths.LegacyRoot != "" && filepath.Clean(paths.LegacyRoot) != filepath.Clean(paths.Root) {
		if _, err := os.Lstat(paths.LegacyRoot); err == nil {
			add(paths.LegacyRoot)
		}
	}
	legacyPaths := paths
	legacyPaths.LegacyRoot = ""
	if paths.LegacyRoot != "" {
		legacyPaths.Root = paths.LegacyRoot
		legacyPaths.Store = filepath.Join(paths.LegacyRoot, "store")
		legacyPaths.Profiles = filepath.Join(paths.LegacyRoot, "profiles")
	}
	if legacyBinHasManagedLink(paths, paths.LegacyBin, legacyPaths, false) {
		add(paths.LegacyBin)
	}
	if legacyBinHasManagedLink(paths, paths.LegacyLocalBin, legacyPaths, true) {
		add(paths.LegacyLocalBin)
	}
	return present
}

// legacyBinHasManagedLink reports whether dir (a legacy bin source other
// than the current Bin) contains a Snowman-managed symlink. With
// legacyTargetOnly, only links aimed at the legacy root's store/profiles
// count; otherwise links managed under the current paths count too.
func legacyBinHasManagedLink(paths platform.AppPaths, dir string, legacyPaths platform.AppPaths, legacyTargetOnly bool) bool {
	if dir == "" || filepath.Clean(dir) == filepath.Clean(paths.Bin) {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		info, statErr := os.Lstat(filepath.Join(dir, entry.Name()))
		if statErr != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, linkErr := os.Readlink(filepath.Join(dir, entry.Name()))
		if linkErr != nil || !filepath.IsAbs(target) {
			continue
		}
		if legacyTargetOnly {
			if config.ManagedCommandTargetWithLegacy(legacyPaths, "", target) {
				return true
			}
			continue
		}
		if config.ManagedCommandTargetWithLegacy(paths, "", target) {
			return true
		}
	}
	return false
}

func MigrateLegacyCommandLinks(paths platform.AppPaths, db domain.Database, settings domain.Settings) error {
	desired, err := config.PackageLinkMap(paths, db, generationEffectiveSettings(paths, settings))
	if err != nil {
		return err
	}
	type legacyBinSource struct {
		dir   string
		paths platform.AppPaths
	}
	oldPaths := paths
	if paths.LegacyRoot != "" {
		oldPaths.Root = paths.LegacyRoot
		oldPaths.Store = filepath.Join(paths.LegacyRoot, "store")
		oldPaths.Profiles = filepath.Join(paths.LegacyRoot, "profiles")
	}
	sources := []legacyBinSource{{dir: paths.LegacyBin, paths: oldPaths}}
	if paths.LegacyLocalBin != "" {
		sources = append(sources, legacyBinSource{dir: paths.LegacyLocalBin, paths: oldPaths})
	}
	seen := map[string]bool{}
	for _, source := range sources {
		if source.dir == "" || filepath.Clean(source.dir) == filepath.Clean(paths.Bin) || seen[filepath.Clean(source.dir)] {
			continue
		}
		seen[filepath.Clean(source.dir)] = true
		entries, readErr := os.ReadDir(source.dir)
		if os.IsNotExist(readErr) {
			continue
		}
		if readErr != nil {
			return readErr
		}
		for _, entry := range entries {
			oldPath := filepath.Join(source.dir, entry.Name())
			info, statErr := os.Lstat(oldPath)
			if os.IsNotExist(statErr) {
				continue
			}
			if statErr != nil {
				return statErr
			}
			if info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			oldTarget, linkErr := os.Readlink(oldPath)
			if linkErr != nil {
				return linkErr
			}
			if !filepath.IsAbs(oldTarget) || !config.ManagedCommandTargetWithLegacy(paths, "", oldTarget) {
				continue
			}
			if target := desired[entry.Name()]; target != "" {
				if err := platform.EnsureDirectory(paths.Bin, 0o755); err != nil {
					return err
				}
				current, readErr := transaction.ReadLink(filepath.Join(paths.Bin, entry.Name()))
				if readErr != nil {
					return readErr
				}
				if current != "" && current != target && !config.ManagedCommandTargetWithLegacy(paths, "", current) {
					return apperrors.New("binary_conflict", entry.Name())
				}
				if current != target {
					if err := platform.AtomicSymlink(target, filepath.Join(paths.Bin, entry.Name())); err != nil {
						return err
					}
				}
			}
			if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
				return err
			}
			if err := platform.SyncDirectory(source.dir); err != nil {
				return err
			}
		}
	}
	return ReconcileCommandLinks(paths, db, settings)
}
