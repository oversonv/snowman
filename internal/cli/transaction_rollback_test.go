package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/transaction"
)

func TestTransactionRollbackBeforeInstallMovePreservesExistingDirectory(t *testing.T) {
	paths := sandboxPaths(t)
	stageRoot := filepath.Join(paths.Staging, "txn-test")
	source := filepath.Join(stageRoot, "new", "pkg")
	destination := filepath.Join(paths.Store, "pkg")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "new-file"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "old-file"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	journal := transaction.Journal{
		State:     "prepared",
		StageRoot: stageRoot,
		Moves:     []transaction.Move{{Kind: "install", Source: source, Destination: destination}},
	}
	if err := transaction.Rollback(paths, journal); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(destination, "old-file")); err != nil {
		t.Fatalf("rollback removed untouched old package: %v", err)
	}
}

func TestTransactionRollbackRestoresRemovedPackage(t *testing.T) {
	paths := sandboxPaths(t)
	stageRoot := filepath.Join(paths.Staging, "txn-removed")
	source := filepath.Join(paths.Store, "hash-demo-1.0.0")
	backup := filepath.Join(stageRoot, "old", "hash-demo-1.0.0")
	if err := os.MkdirAll(backup, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "package.toml"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	journal := transaction.Journal{
		State:     "prepared",
		StageRoot: stageRoot,
		Moves:     []transaction.Move{{Kind: "remove", Source: source, Destination: backup}},
	}
	if err := transaction.Rollback(paths, journal); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(source, "package.toml")); err != nil || string(content) != "old" {
		t.Fatalf("removed package was not restored: %q %v", content, err)
	}
}

func TestTransactionRollbackRestoresSettings(t *testing.T) {
	paths := sandboxPaths(t)
	if err := os.MkdirAll(paths.Staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		t.Fatal(err)
	}
	oldSettings := Settings{Channels: []Channel{}, Enabled: []string{"old#1.0.0"}}
	newSettings := Settings{Channels: []Channel{}, Enabled: []string{"new#2.0.0"}}
	if err := config.SaveSettings(paths.Settings, oldSettings); err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(paths.Settings)
	if err != nil {
		t.Fatal(err)
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "rollback-test-")
	if err != nil {
		t.Fatal(err)
	}
	journal := transaction.Journal{
		State:           "prepared",
		StageRoot:       stageRoot,
		SettingsChanged: true,
		SettingsExisted: true,
		SettingsBackup:  backup,
		SettingsContent: []byte(settingsformat.EncodeSettingsTOML(newSettings)),
	}
	if err := platform.AtomicWriteJSON(paths.Transaction, journal); err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicWriteFile(paths.Settings, journal.SettingsContent, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := transaction.Recover(paths); err != nil {
		t.Fatalf("transaction recovery failed: %v", err)
	}
	actual, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(actual.Enabled) != 1 || actual.Enabled[0] != "old#1.0.0" {
		t.Fatalf("rollback did not restore settings.toml: %#v", actual.Enabled)
	}
}
