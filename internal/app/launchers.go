package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/config"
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

func androidSystemLibraryDirFor(goarch string) string {
	switch goarch {
	case "arm64", "amd64":
		return "/system/lib64"
	default:
		return "/system/lib"
	}
}

// packagePythonHome returns the payload root to export as PYTHONHOME
// for python entrypoints of pkg, or "" if pkg does not ship a CPython
// stdlib landmark (payload/lib/python<ver>/os.py). CPython's getpath
// prioritizes an ambient PYTHONHOME over landmark search relative to
// the executable, so a stray PYTHONHOME from the invoking environment
// (e.g. the Termux prefix) hijacks stdlib resolution away from the
// payload. Exporting the payload root unconditionally makes the
// launcher immune to ambient PYTHONHOME whatever binary built it.
func packagePythonHome(paths platform.AppPaths, pkg domain.InstalledPackage) string {
	for _, file := range pkg.Files {
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(file)))
		parts := strings.Split(clean, "/")
		if len(parts) != 4 || parts[0] != "payload" || (parts[1] != "lib" && parts[1] != "lib64") || parts[3] != "os.py" {
			continue
		}
		if !isPythonVersionDir(parts[2]) {
			continue
		}
		return filepath.Join(paths.Store, pkg.Dir, "payload")
	}
	return ""
}

func isPythonVersionDir(name string) bool {
	if !strings.HasPrefix(name, "python") || len(name) == len("python") {
		return false
	}
	rest := name[len("python"):]
	for _, r := range rest {
		if (r < '0' || r > '9') && r != '.' {
			return false
		}
	}
	return strings.Contains(rest, ".")
}

func launcherContent(executable string, libraryDirs []string) []byte {
	return launcherContentForPlatform(platform.GOOS, platform.GOARCH, executable, libraryDirs, "")
}

func launcherContentForPlatform(goos, goarch, executable string, libraryDirs []string, pythonHome string) []byte {
	loader := "/bin/sh"
	if goos == "android" {
		loader = "/system/bin/sh"
	}
	content := "#!" + loader + "\n"
	if goos == "android" {
		sysLib := androidSystemLibraryDirFor(goarch)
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
	if pythonHome != "" {
		content += "PYTHONHOME=" + shellQuote(pythonHome) + "\n"
		content += "export PYTHONHOME\n"
	}
	content += "exec " + shellQuote(executable) + " \"$@\"\n"
	return []byte(content)
}

func profileLauncherChanges(paths platform.AppPaths, db domain.Database, settings domain.Settings) ([]transaction.FileChange, error) {
	return profileLauncherChangesMode(paths, db, settings, false)
}

// profileLauncherChangesMode is profileLauncherChanges with optional
// repair tolerance: allowCollisions (commitPackagePlan's
// repair-progress path only, after validatePlanLinkCollisionsMode
// established progress) lets the first claimant's launcher win via
// the seenCommands dedup below instead of refusing. The direct
// repair path (EnsureProfileLaunchers) stays strict.
func profileLauncherChangesMode(paths platform.AppPaths, db domain.Database, settings domain.Settings, allowCollisions bool) ([]transaction.FileChange, error) {
	if settings.GenerationID == "" {
		return nil, nil
	}
	// PROFILE-P3: two packages claiming the same bin/<name> would
	// generate two launcher FileChanges for one path (silent
	// last-wins). Refuse via the shared link-map collision
	// computation instead; commitPackagePlan validates earlier, this
	// guards the direct repair path (EnsureProfileLaunchers).
	if collisions, collisionErr := config.LinkCollisions(paths, db, settings); collisionErr != nil {
		return nil, collisionErr
	} else if len(collisions) > 0 && !allowCollisions {
		return nil, apperrors.New("binary_conflict", collisions[0].Detail())
	}
	packages := store.PackagesForProfile(db, settings.ProfileName)
	libraries := packageRuntimeLibraries(paths, packages)
	seenCommands := map[string]bool{}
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
			// A package listing the same entrypoint twice is not a
			// collision (PROFILE-P3): emit one launcher per command.
			if seenCommands[command] {
				continue
			}
			seenCommands[command] = true
			path, err := ProfileLauncherPath(paths, settings.ProfileName, settings.GenerationID, command)
			if err != nil {
				return nil, err
			}
			if err := platform.ValidateNoSymlinkParents(paths.Profiles, path); err != nil {
				return nil, apperrors.Wrap("invalid_config", "unsafe profile launcher path", err)
			}
			executable := filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(clean))
			pythonHome := ""
			if strings.HasPrefix(command, "python") {
				pythonHome = packagePythonHome(paths, pkg)
			}
			content := launcherContentForPlatform(platform.GOOS, platform.GOARCH, executable, libraries, pythonHome)
			// PERF-07: skip launchers whose existing content and mode
			// already match the desired ones (the repair path in
			// EnsureProfileLaunchers applied this check only at write
			// time; the journal path must not rewrite/re-journal them).
			// Byte comparison covers the INT-02 Android preload block,
			// which is part of the generated content. On any stat/read
			// irregularity fall through to CaptureFileChange, which
			// surfaces the proper error for non-regular files.
			if launcherCurrent(path, content) {
				continue
			}
			change, err := transaction.CaptureFileChange(path, content, 0o755, false)
			if err != nil {
				return nil, apperrors.Wrap("io_error", "prepare profile command launcher", err)
			}
			changes = append(changes, change)
		}
	}
	return changes, nil
}

// launcherCurrent reports whether path is a regular file with mode 0o755
// and exactly content. It mirrors the equality check in the repair path
// (EnsureProfileLaunchers), extended to the exact desired mode so a
// content-equal file with wrong permissions is still rewritten.
func launcherCurrent(path string, content []byte) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 {
		return false
	}
	current, err := os.ReadFile(path)
	return err == nil && bytes.Equal(current, content)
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

// generationEffectiveSettings returns settings with Enabled replaced by
// the sealed generation's Enabled when a generation is selected and
// readable. Heal/reconcile paths must derive links from the sealed
// generation (the runtime source of truth), never from the raw
// declaration: a declaration whose normalized Enabled does not match
// the installed closure (e.g. a staged duplicate max-picked to an
// uninstalled version) would otherwise compute an empty desired map
// and DELETE the active profile's env-root and farm links during a
// load that later refuses. On any manifest/canonicalization problem
// the original settings are returned unchanged. An explicitly empty
// Enabled is respected as-is (direct callers use it to disable a
// package's links); the override targets non-empty declaration skew.
func generationEffectiveSettings(paths platform.AppPaths, settings domain.Settings) domain.Settings {
	return generationEffectiveSettingsMode(paths, settings, false)
}

// generationEffectiveSettingsForced is generationEffectiveSettings
// without the empty-Enabled guard: switch-destination derivation must
// treat the sealed generation as the source of truth even when the
// declaration Enabled is empty or skewed (ENV-ROOTS M-1).
func generationEffectiveSettingsForced(paths platform.AppPaths, settings domain.Settings) domain.Settings {
	return generationEffectiveSettingsMode(paths, settings, true)
}

func generationEffectiveSettingsMode(paths platform.AppPaths, settings domain.Settings, force bool) domain.Settings {
	if settings.GenerationID == "" || settings.ProfileName == "" || (!force && len(settings.Enabled) == 0) {
		return settings
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, settings.ProfileName, settings.GenerationID)
	if err != nil {
		return settings
	}
	generation, err := profilefiles.ReadManifest(manifestPath, settings.ProfileName, settings.GenerationID)
	if err != nil {
		return settings
	}
	enabled := make([]string, 0, len(generation.Enabled))
	for _, spec := range generation.Enabled {
		canonical, _, err := gversion.CanonicalizeStoredSpec(spec)
		if err != nil {
			return settings
		}
		enabled = append(enabled, canonical)
	}
	effective := settings
	effective.Enabled = enabled
	return effective
}

func ReconcileCommandLinks(paths platform.AppPaths, db domain.Database, settings domain.Settings) error {
	desired, err := config.PackageLinkMap(paths, db, generationEffectiveSettings(paths, settings))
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
	// ENV-ROOTS: settings describes the active profile, so heal both its
	// env root and the global compat farm (which mirrors the active map
	// through the single .farm/current symlink flip).
	if settings.ProfileName == "" {
		return reconcileLinksInDir(paths, paths.Bin, desired)
	}
	envBin, envErr := profilefiles.EnvBinPath(paths.Profiles, settings.ProfileName)
	if envErr != nil {
		return envErr
	}
	if err := reconcileLinksInDir(paths, envBin, desired); err != nil {
		return err
	}
	envRoot, envErr := profilefiles.EnvRootPath(paths.Profiles, settings.ProfileName)
	if envErr != nil {
		return envErr
	}
	return reconcileFarmLinks(paths, desired, envRoot)
}

// reconcileFarmLinks syncs the global compat farm to the active env
// root with the switch-safe ordering: add/update farm names first
// (through-current targets, dangling harmlessly until the flip), flip
// the single `current` symlink atomically, then remove stale names.
// A crash therefore leaves the farm resolving fully to the old env
// root (pre-flip) or fully to the new one (post-flip), never mixed.
func reconcileFarmLinks(paths platform.AppPaths, desired map[string]string, envRoot string) error {
	if err := platform.EnsureDirectory(paths.Bin, 0o755); err != nil {
		return err
	}
	farmRoot := profilefiles.FarmRootPath(paths.Profiles)
	if err := platform.EnsureDirectory(farmRoot, 0o755); err != nil {
		return err
	}
	through := func(name string) string { return profilefiles.FarmLinkTarget(paths.Profiles, name) }
	placed := map[string]bool{}
	entries, err := os.ReadDir(paths.Bin)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		_, wanted := desired[entry.Name()]
		path := filepath.Join(paths.Bin, entry.Name())
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if info.Mode()&os.ModeSymlink == 0 {
			if wanted {
				return apperrors.New("binary_conflict", entry.Name())
			}
			continue
		}
		current, linkErr := os.Readlink(path)
		if linkErr != nil {
			return linkErr
		}
		if !filepath.IsAbs(current) || !config.ManagedCommandTargetWithLegacy(paths, "", current) {
			if wanted {
				return apperrors.New("binary_conflict", entry.Name())
			}
			continue
		}
		if !wanted {
			continue // stale: removed only after the flip, below
		}
		if current != through(entry.Name()) {
			if err := platform.AtomicSymlink(through(entry.Name()), path); err != nil {
				return err
			}
		}
		placed[entry.Name()] = true
	}
	for name := range desired {
		if !placed[name] {
			if err := platform.AtomicSymlink(through(name), filepath.Join(paths.Bin, name)); err != nil {
				return err
			}
		}
	}
	// The one atomic flip.
	currentPath := profilefiles.FarmCurrentPath(paths.Profiles)
	if current, readErr := os.Readlink(currentPath); readErr != nil || current != envRoot {
		if readErr != nil && !os.IsNotExist(readErr) {
			if _, conflictErr := transaction.ReadLink(currentPath); conflictErr != nil {
				return conflictErr
			}
		}
		if err := platform.AtomicSymlink(envRoot, currentPath); err != nil {
			return err
		}
	}
	// Stale-name removal after the flip.
	entries, err = os.ReadDir(paths.Bin)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if _, wanted := desired[entry.Name()]; wanted {
			continue
		}
		path := filepath.Join(paths.Bin, entry.Name())
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		current, linkErr := os.Readlink(path)
		if linkErr != nil {
			return linkErr
		}
		if !filepath.IsAbs(current) || !config.ManagedCommandTargetWithLegacy(paths, "", current) {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := platform.SyncDirectory(paths.Bin); err != nil {
			return err
		}
	}
	return nil
}

// reconcileLinksInDir syncs dir's snowman-managed links to desired
// (name -> target), removing managed orphans and refusing foreign
// entries that collide with a desired name.
func reconcileLinksInDir(paths platform.AppPaths, dir string, desired map[string]string) error {
	// Copy: the caller reconciles the same desired map into both the
	// env root and the farm, and entries are deleted as they are placed.
	remaining := make(map[string]string, len(desired))
	for name, target := range desired {
		remaining[name] = target
	}
	desired = remaining
	if err := platform.EnsureDirectory(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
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
		if !filepath.IsAbs(current) || !config.ManagedCommandTargetWithLegacy(paths, "", current) {
			if wanted != "" {
				return apperrors.New("binary_conflict", entry.Name())
			}
			continue
		}
		if wanted == "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			if err := platform.SyncDirectory(dir); err != nil {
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
		if err := platform.AtomicSymlink(target, filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}
