package transaction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
)

func TestTransactionCrashRecoveryAtEveryMutationBoundary(t *testing.T) {
	checkpoints := []string{
		"prepared_journal", "move:0", "move:1", "database", "settings", "profile",
		"current_profile", "file:0", "link:0", "link:1", "committed_journal",
		"stage_cleanup", "transaction_cleanup",
	}
	for _, checkpoint := range checkpoints {
		t.Run(checkpoint, func(t *testing.T) {
			paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink := newTransactionCrashFixture(t)
			interrupted := fmt.Errorf("simulated process interruption at %s", checkpoint)
			err := ApplyObserved(paths, journal, newDB, func(name string) error {
				if name == checkpoint {
					return interrupted
				}
				return nil
			})
			if err != interrupted {
				t.Fatalf("expected injected interruption at %q, got %v", checkpoint, err)
			}

			committed := checkpoint == "committed_journal" || checkpoint == "stage_cleanup" || checkpoint == "transaction_cleanup"
			if err := Recover(paths); err != nil {
				t.Fatalf("first recovery failed: %v", err)
			}
			if err := Recover(paths); err != nil {
				t.Fatalf("second recovery failed: %v", err)
			}
			assertCrashState(t, paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink, committed)
		})
	}
}

func TestRecoveryKeepsJournalWhenRollbackSyncFails(t *testing.T) {
	paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink := newTransactionCrashFixture(t)
	interrupted := fmt.Errorf("simulated process interruption")
	err := ApplyObserved(paths, journal, newDB, func(name string) error {
		if name == "move:0" {
			return interrupted
		}
		return nil
	})
	if err != interrupted {
		t.Fatalf("expected interruption after first move, got %v", err)
	}

	syncFailed := false
	err = RecoverWithSync(paths, func(path string) error {
		if path == paths.Store && !syncFailed {
			syncFailed = true
			return fmt.Errorf("injected directory sync failure")
		}
		return platform.SyncDirectory(path)
	})
	if err == nil || !syncFailed {
		t.Fatalf("expected rollback sync failure, got err=%v syncFailed=%t", err, syncFailed)
	}
	assertPathExists(t, paths.Transaction, true)
	if err := Recover(paths); err != nil {
		t.Fatalf("retrying recovery failed: %v", err)
	}
	assertCrashState(t, paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink, false)
}

func TestTransactionRollbackErrorRetainsBothCauses(t *testing.T) {
	paths, journal, _, newDB, _, _, _, _, _, _, _, _, _, _ := newTransactionCrashFixture(t)
	secondMoveSource := journal.Moves[1].Source
	firstMoveSource := journal.Moves[0].Source
	err := ApplyObserved(paths, journal, newDB, func(name string) error {
		if name != "move:0" {
			return nil
		}
		if err := os.RemoveAll(secondMoveSource); err != nil {
			return err
		}
		if err := os.MkdirAll(firstMoveSource, 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(firstMoveSource, "blocker"), []byte("occupied"), 0o600)
	})
	if err == nil || !strings.Contains(err.Error(), "rollback failed") {
		t.Fatalf("expected mutation and rollback failures, got %v", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("error chain lost the initiating missing-source failure")
	}
	if !strings.Contains(err.Error(), "rollback failed") {
		t.Fatal("error does not retain rollback failure context")
	}
	if !errors.Is(err, os.ErrExist) {
		t.Fatal("error chain lost the rollback destination-exists failure")
	}
}

func newTransactionCrashFixture(t *testing.T) (platform.AppPaths, Journal, domain.Database, domain.Database, []byte, []byte, []byte, []byte, []byte, []byte, []byte, []byte, string, string) {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	for _, dir := range []string{paths.Set, paths.Store, paths.Profiles, paths.Staging, paths.Bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	profilePathDefault, _ := profilefiles.ProfilePath(paths.Profiles, "default.toml")
	profilePathNext, _ := profilefiles.ProfilePath(paths.Profiles, "next.toml")
	oldProfile := []byte(settingsformat.EncodeProfileTOML(nil))
	newProfile := []byte(settingsformat.EncodeProfileTOML([]string{"demo#2.0.0"}))
	if err := os.WriteFile(profilePathDefault, oldProfile, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePathNext, []byte(settingsformat.EncodeProfileTOML(nil)), 0o644); err != nil {
		t.Fatal(err)
	}
	oldCurrent, newCurrent := []byte("default.toml\n"), []byte("next.toml\n")
	if err := os.WriteFile(paths.CurrentProfile, oldCurrent, 0o600); err != nil {
		t.Fatal(err)
	}
	oldLock, newLock := []byte("default.toml\n"), []byte("next.toml\n")
	if err := os.WriteFile(paths.ProfilesLock, oldLock, 0o600); err != nil {
		t.Fatal(err)
	}
	oldSettings := []byte(settingsformat.EncodeSettingsTOML(domain.Settings{Channels: []domain.Channel{{Name: "main", URL: "https://example.org"}}}))
	newSettings := []byte(settingsformat.EncodeSettingsTOML(domain.Settings{Channels: []domain.Channel{{Name: "main", URL: "https://example.org"}}, Enabled: []string{"demo#2.0.0"}}))
	if err := os.WriteFile(paths.Settings, oldSettings, 0o644); err != nil {
		t.Fatal(err)
	}

	oldDB, newDB := store.EmptyDatabase(), store.EmptyDatabase()
	newDB.ProfileFrozen["next.toml"] = map[string]string{"demo": "2.0.0"}
	if err := store.SaveDatabase(paths.Database, oldDB); err != nil {
		t.Fatal(err)
	}
	databaseBackup, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}

	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-crash-")
	if err != nil {
		t.Fatal(err)
	}
	oldPackage := filepath.Join(paths.Store, "old-package")
	newPackageSource := filepath.Join(stageRoot, "new", "new-package")
	newPackage := filepath.Join(paths.Store, "new-package")
	oldPackageBackup := filepath.Join(stageRoot, "old", "old-package")
	for _, dir := range []string{oldPackage, filepath.Join(newPackageSource, "payload", "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(oldPackage, "old-marker"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newPackageSource, "payload", "bin", "demo"), []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldLink, newLink := filepath.Join(oldPackage, "payload", "bin", "demo"), filepath.Join(newPackage, "payload", "bin", "demo")
	if err := platform.AtomicSymlink(oldLink, filepath.Join(paths.Bin, "demo")); err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicSymlink(oldLink, filepath.Join(paths.Bin, "legacy-demo")); err != nil {
		t.Fatal(err)
	}
	lockChange, err := CaptureFileChange(paths.ProfilesLock, newLock, 0o600, false)
	if err != nil {
		t.Fatal(err)
	}
	journal := Journal{
		State:                 "prepared",
		StageRoot:             stageRoot,
		DatabaseExisted:       true,
		DatabaseBackup:        databaseBackup,
		SettingsChanged:       true,
		SettingsExisted:       true,
		SettingsBackup:        oldSettings,
		SettingsContent:       newSettings,
		ProfileChanged:        true,
		ProfileName:           "default.toml",
		ProfileExisted:        true,
		ProfileBackup:         oldProfile,
		ProfileContent:        newProfile,
		CurrentProfileChanged: true,
		CurrentProfileExisted: true,
		CurrentProfileBackup:  oldCurrent,
		CurrentProfileContent: newCurrent,
		Moves: []Move{
			{Kind: "remove", Source: oldPackage, Destination: oldPackageBackup},
			{Kind: "install", Source: newPackageSource, Destination: newPackage},
		},
		Links: []Link{
			{Name: "demo", OldTarget: oldLink, NewTarget: newLink},
			{Name: "legacy-demo", OldTarget: oldLink},
		},
		Files: []FileChange{lockChange},
	}
	return paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink
}

func assertCrashState(t *testing.T, paths platform.AppPaths, journal Journal, oldDB, newDB domain.Database, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock []byte, oldLink, newLink string, committed bool) {
	t.Helper()
	wantDB, wantSettings, wantProfile, wantCurrent, wantLock, wantLink := oldDB, oldSettings, oldProfile, oldCurrent, oldLock, oldLink
	oldPackageExists, newPackageExists := true, false
	if committed {
		wantDB, wantSettings, wantProfile, wantCurrent, wantLock, wantLink = newDB, newSettings, newProfile, newCurrent, newLock, newLink
		oldPackageExists, newPackageExists = false, true
	}
	wantDBBytes, err := platform.MarshalPythonJSON(wantDB)
	if err != nil {
		t.Fatal(err)
	}
	assertFileBytes(t, paths.Database, wantDBBytes)
	assertFileBytes(t, paths.Settings, wantSettings)
	assertFileBytes(t, filepath.Join(paths.Profiles, "default.toml"), wantProfile)
	assertFileBytes(t, paths.CurrentProfile, wantCurrent)
	assertFileBytes(t, paths.ProfilesLock, wantLock)
	gotLink, err := os.Readlink(filepath.Join(paths.Bin, "demo"))
	if err != nil || gotLink != wantLink {
		t.Fatalf("command link = %q, %v; want %q", gotLink, err, wantLink)
	}
	legacyPath := filepath.Join(paths.Bin, "legacy-demo")
	legacyTarget, legacyErr := os.Readlink(legacyPath)
	if committed {
		if !os.IsNotExist(legacyErr) {
			t.Fatalf("legacy command link should be removed after commit: target=%q err=%v", legacyTarget, legacyErr)
		}
	} else if legacyErr != nil || legacyTarget != oldLink {
		t.Fatalf("legacy command link = %q, %v; want %q", legacyTarget, legacyErr, oldLink)
	}
	assertPathExists(t, filepath.Join(paths.Store, "old-package"), oldPackageExists)
	assertPathExists(t, filepath.Join(paths.Store, "new-package"), newPackageExists)
	assertPathExists(t, journal.StageRoot, false)
	assertPathExists(t, paths.Transaction, false)
}

func assertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(want) {
		t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func assertPathExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Lstat(path)
	if want && err != nil {
		t.Fatalf("expected path %s to exist: %v", path, err)
	}
	if !want && !os.IsNotExist(err) {
		t.Fatalf("expected path %s to be absent; stat error: %v", path, err)
	}
}
