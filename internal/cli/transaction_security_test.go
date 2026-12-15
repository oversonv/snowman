package cli

import (
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	"github.com/oversonv/snowman/internal/transaction"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureProfileLaunchersRejectsSymlinkedParent(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	profileDir := filepath.Join(paths.Profiles, "default")
	outside := t.TempDir()
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(profileDir, "launchers")); err != nil {
		t.Fatal(err)
	}
	pkg := InstalledPackage{
		Name: "demo", Version: "1.0.0", Dir: "hash-demo-1.0.0",
		Entrypoints: []string{"payload/bin/demo"},
	}
	db := store.EmptyDatabase()
	db.Artifacts[pkg.Dir] = pkg
	db.ProfileClosures["default.toml"] = map[string]string{"demo": pkg.Dir}
	settings := Settings{ProfileName: "default.toml", GenerationID: "123abc", Enabled: []string{"demo#1.0.0"}}
	if err := app.EnsureProfileLaunchers(paths, db, settings); err == nil {
		t.Fatal("launcher repair followed a profile symlink into a directory outside profiles")
	}
	if _, err := os.Lstat(filepath.Join(outside, "123abc", "demo")); !os.IsNotExist(err) {
		t.Fatalf("launcher was written outside the profile tree: %v", err)
	}
}

func TestTransactionJournalRejectsPathsOutsideHomeStore(t *testing.T) {
	paths := sandboxPaths(t)
	journal := transaction.Journal{
		State:     "prepared",
		StageRoot: filepath.Join(paths.Staging, "txn-test"),
		Moves: []transaction.Move{{
			Kind: "remove", Source: filepath.Join(paths.Root, "important"), Destination: filepath.Join(paths.Staging, "txn-test", "old", "important"),
		}},
	}
	if err := transaction.ValidateJournal(paths, journal); err == nil {
		t.Fatal("transaction journal must not move paths outside the store")
	}
}
