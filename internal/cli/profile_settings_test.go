package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/settingsformat"
)

func TestSettingsTOMLRoundTripAndManifestDeduplication(t *testing.T) {
	input := `channels = [
  { name = "main", url = "https://example.org/repo" },
]
enabled = [
  "demo#1.10.0",
  "Demo#1.10.0",
  "tool#2.0.0",
]
`
	settings, err := settingsformat.ParseSettingsTOML(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != 1 || settings.Channels[0].Name != "main" {
		t.Fatalf("unexpected channels: %#v", settings.Channels)
	}
	if len(settings.Enabled) != 2 || settings.Enabled[0] != "demo#1.10.0" || settings.Enabled[1] != "tool#2.0.0" {
		t.Fatalf("unexpected enabled list: %#v", settings.Enabled)
	}
	encoded := settingsformat.EncodeSettingsTOML(settings)
	again, err := settingsformat.ParseSettingsTOML(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Channels) != 1 || len(again.Enabled) != 2 {
		t.Fatalf("TOML round trip failed: %#v", again)
	}
}

func TestSettingsPreferNewerConflictingEnabledVersion(t *testing.T) {
	settings := Settings{
		Channels: []Channel{{Name: "main", URL: "https://example.org/repo"}},
		Enabled:  []string{"neofetch#1.0.0", "Neofetch#2.0.0"},
	}
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		t.Fatalf("normalize conflicting versions: %v", err)
	}
	if len(settings.Enabled) != 1 || settings.Enabled[0] != "neofetch#2.0.0" {
		t.Fatalf("newer enabled version was not selected: %#v", settings.Enabled)
	}
}

func TestProfileLoadWarnsForConflictingAndDuplicateEnabledVersions(t *testing.T) {
	paths := sandboxPaths(t)
	for _, profile := range []string{"conflict", "duplicate"} {
		if err := app.InstallProfile(paths, profile); err != nil {
			t.Fatalf("install profile %s: %v", profile, err)
		}
	}

	conflictPath, err := config.ProfilePath(paths, "conflict.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conflictPath, []byte(settingsformat.EncodeProfileTOML([]string{"python#3.14", "python#3.15"})), 0o644); err != nil {
		t.Fatal(err)
	}
	duplicatePath, err := config.ProfilePath(paths, "duplicate.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(duplicatePath, []byte(settingsformat.EncodeProfileTOML([]string{"python#3.14", "python#3.14"})), 0o644); err != nil {
		t.Fatal(err)
	}

	captureLoad := func(filename string) (Settings, string, error) {
		t.Helper()
		stderrPath := filepath.Join(t.TempDir(), "stderr.log")
		stderrFile, createErr := os.Create(stderrPath)
		if createErr != nil {
			t.Fatal(createErr)
		}
		previousStderr := os.Stderr
		os.Stderr = stderrFile
		settings, loadErr := config.LoadProfileSettings(paths, filename)
		os.Stderr = previousStderr
		if closeErr := stderrFile.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		warning, readErr := os.ReadFile(stderrPath)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return settings, string(warning), loadErr
	}

	conflict, conflictWarning, err := captureLoad("conflict.toml")
	if err != nil {
		t.Fatalf("load conflicting profile: %v", err)
	}
	if len(conflict.Enabled) != 1 || conflict.Enabled[0] != "python#3.15" {
		t.Fatalf("profile did not keep the newer version: %#v", conflict.Enabled)
	}
	if !strings.Contains(conflictWarning, "warning: profile conflict.toml contains conflicting versions for python") || !strings.Contains(conflictWarning, "newer version python#3.15 takes priority") {
		t.Fatalf("missing conflict priority warning: %q", conflictWarning)
	}

	duplicate, duplicateWarning, err := captureLoad("duplicate.toml")
	if err != nil {
		t.Fatalf("load duplicate profile: %v", err)
	}
	if len(duplicate.Enabled) != 1 || duplicate.Enabled[0] != "python#3.14" {
		t.Fatalf("duplicate enabled version was not deduplicated: %#v", duplicate.Enabled)
	}
	if !strings.Contains(duplicateWarning, "warning: profile duplicate.toml repeats python#3.14; duplicate entry will be ignored") {
		t.Fatalf("missing duplicate warning: %q", duplicateWarning)
	}
}

func TestLegacyChannelsMigrationBootstrapsProfile(t *testing.T) {
	paths := sandboxPaths(t)
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := []byte(`{"channels":[{"name":"main","url":"https://repo.example"}]}`)
	if err := os.WriteFile(paths.Channels, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	// SPKG migration may append the default snowpkg channel after "main".
	if len(settings.Channels) < 1 || settings.Channels[0].Name != "main" {
		t.Fatalf("legacy channel was not migrated: %#v", settings)
	}
	if _, err := os.Stat(paths.Settings); !os.IsNotExist(err) {
		t.Fatalf("legacy settings file should not be recreated: %v", err)
	}
	if _, exists, err := config.ReadChannels(paths.Channels); err != nil || !exists {
		t.Fatalf("channel data was not retained: exists=%t err=%v", exists, err)
	}
	if _, err := config.ReadProfileLock(paths); err != nil {
		t.Fatalf("default profile was not bootstrapped: %v", err)
	}
}

func TestLegacyChannelsMigrationDoesNotOverwriteCorruptFile(t *testing.T) {
	paths := sandboxPaths(t)
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := []byte(`{"channels":[`)
	if err := os.WriteFile(paths.Channels, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadSettings(paths); err == nil {
		t.Fatal("corrupted legacy configuration should be rejected")
	}
	if _, err := os.Stat(paths.Settings); !os.IsNotExist(err) {
		t.Fatal("failed migration must not create an empty settings.toml")
	}
	persisted, err := os.ReadFile(paths.Channels)
	if err != nil || !bytes.Equal(persisted, legacy) {
		t.Fatal("failed migration changed the legacy file")
	}
}

func TestLoadSettingsMigratesLegacyPlaceholder(t *testing.T) {
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Settings, []byte("enabled = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatalf("legacy placeholder should migrate: %v", err)
	}
	expectedDefaults := settingsformat.DefaultSettings()
	for i := range expectedDefaults.Channels {
		expectedDefaults.Channels[i] = domain.DefaultChannel(expectedDefaults.Channels[i])
	}
	if len(settings.Enabled) != 0 {
		t.Fatalf("expected no enabled packages after migration, got %#v", settings.Enabled)
	}
	if len(settings.Channels) != len(expectedDefaults.Channels) {
		t.Fatalf("expected %d platform-default channels after migration, got %#v", len(expectedDefaults.Channels), settings.Channels)
	}
	for i := range expectedDefaults.Channels {
		if settings.Channels[i] != expectedDefaults.Channels[i] {
			t.Fatalf("expected platform-default channel %#v, got %#v", expectedDefaults.Channels[i], settings.Channels[i])
		}
	}
	archived, err := os.ReadFile(paths.Settings + ".migrated")
	if err != nil || string(archived) != "enabled = true\n" {
		t.Fatalf("legacy placeholder was not preserved in its migration archive: %q err=%v", archived, err)
	}
	if _, exists, err := config.ReadChannels(paths.Channels); err != nil || !exists {
		t.Fatalf("platform default channels were not persisted: exists=%t err=%v", exists, err)
	}
	if _, err := os.Lstat(paths.Settings); !os.IsNotExist(err) {
		t.Fatalf("migrated placeholder remained at the active settings path: %v", err)
	}
}

func TestProfileLegacyEnabledSyntaxIsNormalized(t *testing.T) {
	paths := sandboxPaths(t)
	if err := app.InstallProfile(paths, "legacy"); err != nil {
		t.Fatal(err)
	}
	path, err := config.ProfilePath(paths, "legacy.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[profile]\nenabled = ['neofetch==7.1.0-1']\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadNamedSettings(paths, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Enabled) != 1 || settings.Enabled[0] != "neofetch#7.1.0-1" {
		t.Fatalf("legacy enabled entry was not normalized: %#v", settings.Enabled)
	}
	// LEG-03: load migrates in memory only; the on-disk file is rewritten
	// (in canonical form) only by a writable commit, not by loading.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "[profile]\nenabled = ['neofetch==7.1.0-1']\n" {
		t.Fatalf("load rewrote the profile file: %q", raw)
	}
}

func TestChannelMultiInstallAndRemoveAreAtomic(t *testing.T) {
	paths := sandboxPaths(t)
	initial := Settings{Channels: []Channel{{Name: "base", URL: "https://example.org/base"}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, initial); err != nil {
		t.Fatal(err)
	}
	baseline, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}

	// Different URLs may derive the same channel name. Reject the whole request.
	err = config.ChannelInstallMany(paths, []string{"https://github.com/one/shared", "https://gitlab.com/two/shared"})
	if err == nil {
		t.Fatal("expected derived-name collision to fail")
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != len(baseline.Channels) {
		t.Fatalf("failed multi-install partially changed channels: %#v", settings.Channels)
	}
	for i := range baseline.Channels {
		if settings.Channels[i] != baseline.Channels[i] {
			t.Fatalf("failed multi-install changed existing channels: %#v", settings.Channels)
		}
	}

	if err := config.ChannelInstallMany(paths, []string{"https://example.org/alpha", "https://example.org/beta", "https://example.org/alpha"}); err != nil {
		t.Fatalf("multi-install with repeated identical URL failed: %v", err)
	}
	settings, err = config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != len(baseline.Channels)+2 {
		t.Fatalf("expected two unique channels to be added, got %#v", settings.Channels)
	}

	// A missing name must prevent removal of every requested channel.
	err = config.ChannelRemoveMany(paths, []string{"alpha", "missing"})
	if err == nil {
		t.Fatal("expected removal of missing channel to fail")
	}
	settings, err = config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != len(baseline.Channels)+2 {
		t.Fatalf("failed multi-remove partially changed channels: %#v", settings.Channels)
	}
	if err := config.ChannelRemoveMany(paths, []string{"alpha", "beta", "alpha"}); err != nil {
		t.Fatalf("multi-remove failed: %v", err)
	}
	settings, err = config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != len(baseline.Channels) {
		t.Fatalf("multi-remove left unexpected channels: %#v", settings.Channels)
	}
	for i := range baseline.Channels {
		if settings.Channels[i] != baseline.Channels[i] {
			t.Fatalf("multi-remove changed an unrequested channel: %#v", settings.Channels)
		}
	}
}
