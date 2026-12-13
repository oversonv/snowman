package transaction

import (
	"path/filepath"

	"github.com/oversonv/snowman/internal/platform"
)

// Legacy (pre-/snow root) command-target recognition, isolated here;
// removal only at a major version.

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
