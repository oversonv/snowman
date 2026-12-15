package platform

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSyncTreePersistsFilesAndDirectoriesBottomUp(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "payload", "bin")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(nested, "demo")
	if err := os.WriteFile(file, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("demo", filepath.Join(nested, "demo-link")); err != nil {
		t.Fatal(err)
	}
	var files, dirs []string
	err := SyncTree(root, func(path string) error {
		files = append(files, path)
		return nil
	}, func(path string) error {
		dirs = append(dirs, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(files, []string{file}) {
		t.Fatalf("synced files = %#v; want only regular files %#v", files, []string{file})
	}
	if !reflect.DeepEqual(dirs, []string{nested, filepath.Join(root, "payload"), root}) {
		t.Fatalf("synced directories = %#v; want deepest first", dirs)
	}
}

// SEC-11: the Within variants must refuse to follow a symlinked parent
// planted inside the managed root, while plain AtomicWriteFile /
// EnsureDirectory keep their historical semantics (proved pre-fix by a
// temporary test: both wrote/created outside the intended root through
// root/link -> outside).
func TestAtomicWriteFileWithinRejectsSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "link", "pwned")
	if err := AtomicWriteFileWithin(root, target, []byte("x"), 0o644); err == nil {
		t.Fatal("AtomicWriteFileWithin through symlinked parent succeeded; want rejection")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned")); !os.IsNotExist(err) {
		t.Fatalf("file appeared outside managed root (stat err = %v)", err)
	}
	if err := AtomicWriteJSONWithin(root, target, map[string]string{"k": "v"}); err == nil {
		t.Fatal("AtomicWriteJSONWithin through symlinked parent succeeded; want rejection")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned")); !os.IsNotExist(err) {
		t.Fatalf("JSON file appeared outside managed root (stat err = %v)", err)
	}
}

func TestEnsureDirectoryWithinRejectsSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryWithin(root, filepath.Join(root, "link", "sub"), 0o755); err == nil {
		t.Fatal("EnsureDirectoryWithin through symlinked parent succeeded; want rejection")
	}
	if _, err := os.Stat(filepath.Join(outside, "sub")); !os.IsNotExist(err) {
		t.Fatalf("directory created outside managed root (stat err = %v)", err)
	}
}

func TestAtomicWriteFileWithinRejectsSymlinkedRoot(t *testing.T) {
	outside := t.TempDir()
	rootLink := filepath.Join(t.TempDir(), "root-link")
	if err := os.Symlink(outside, rootLink); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWriteFileWithin(rootLink, filepath.Join(rootLink, "file"), []byte("x"), 0o644); err == nil {
		t.Fatal("AtomicWriteFileWithin with symlinked root succeeded; want rejection")
	}
	if _, err := os.Stat(filepath.Join(outside, "file")); !os.IsNotExist(err) {
		t.Fatalf("file appeared outside managed root (stat err = %v)", err)
	}
	if err := EnsureDirectoryWithin(rootLink, filepath.Join(rootLink, "sub"), 0o755); err == nil {
		t.Fatal("EnsureDirectoryWithin with symlinked root succeeded; want rejection")
	}
}

func TestAtomicWriteFileWithinRejectsPathOutsideRoot(t *testing.T) {
	root := t.TempDir()
	if err := AtomicWriteFileWithin(root, filepath.Join(t.TempDir(), "file"), []byte("x"), 0o644); err == nil {
		t.Fatal("AtomicWriteFileWithin outside root succeeded; want rejection")
	}
	if err := EnsureDirectoryWithin(root, filepath.Join(t.TempDir(), "sub"), 0o755); err == nil {
		t.Fatal("EnsureDirectoryWithin outside root succeeded; want rejection")
	}
}

func TestAtomicWriteFileWithinAllowsLegitPaths(t *testing.T) {
	// Missing root chain is created.
	base := t.TempDir()
	root := filepath.Join(base, "snow")
	target := filepath.Join(root, "set", "transaction.json")
	if err := AtomicWriteFileWithin(root, target, []byte("{}"), 0o644); err != nil {
		t.Fatalf("legit write with missing root: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "{}" {
		t.Fatalf("legit write content = %q, %v; want {}", data, err)
	}
	if err := EnsureDirectoryWithin(root, filepath.Join(root, "set", "sub"), 0o755); err != nil {
		t.Fatalf("legit EnsureDirectoryWithin: %v", err)
	}
	// A symlinked ancestor ABOVE the managed root stays allowed: legit
	// installs (symlinked $HOME, test temp dirs under /var) must not
	// break — this is why the no-symlink rule is root-relative (design
	// B/C) rather than whole-path (design A).
	realBase := t.TempDir()
	alias := filepath.Join(t.TempDir(), "home-alias")
	if err := os.Symlink(realBase, alias); err != nil {
		t.Fatal(err)
	}
	aliasedRoot := filepath.Join(alias, "snow")
	aliasedTarget := filepath.Join(aliasedRoot, "set", "settings.toml")
	if err := AtomicWriteFileWithin(aliasedRoot, aliasedTarget, []byte("x = 1\n"), 0o644); err != nil {
		t.Fatalf("write under symlinked ancestor above root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(realBase, "snow", "set", "settings.toml")); err != nil {
		t.Fatalf("expected file under real root: %v", err)
	}
}

func TestSyncTreeReturnsFileSyncFailure(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "payload")
	if err := os.WriteFile(file, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected file sync failure")
	err := SyncTree(root, func(string) error { return injected }, func(string) error { return nil })
	if !errors.Is(err, injected) {
		t.Fatalf("SyncTree error = %v; want injected sync error", err)
	}
}
