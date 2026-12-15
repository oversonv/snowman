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

func MigrateLegacyCommandLinks(paths platform.AppPaths, db domain.Database, settings domain.Settings) error {
	desired, err := config.PackageLinkMap(paths, db, settings)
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
