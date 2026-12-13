package app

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
	"github.com/oversonv/snowman/internal/store"
	"github.com/oversonv/snowman/internal/transaction"
	gversion "github.com/oversonv/snowman/internal/version"
)

func ProfileLauncherPath(paths platform.AppPaths, profile, generation, command string) (string, error) {
	return profilefiles.LauncherPath(paths.Profiles, profile, generation, command)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func packageRuntimeLibraries(paths platform.AppPaths, packages map[string]domain.InstalledPackage) []string {
	set := map[string]bool{}
	for _, pkg := range packages {
		for _, file := range pkg.Files {
			clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(file)))
			base := filepath.Base(clean)
			if !strings.HasPrefix(clean, "payload/") || !(strings.Contains(base, ".so.") || strings.HasSuffix(base, ".so")) {
				continue
			}
			dir := filepath.Join(paths.Store, pkg.Dir, filepath.Dir(filepath.FromSlash(clean)))
			if strings.ContainsRune(dir, ':') {
				continue
			}
			set[dir] = true
		}
	}
	result := make([]string, 0, len(set))
	for dir := range set {
		result = append(result, dir)
	}
	sort.Strings(result)
	return result
}

func androidSystemLibraryDir() string {
	switch platform.GOARCH {
	case "arm64", "amd64":
		return "/system/lib64"
	default:
		return "/system/lib"
	}
}

func launcherContent(executable string, libraryDirs []string) []byte {
	loader := "/bin/sh"
	if platform.GOOS == "android" {
		loader = "/system/bin/sh"
	}
	content := "#!" + loader + "\n"
	if platform.GOOS == "android" {
		sysLib := androidSystemLibraryDir()
		if len(libraryDirs) > 0 {
			content += "SNOWMAN_LIBRARY_PATH=" + shellQuote(strings.Join(libraryDirs, ":")) + "\n"
			content += "if [ -n \"${LD_LIBRARY_PATH:-}\" ]; then\n  LD_LIBRARY_PATH=" + shellQuote(sysLib) + ":\"$SNOWMAN_LIBRARY_PATH:$LD_LIBRARY_PATH\"\nelse\n  LD_LIBRARY_PATH=" + shellQuote(sysLib) + ":\"$SNOWMAN_LIBRARY_PATH\"\nfi\nexport LD_LIBRARY_PATH\n"
		} else {
			content += "if [ -n \"${LD_LIBRARY_PATH:-}\" ]; then\n  case \":$LD_LIBRARY_PATH:\" in\n    *:" + sysLib + ":*) ;;\n    *) LD_LIBRARY_PATH=" + shellQuote(sysLib) + ":\"$LD_LIBRARY_PATH\" ;;\n  esac\n  export LD_LIBRARY_PATH\nfi\n"
		}
	} else if len(libraryDirs) > 0 {
		content += "SNOWMAN_LIBRARY_PATH=" + shellQuote(strings.Join(libraryDirs, ":")) + "\n"
		content += "if [ -n \"${LD_LIBRARY_PATH:-}\" ]; then\n  LD_LIBRARY_PATH=\"$SNOWMAN_LIBRARY_PATH:$LD_LIBRARY_PATH\"\nelse\n  LD_LIBRARY_PATH=$SNOWMAN_LIBRARY_PATH\nfi\nexport LD_LIBRARY_PATH\n"
	}
	content += "exec " + shellQuote(executable) + " \"$@\"\n"
	return []byte(content)
}

func profileLauncherChanges(paths platform.AppPaths, db domain.Database, settings domain.Settings) ([]transaction.FileChange, error) {
	if settings.GenerationID == "" {
		return nil, nil
	}
	packages := store.PackagesForProfile(db, settings.ProfileName)
	libraries := packageRuntimeLibraries(paths, packages)
	changes := []transaction.FileChange{}
	for _, spec := range settings.Enabled {
		name, version, err := gversion.ParseStoredPackageVersion(spec)
		if err != nil {
			return nil, err
		}
		pkg, ok := packages[gversion.NormalizePackageName(name)]
		if !ok || !gversion.Equal(pkg.Version, version) {
			continue
		}
		for _, entry := range pkg.Entrypoints {
			clean := filepath.ToSlash(entry)
			if !strings.HasPrefix(clean, "payload/bin/") {
				return nil, fmt.Errorf("invalid entrypoint in database: %s", entry)
			}
			command := filepath.Base(clean)
			path, err := ProfileLauncherPath(paths, settings.ProfileName, settings.GenerationID, command)
			if err != nil {
				return nil, err
			}
			if err := platform.ValidateNoSymlinkParents(paths.Profiles, path); err != nil {
				return nil, apperrors.Wrap("invalid_config", "unsafe profile launcher path", err)
			}
			executable := filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(clean))
			change, err := transaction.CaptureFileChange(path, launcherContent(executable, libraries), 0o755, false)
			if err != nil {
				return nil, apperrors.Wrap("io_error", "prepare profile command launcher", err)
			}
			changes = append(changes, change)
		}
	}
	return changes, nil
}

func EnsureProfileLaunchers(paths platform.AppPaths, db domain.Database, settings domain.Settings) error {
	changes, err := profileLauncherChanges(paths, db, settings)
	if err != nil {
		return err
	}
	for _, change := range changes {
		if info, statErr := os.Lstat(change.Path); statErr == nil {
			if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
				return apperrors.New("invalid_config", "profile launcher is not a regular executable file")
			}
			current, readErr := os.ReadFile(change.Path)
			if readErr != nil {
				return readErr
			}
			if string(current) == string(change.Content) {
				continue
			}
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
		if err := platform.AtomicWriteFile(change.Path, change.Content, 0o755); err != nil {
			return apperrors.Wrap("io_error", "repair profile command launcher", err)
		}
	}
	return nil
}

func MigrateLegacyCommandLinks(paths platform.AppPaths, db domain.Database, settings domain.Settings) error {
	desired, err := transaction.PackageLinkMap(paths, db, settings)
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
			if !filepath.IsAbs(oldTarget) || !transaction.ManagedCommandTargetWithLegacy(paths, "", oldTarget) {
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
				if current != "" && current != target && !transaction.ManagedCommandTargetWithLegacy(paths, "", current) {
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

func ReconcileCommandLinks(paths platform.AppPaths, db domain.Database, settings domain.Settings) error {
	desired, err := transaction.PackageLinkMap(paths, db, settings)
	if err != nil {
		return err
	}
	// Do not publish a dangling or non-executable command. Keeping the target
	// enabled lets env update repair the package without exposing a broken link.
	for name, target := range desired {
		info, statErr := os.Stat(target)
		if statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			delete(desired, name)
		}
	}
	if err := platform.EnsureDirectory(paths.Bin, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(paths.Bin)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(paths.Bin, entry.Name())
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		wanted := desired[entry.Name()]
		if info.Mode()&os.ModeSymlink == 0 {
			if wanted != "" {
				return apperrors.New("binary_conflict", entry.Name())
			}
			continue
		}
		current, linkErr := os.Readlink(path)
		if linkErr != nil {
			return linkErr
		}
		if !filepath.IsAbs(current) || !transaction.ManagedCommandTargetWithLegacy(paths, "", current) {
			if wanted != "" {
				return apperrors.New("binary_conflict", entry.Name())
			}
			continue
		}
		if wanted == "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			if err := platform.SyncDirectory(paths.Bin); err != nil {
				return err
			}
			continue
		}
		if current != wanted {
			if err := platform.AtomicSymlink(wanted, path); err != nil {
				return err
			}
		}
		delete(desired, entry.Name())
	}
	for name, target := range desired {
		if _, err := os.Lstat(target); err != nil {
			return fmt.Errorf("enabled command target for %s is unavailable: %w", name, err)
		}
		if err := platform.AtomicSymlink(target, filepath.Join(paths.Bin, name)); err != nil {
			return err
		}
	}
	return nil
}
