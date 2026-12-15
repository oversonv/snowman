package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/platform"
)

// LEG-04: LegacyLayoutPresent is the read-only sunset detector. It must
// report exactly the legacy locations MigrateLegacyCommandLinks /
// AcquirePathsLock would still migrate, and nothing for a modern layout.

func symlinkTo(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyLayoutPresentAndroidLegacyBinManagedLink(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	target := filepath.Join(paths.Store, "demo-1.0", "payload", "bin", "demo")
	symlinkTo(t, target, filepath.Join(paths.LegacyBin, "demo"))

	if got := LegacyLayoutPresent(paths); len(got) != 1 || got[0] != paths.LegacyBin {
		t.Fatalf("expected [%s], got %v", paths.LegacyBin, got)
	}
}

func TestLegacyLayoutPresentModernAndroidIsEmpty(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	// Managed link in the CURRENT Bin is modern, not legacy.
	target := filepath.Join(paths.Store, "demo-1.0", "payload", "bin", "demo")
	symlinkTo(t, target, filepath.Join(paths.Bin, "demo"))

	if got := LegacyLayoutPresent(paths); len(got) != 0 {
		t.Fatalf("expected empty for modern layout, got %v", got)
	}
}

func TestLegacyLayoutPresentIgnoresUnmanagedAndNonSymlinks(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(t.TempDir(), "termux-prefix")
	paths := platform.PathsForPlatform(home, "android", prefix)
	// Unmanaged symlink (foreign target) and a regular file in the legacy
	// dir must not trigger the warning: the migration leaves both alone.
	symlinkTo(t, filepath.Join(prefix, "bin", "foreign"), filepath.Join(paths.LegacyBin, "foreign"))
	if err := os.MkdirAll(paths.LegacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.LegacyBin, "plain"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := LegacyLayoutPresent(paths); len(got) != 0 {
		t.Fatalf("expected empty for unmanaged legacy-bin contents, got %v", got)
	}
}

func rootSandboxPaths(t *testing.T) platform.AppPaths {
	t.Helper()
	home := t.TempDir()
	paths := platform.PathsForPlatformAsRoot(home, "linux", "", true)
	// Point the system root at a temp dir (as cli paths_integration_test.go
	// does) so nothing touches the real /snow or /bin.
	paths.Root = filepath.Join(t.TempDir(), "system-snow")
	paths.Store = filepath.Join(paths.Root, "store")
	paths.Set = filepath.Join(paths.Root, "set")
	paths.Settings = filepath.Join(paths.Set, "settings.toml")
	paths.Channels = filepath.Join(paths.Set, "channels.json")
	paths.Profiles = filepath.Join(paths.Root, "profiles")
	paths.Database = filepath.Join(paths.Set, "store.json")
	paths.LegacyRoot = filepath.Join(home, "snow")
	paths.LegacyBin = filepath.Join(paths.Root, "bin")
	paths.LegacyLocalBin = filepath.Join(home, ".local", "bin")
	paths.Bin = filepath.Join(t.TempDir(), "bin")
	return paths
}

func TestLegacyLayoutPresentRootLegacyRootAndLocalBin(t *testing.T) {
	paths := rootSandboxPaths(t)
	if err := os.MkdirAll(filepath.Join(paths.LegacyRoot, "set"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyTarget := filepath.Join(paths.LegacyRoot, "store", "demo-1.0", "payload", "bin", "demo")
	symlinkTo(t, legacyTarget, filepath.Join(paths.LegacyLocalBin, "demo"))
	// A current-target link in LegacyLocalBin alone must not count (fallback
	// Bin case), but the legacy-target one above must.
	currentTarget := filepath.Join(paths.Store, "other-1.0", "payload", "bin", "other")
	symlinkTo(t, currentTarget, filepath.Join(paths.LegacyLocalBin, "other"))

	got := LegacyLayoutPresent(paths)
	want := []string{paths.LegacyRoot, paths.LegacyLocalBin}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

func TestLegacyLayoutPresentRootCurrentTargetLocalBinIsNotLegacy(t *testing.T) {
	paths := rootSandboxPaths(t)
	currentTarget := filepath.Join(paths.Store, "demo-1.0", "payload", "bin", "demo")
	symlinkTo(t, currentTarget, filepath.Join(paths.LegacyLocalBin, "demo"))

	if got := LegacyLayoutPresent(paths); len(got) != 0 {
		t.Fatalf("expected empty when ~/.local/bin holds only current-target links, got %v", got)
	}
}

func TestLegacyLayoutPresentFallbackBinIsNotLegacy(t *testing.T) {
	paths := rootSandboxPaths(t)
	// PrepareWritablePaths fallback: ~/.local/bin IS the current Bin.
	paths.Bin = paths.LegacyLocalBin
	legacyTarget := filepath.Join(paths.LegacyRoot, "store", "demo-1.0", "payload", "bin", "demo")
	symlinkTo(t, legacyTarget, filepath.Join(paths.LegacyLocalBin, "demo"))

	if got := LegacyLayoutPresent(paths); len(got) != 0 {
		t.Fatalf("expected empty when LegacyLocalBin is the current Bin, got %v", got)
	}
}

func TestLegacyLayoutPresentRootSystemBinLegacyBin(t *testing.T) {
	paths := rootSandboxPaths(t)
	target := filepath.Join(paths.Store, "demo-1.0", "payload", "bin", "demo")
	symlinkTo(t, target, filepath.Join(paths.LegacyBin, "demo"))

	if got := LegacyLayoutPresent(paths); len(got) != 1 || got[0] != paths.LegacyBin {
		t.Fatalf("expected [%s], got %v", paths.LegacyBin, got)
	}
}
