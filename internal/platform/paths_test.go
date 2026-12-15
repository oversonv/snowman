package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAndroidCommandsUseTermuxPath(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := PathsForPlatform(home, "android", prefix)
	if paths.Bin != filepath.Join(prefix, "bin") {
		t.Fatalf("Android command links must be placed in Termux PATH: got %q", paths.Bin)
	}
	if paths.LegacyBin != filepath.Join(home, "snow", "bin") {
		t.Fatalf("legacy command directory changed unexpectedly: %q", paths.LegacyBin)
	}
}
func TestAndroidPathRequiresAbsoluteTermuxPrefix(t *testing.T) {
	for _, prefix := range []string{"", "relative/prefix"} {
		paths := PathsForPlatform(t.TempDir(), "android", prefix)
		if paths.Bin != "" {
			t.Fatalf("Android must not silently fall back to a non-Termux bin directory when PREFIX=%q: got %q", prefix, paths.Bin)
		}
	}
}
func TestLinuxRootUsesSystemPathsAndFallsBackWhenUnavailable(t *testing.T) {
	home := t.TempDir()
	rootPaths := PathsForPlatformAsRoot(home, "linux", "", true)
	if rootPaths.Root != "/snow" || rootPaths.Bin != SystemBinDirectory() || rootPaths.LegacyRoot != filepath.Join(home, "snow") {
		t.Fatalf("root Linux paths are incorrect: %#v", rootPaths)
	}
	if got := PrepareWritablePathsWithAccess(rootPaths, false, false); got.Root != filepath.Join(home, "snow") || got.Bin != filepath.Join(home, ".local", "bin") {
		t.Fatalf("read-only root filesystem should use home paths: %#v", got)
	}
	if got := PrepareWritablePathsWithAccess(rootPaths, true, false); got.Root != "/snow" || got.Bin != filepath.Join(home, ".local", "bin") {
		t.Fatalf("read-only system bin should use the user's bin directory: %#v", got)
	}
	userPaths := PathsForPlatformAsRoot(home, "linux", "", false)
	if userPaths.Root != filepath.Join(home, "snow") || userPaths.Bin != filepath.Join(home, ".local", "bin") {
		t.Fatalf("unprivileged Linux paths are incorrect: %#v", userPaths)
	}
	termuxPaths := PathsForPlatformAsRoot(home, "android", "/data/data/com.termux/files/usr", true)
	if termuxPaths.Root != filepath.Join(home, "snow") || termuxPaths.Bin != "/data/data/com.termux/files/usr/bin" {
		t.Fatalf("root identity must not change Termux paths: %#v", termuxPaths)
	}
}

func TestEnsureCatalogsCreatesWholeLayoutIdempotently(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "prefix")
	paths := PathsForPlatform(home, "android", prefix)
	dirs, err := EnsureCatalogs(paths)
	if err != nil {
		t.Fatalf("EnsureCatalogs: %v", err)
	}
	if len(dirs) == 0 || dirs[0] != filepath.Join(home, "snow") {
		t.Fatalf("catalogs = %v, want root first", dirs)
	}
	for _, want := range []string{paths.Store, paths.Cache, paths.Set, paths.Profiles, paths.Staging, paths.LegacyBin, paths.Bin} {
		info, err := os.Stat(want)
		if err != nil || !info.IsDir() {
			t.Fatalf("catalog %s not a directory after EnsureCatalogs: %v", want, err)
		}
		if !filepath.IsAbs(want) {
			t.Fatalf("catalog path must be absolute: %q", want)
		}
	}
	again, err := EnsureCatalogs(paths)
	if err != nil || len(again) != len(dirs) {
		t.Fatalf("second EnsureCatalogs = %v, %v; want idempotent", again, err)
	}
}

func TestEnsureCatalogsFailsWhenHomeComponentIsFile(t *testing.T) {
	base := t.TempDir()
	blocker := filepath.Join(base, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := PathsForPlatform(filepath.Join(blocker, "home"), "linux", "")
	if _, err := EnsureCatalogs(paths); err == nil || !strings.Contains(err.Error(), "create catalog") {
		t.Fatalf("EnsureCatalogs under a regular file = %v, want create-catalog error", err)
	}
}
