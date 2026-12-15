package platform

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
)

// AppPaths holds all resolved filesystem paths for a Snowman instance.
type AppPaths struct {
	Home           string
	Root           string
	LegacyRoot     string
	SystemRoot     bool
	Store          string
	Cache          string
	Bin            string
	LegacyLocalBin string
	Set            string
	Settings       string
	Channels       string
	Profiles       string
	ProfilesLock   string
	CurrentProfile string
	Database       string
	Transaction    string
	Staging        string
	Lock           string
	LegacyBin      string
}

// FetchHome returns the current user's home directory.
func FetchHome() (string, error) { return os.UserHomeDir() }

// PathsForHome resolves AppPaths for the current OS, PREFIX, and user identity.
func PathsForHome(home string) AppPaths {
	// A caller-supplied home is also used to isolate test and embedded
	// instances. Apply the system layout only for the actual root account's
	// home, not merely because the process happens to have euid 0.
	rootHome := "/root"
	if rootUser, err := user.LookupId("0"); err == nil && rootUser.HomeDir != "" {
		rootHome = rootUser.HomeDir
	}
	isRootHome := os.Geteuid() == 0 && filepath.Clean(home) == filepath.Clean(rootHome)
	return PathsForPlatformAsRoot(home, GOOS, os.Getenv("PREFIX"), isRootHome)
}

// PathsForPlatform preserves the unprivileged layout for tests and callers
// without identity information.
func PathsForPlatform(home, goos, prefix string) AppPaths {
	return PathsForPlatformAsRoot(home, goos, prefix, false)
}

// PathsForPlatformAsRoot resolves AppPaths for explicit OS, Termux prefix, and root status.
func PathsForPlatformAsRoot(home, goos, prefix string, isRoot bool) AppPaths {
	root := filepath.Join(home, "snow")
	bin := filepath.Join(home, ".local", "bin")
	legacyRoot := ""
	legacyLocalBin := ""
	systemRoot := false
	if goos == "linux" && isRoot {
		root = "/snow"
		bin = SystemBinDirectory()
		legacyRoot = filepath.Join(home, "snow")
		legacyLocalBin = filepath.Join(home, ".local", "bin")
		systemRoot = true
	}
	legacyBin := filepath.Join(root, "bin")
	if goos == "android" {
		bin = ""
		if filepath.IsAbs(prefix) {
			bin = filepath.Join(filepath.Clean(prefix), "bin")
		}
	}
	set := filepath.Join(root, "set")
	return AppPaths{
		Home:           home,
		Root:           root,
		LegacyRoot:     legacyRoot,
		SystemRoot:     systemRoot,
		Store:          filepath.Join(root, "store"),
		Cache:          filepath.Join(root, "cache"),
		Bin:            bin,
		LegacyLocalBin: legacyLocalBin,
		Set:            set,
		Settings:       filepath.Join(set, "settings.toml"),
		Channels:       filepath.Join(set, "channels.json"),
		Profiles:       filepath.Join(root, "profiles"),
		ProfilesLock:   filepath.Join(root, "profiles", "profiles.lock"),
		CurrentProfile: filepath.Join(root, "profiles", ".current"),
		Database:       filepath.Join(set, "store.json"),
		Transaction:    filepath.Join(set, "transaction.json"),
		Staging:        filepath.Join(root, "staging"),
		Lock:           filepath.Join(set, "snowman.lock"),
		LegacyBin:      legacyBin,
	}
}

// CatalogDirectories lists every directory of the Snowman layout for
// paths, in creation order. This is the single catalog definition:
// manual `snowman env catalogs`, first install (install.sh invokes the
// installed binary), and self-update all create exactly these.
func CatalogDirectories(paths AppPaths) []string {
	candidates := []string{
		paths.Root,
		paths.Store,
		paths.Cache,
		paths.Set,
		paths.Profiles,
		paths.Staging,
		paths.LegacyBin,
		paths.Bin,
		paths.LegacyLocalBin,
	}
	seen := map[string]bool{}
	dirs := []string{}
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		clean := filepath.Clean(dir)
		if !filepath.IsAbs(clean) {
			abs, err := filepath.Abs(clean)
			if err != nil {
				continue
			}
			clean = abs
		}
		if !seen[clean] {
			seen[clean] = true
			dirs = append(dirs, clean)
		}
	}
	return dirs
}

// EnsureCatalogs creates every catalog directory for paths (idempotent)
// and returns the absolute catalog paths it ensured.
func EnsureCatalogs(paths AppPaths) ([]string, error) {
	dirs := CatalogDirectories(paths)
	for _, dir := range dirs {
		if err := EnsureDirectory(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create catalog %s: %w", dir, err)
		}
	}
	return dirs, nil
}

// SystemBinDirectory resolves the host's /bin directory through symlinks.
func SystemBinDirectory() string {
	resolved, err := filepath.EvalSymlinks("/bin")
	if err == nil && filepath.IsAbs(resolved) {
		return filepath.Clean(resolved)
	}
	return "/bin"
}

// PrepareWritablePaths falls back to per-user storage when the root filesystem
// or system command directory cannot be written.
func PrepareWritablePaths(paths AppPaths) AppPaths {
	if !paths.SystemRoot {
		return paths
	}
	return PrepareWritablePathsWithAccess(paths, directoryWritable("/"), directoryWritable(paths.Bin))
}

// PrepareWritablePathsWithAccess applies fallback rules given explicit writability flags.
func PrepareWritablePathsWithAccess(paths AppPaths, rootWritable, binWritable bool) AppPaths {
	if !paths.SystemRoot {
		return paths
	}
	if !rootWritable {
		return PathsForPlatformAsRoot(paths.Home, "linux", "", false)
	}
	if !binWritable {
		paths.Bin = paths.LegacyLocalBin
	}
	return paths
}

func directoryWritable(path string) bool {
	file, err := os.CreateTemp(path, ".snowman-write-check-*")
	if err != nil {
		return false
	}
	name := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(name)
		return false
	}
	return os.Remove(name) == nil
}

// AcquirePathsLock holds the previous data-root lock while moving ~/snow to
// /snow so older Snowman processes continue to synchronize with the new path.
func AcquirePathsLock(paths AppPaths) (func(), error) {
	return AcquirePathsLockContext(context.Background(), paths)
}

// AcquirePathsLockContext is AcquirePathsLock with context-aware lock
// acquisition: waiting for the lock aborts promptly when ctx is done.
func AcquirePathsLockContext(ctx context.Context, paths AppPaths) (func(), error) {
	lockPath := paths.Lock
	migrate := paths.SystemRoot && paths.LegacyRoot != "" && filepath.Clean(paths.LegacyRoot) != filepath.Clean(paths.Root)
	if migrate {
		legacyInfo, legacyErr := os.Lstat(paths.LegacyRoot)
		if legacyErr == nil {
			if !legacyInfo.IsDir() || legacyInfo.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("old Snowman data path is not a real directory: %s", paths.LegacyRoot)
			}
			if _, err := os.Lstat(paths.Root); err == nil {
				return nil, fmt.Errorf("both %s and %s contain Snowman data; resolve the two data directories before continuing", paths.LegacyRoot, paths.Root)
			} else if !os.IsNotExist(err) {
				return nil, err
			}
			lockPath = filepath.Join(paths.LegacyRoot, "set", "snowman.lock")
		} else if !os.IsNotExist(legacyErr) {
			return nil, legacyErr
		}
	}
	unlock, err := AcquireLockContext(ctx, lockPath)
	if err != nil {
		return nil, err
	}
	if migrate {
		if _, err := os.Lstat(paths.LegacyRoot); err == nil {
			if err := os.Rename(paths.LegacyRoot, paths.Root); err != nil {
				unlock()
				return nil, err
			}
			if err := SyncDirectory(filepath.Dir(paths.Root)); err != nil {
				unlock()
				return nil, err
			}
			if err := SyncDirectory(filepath.Dir(paths.LegacyRoot)); err != nil {
				unlock()
				return nil, err
			}
		} else if !os.IsNotExist(err) {
			unlock()
			return nil, err
		}
	}
	return unlock, nil
}
