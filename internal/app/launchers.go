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

// termuxExecLibPathSuffix is the well-known Termux location of the
// termux-exec LD_PRELOAD shim ($PREFIX/lib/libtermux-exec.so on device),
// which rewrites execve interpreter paths such as /usr/bin/env and
// /bin/sh to their $PREFIX/bin equivalents. It is only used when
// present at launcher/shellenv runtime.
const termuxExecLibPathSuffix = "/lib/libtermux-exec.so"

func androidSystemLibraryDir() string {
	return androidSystemLibraryDirFor(platform.GOARCH)
}

func androidSystemLibraryDirFor(goarch string) string {
	switch goarch {
	case "arm64", "amd64":
		return "/system/lib64"
	default:
		return "/system/lib"
	}
}

func launcherContent(executable string, libraryDirs []string) []byte {
	return launcherContentForPlatform(platform.GOOS, platform.GOARCH, executable, libraryDirs)
}

func launcherContentForPlatform(goos, goarch, executable string, libraryDirs []string) []byte {
	loader := "/bin/sh"
	if goos == "android" {
		loader = "/system/bin/sh"
	}
	content := "#!" + loader + "\n"
	if goos == "android" {
		// INT-02: Debian payload scripts (e.g. #!/usr/bin/env sh) cannot
		// exec on Android without termux-exec rewriting interpreter
		// paths. Setting LD_PRELOAD alone is too late: the shim must be
		// loaded in the process that execs the payload, so export it
		// (preserving any existing LD_PRELOAD) and re-exec this launcher
		// once, guarded by _SNOWMAN_TERMUX_EXEC_LOADED. This runs before
		// the LD_LIBRARY_PATH setup below so it executes exactly once.
		content += "_snowman_termux_exec=\"${PREFIX:-}" + termuxExecLibPathSuffix + "\"\n"
		content += "if [ -f \"$_snowman_termux_exec\" ] && [ -z \"${_SNOWMAN_TERMUX_EXEC_LOADED:-}\" ]; then\n"
		content += "  case \":${LD_PRELOAD:-}:\" in\n"
		content += "    *:\"$_snowman_termux_exec\":*) ;;\n"
		content += "    *) LD_PRELOAD=\"$_snowman_termux_exec${LD_PRELOAD:+:$LD_PRELOAD}\" ;;\n"
		content += "  esac\n"
		content += "  export LD_PRELOAD _SNOWMAN_TERMUX_EXEC_LOADED=1\n"
		content += "  unset _snowman_termux_exec\n"
		content += "  exec \"$0\" \"$@\"\n"
		content += "fi\nunset _snowman_termux_exec _SNOWMAN_TERMUX_EXEC_LOADED\n"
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
			content := launcherContent(executable, libraries)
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

func ReconcileCommandLinks(paths platform.AppPaths, db domain.Database, settings domain.Settings) error {
	desired, err := config.PackageLinkMap(paths, db, settings)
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
