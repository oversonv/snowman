package transaction

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
)

func TestTransactionJournalRejectsSymlinkedStageMoveParents(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	stageRoot := filepath.Join(paths.Staging, "txn-test")
	outside := filepath.Join(t.TempDir(), "outside")
	for _, dir := range []string{paths.Store, paths.Staging, stageRoot, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(stageRoot, "new")); err != nil {
		t.Fatal(err)
	}
	journal := Journal{
		State:     "prepared",
		StageRoot: stageRoot,
		Moves: []Move{{
			Kind: "install", Source: filepath.Join(stageRoot, "new", "payload"),
			Destination: filepath.Join(paths.Store, "pkg"),
		}},
	}
	if err := ValidateJournal(paths, journal); err == nil {
		t.Fatal("transaction accepted a move source that escapes staging through a symlink")
	}
}

func TestTransactionJournalRejectsSymlinkedProfileLauncherParents(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	profileDir := filepath.Join(paths.Profiles, "default")
	outside := filepath.Join(t.TempDir(), "outside")
	for _, dir := range []string{paths.Profiles, profileDir, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(profileDir, "launchers")); err != nil {
		t.Fatal(err)
	}
	launcher, err := profilefiles.LauncherPath(paths.Profiles, "default.toml", "123abc", "demo")
	if err != nil {
		t.Fatal(err)
	}
	change := FileChange{
		Path: launcher, Mode: 0o755,
		Content: []byte("#!/bin/sh\nexec '/snow/store/demo' \"$@\"\n"),
	}
	if err := validateFileChange(paths, change); err == nil {
		t.Fatal("transaction accepted a launcher path that escapes profiles through a symlink")
	}
}

func TestApplyTransactionRejectsCommandLinkChangedAfterPlanning(t *testing.T) {
	paths, journal, _, newDB, _, _, _, _, _, _, _, _, oldLink, _ := newTransactionCrashFixture(t)
	oldDatabase, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	changedTarget := filepath.Join(paths.Store, "unexpected", "demo")
	if err := platform.AtomicSymlink(changedTarget, filepath.Join(paths.Bin, "demo")); err != nil {
		t.Fatal(err)
	}
	if err := Apply(paths, journal, newDB); err == nil {
		t.Fatal("transaction overwrote a command link changed after planning")
	}
	got, err := os.Readlink(filepath.Join(paths.Bin, "demo"))
	if err != nil || got != changedTarget {
		t.Fatalf("concurrent command link change was overwritten: target=%q err=%v", got, err)
	}
	if _, err := os.Stat(paths.Transaction); !os.IsNotExist(err) {
		t.Fatalf("transaction journal was created despite failed precondition: %v", err)
	}
	if got, err := os.ReadFile(paths.Database); err != nil || string(got) != string(oldDatabase) {
		t.Fatalf("database changed after rejected transaction: %q err=%v", got, err)
	}
	if got, err := os.Readlink(filepath.Join(paths.Bin, "legacy-demo")); err != nil || got != oldLink {
		t.Fatalf("unrelated command link changed: target=%q err=%v", got, err)
	}
}

func TestTransactionJournalRejectsDuplicateLinkNames(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-duplicate-link-")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(paths.Store, "pkg", "payload", "bin", "demo")
	journal := Journal{
		State: "prepared", StageRoot: stageRoot,
		Links: []Link{
			{Name: "demo", OldTarget: target, NewTarget: target},
			{Name: "demo", OldTarget: target, NewTarget: target},
		},
	}
	if err := ValidateJournal(paths, journal); err == nil {
		t.Fatal("transaction journal accepted duplicate command link mutations")
	}
}

func TestTransactionJournalRejectsNonEntrypointCommandTargets(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	for _, dir := range []string{paths.Store, paths.Staging} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-target-validation-")
	if err != nil {
		t.Fatal(err)
	}
	packageDir := filepath.Join(paths.Store, "package-id")
	entrypointDirectory := filepath.Join(packageDir, "payload", "bin", "demo")
	if err := os.MkdirAll(entrypointDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		target string
	}{
		{name: "store root", target: paths.Store},
		{name: "package directory", target: packageDir},
		{name: "directory at entrypoint path", target: entrypointDirectory},
		{name: "different command name", target: filepath.Join(packageDir, "payload", "bin", "other")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			journal := Journal{
				State: "prepared", StageRoot: stageRoot,
				Links: []Link{{Name: "demo", NewTarget: tc.target}},
			}
			if err := ValidateJournal(paths, journal); err == nil {
				t.Fatalf("transaction accepted invalid command target %q", tc.target)
			}
		})
	}
}
