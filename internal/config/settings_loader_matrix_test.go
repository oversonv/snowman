package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/settingsformat"
)

// LEG-11 loader matrix: pins the behavior of every loader variant
// (writable Load* via EnsureConfiguration+LoadProfileSettings vs dry-run
// loadSettingsReadOnly) after extracting their shared sub-steps. The
// intentional divergences pinned here: read-only never writes/migrates
// and synthesizes missing profiles/channels; writable migrates legacy
// settings.toml and synthesizes the default profile; strict
// LoadProfileSettings errors where the read-only loader synthesizes.

func matrixPaths(t *testing.T, createDirs bool) platform.AppPaths {
	t.Helper()
	paths := platform.PathsForHome(t.TempDir())
	if createDirs {
		if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(paths.Set, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func matrixChannel(name, url string) domain.Channel {
	return domain.Channel{Name: name, URL: url, Distribution: "stable", Component: "main", Architecture: "amd64"}
}

func writeMatrixProfile(t *testing.T, paths platform.AppPaths, filename string, enabled []string) {
	t.Helper()
	path, err := ProfilePath(paths, filename)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(settingsformat.EncodeProfileTOML(enabled)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertAppError(t *testing.T, err error, code, detail string) {
	t.Helper()
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != code || appErr.Detail != detail {
		t.Fatalf("err = %v, want %s %q", err, code, detail)
	}
}

func assertNotExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should not exist (err=%v)", path, err)
	}
}

func TestLoaderMatrixReadOnlyNoFilesCreatesNothing(t *testing.T) {
	paths := matrixPaths(t, false)
	loaded, err := LoadSettingsWithOptions(paths, true)
	if err != nil {
		t.Fatalf("read-only load with no files: %v", err)
	}
	if loaded.ProfileName != "default.toml" {
		t.Fatalf("synthesized profile = %q, want default.toml", loaded.ProfileName)
	}
	if len(loaded.Enabled) != 0 {
		t.Fatalf("enabled = %#v, want empty", loaded.Enabled)
	}
	assertNotExists(t, paths.Set)
	assertNotExists(t, paths.Profiles)
	assertNotExists(t, paths.Settings)
	assertNotExists(t, paths.Channels)
}

func TestLoaderMatrixWritableNoFilesSynthesizesDefault(t *testing.T) {
	paths := matrixPaths(t, false)
	loaded, err := LoadSettings(paths)
	if err != nil {
		t.Fatalf("writable load with no files: %v", err)
	}
	if loaded.ProfileName != "default.toml" || len(loaded.Enabled) != 0 {
		t.Fatalf("loaded = %#v", loaded)
	}
	for _, path := range []string{paths.Channels, filepath.Join(paths.Profiles, "default.toml"), paths.ProfilesLock, paths.CurrentProfile} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("writable load should create %s: %v", path, err)
		}
	}
}

func TestLoaderMatrixReadOnlyNamedMissingSynthesizesWritableErrors(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadNamedSettingsWithOptions(paths, "work", true)
	if err != nil {
		t.Fatalf("read-only named load: %v", err)
	}
	if loaded.ProfileName != "work.toml" || len(loaded.Enabled) != 0 {
		t.Fatalf("read-only named load = %#v", loaded)
	}
	workPath, err := ProfilePath(paths, "work.toml")
	if err != nil {
		t.Fatal(err)
	}
	assertNotExists(t, workPath)

	_, err = LoadNamedSettings(paths, "work")
	assertAppError(t, err, "invalid_config", "profile must be a regular file: work.toml")
}

func TestLoaderMatrixWritableMigratesLegacyReadOnlyDoesNot(t *testing.T) {
	legacy := "channels = [\n  { name = \"main\", url = \"https://legacy.example/repo\", distribution = \"stable\", component = \"main\", architecture = \"amd64\", keyring = \"\" },\n]\nenabled = [\"demo#1.0\"]\n"

	readOnlyPaths := matrixPaths(t, true)
	if err := os.WriteFile(readOnlyPaths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSettingsWithOptions(readOnlyPaths, true)
	if err != nil {
		t.Fatalf("read-only legacy load: %v", err)
	}
	// Legacy channels merge ahead of the synthesized defaults (termux on
	// android), which stay unless the legacy file shadows the same name.
	if len(loaded.Channels) == 0 || loaded.Channels[0].URL != "https://legacy.example/repo" {
		t.Fatalf("read-only should merge legacy channels in memory: %#v", loaded.Channels)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "demo#1.0" {
		t.Fatalf("read-only should merge legacy enabled: %#v", loaded.Enabled)
	}
	if _, err := os.Lstat(readOnlyPaths.Settings); err != nil {
		t.Fatalf("read-only must not migrate legacy settings: %v", err)
	}
	assertNotExists(t, readOnlyPaths.Settings+".migrated")
	assertNotExists(t, readOnlyPaths.Channels)
	assertNotExists(t, filepath.Join(readOnlyPaths.Profiles, "default.toml"))

	writablePaths := matrixPaths(t, true)
	if err := os.WriteFile(writablePaths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadSettings(writablePaths)
	if err != nil {
		t.Fatalf("writable legacy load: %v", err)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "demo#1.0" {
		t.Fatalf("writable should migrate legacy enabled: %#v", loaded.Enabled)
	}
	assertNotExists(t, writablePaths.Settings)
	if _, err := os.Lstat(writablePaths.Settings + ".migrated"); err != nil {
		t.Fatalf("writable should archive legacy settings: %v", err)
	}
	if _, err := os.Lstat(writablePaths.Channels); err != nil {
		t.Fatalf("writable should write channels.json: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(writablePaths.Profiles, "default.toml"))
	if err != nil || !strings.Contains(string(raw), "demo#1.0") {
		t.Fatalf("migrated default profile = %q, %v", raw, err)
	}
}

func TestLoaderMatrixReadOnlyLegacyEnabledDroppedWarns(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	writeMatrixProfile(t, paths, "default.toml", []string{"demo#1.0", "other#2.0"})
	legacy := "channels = []\nenabled = [\"demo#9.9\", \"extra#3.0\"]\n"
	if err := os.WriteFile(paths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	var loaded domain.Settings
	warning, err := captureStderr(t, func() error {
		var loadErr error
		loaded, loadErr = LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load: %v", err)
	}
	// Profile entry wins over the legacy duplicate; the non-duplicate
	// legacy entry still merges in.
	want := []string{"demo#1.0", "extra#3.0", "other#2.0"}
	if strings.Join(loaded.Enabled, ",") != strings.Join(want, ",") {
		t.Fatalf("enabled = %#v, want %#v", loaded.Enabled, want)
	}
	if !strings.Contains(warning, "legacy enabled entry demo#9.9 ignored") {
		t.Fatalf("missing dropped-legacy-enabled warning: %q", warning)
	}
}

// LEG-03: a legacy name==version enabled entry in the profile file is
// migrated to canonical form in memory on load (both loader paths funnel
// through NormalizeSettings) with a warning naming both forms, and the
// read-only path leaves the file untouched.
func TestLoaderMatrixLegacyEnabledSyntaxMigratesWithWarning(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	writeMatrixProfile(t, paths, "default.toml", []string{"demo==1.0"})
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}

	var loaded domain.Settings
	warning, err := captureStderr(t, func() error {
		var loadErr error
		loaded, loadErr = LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load: %v", err)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "demo#1.0" {
		t.Fatalf("enabled = %#v, want [demo#1.0]", loaded.Enabled)
	}
	if !strings.Contains(warning, `legacy enabled entry "demo==1.0" migrated to "demo#1.0"`) {
		t.Fatalf("missing legacy-migration warning: %q", warning)
	}
	after, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("read-only load rewrote the profile file: %q", after)
	}
}

func TestLoaderMatrixCorruptedProfileIsDeferredOnlyOnCommandLoad(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte("[profile]\nenabled = \"not-an-array\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSettingsWithOptions(paths, true)
	if err != nil {
		t.Fatalf("deferred command load: %v", err)
	}
	if !strings.Contains(loaded.ProfileDeclarationError, "default.toml: profile.enabled must be a TOML array") {
		t.Fatalf("deferred declaration error = %q", loaded.ProfileDeclarationError)
	}
	_, err = LoadProfileSettings(paths, "default.toml")
	assertAppError(t, err, "invalid_config", "default.toml: profile.enabled must be a TOML array")
}

func TestLoaderMatrixCorruptedLegacyErrorsBothPaths(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := os.WriteFile(paths.Settings, []byte("channels = [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadSettingsWithOptions(paths, true)
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "invalid_config" {
		t.Fatalf("read-only corrupted legacy err = %v, want invalid_config", err)
	}
	_, err = LoadSettings(paths)
	appErr, ok = apperrors.As(err)
	if !ok || appErr.Code != "invalid_config" {
		t.Fatalf("writable corrupted legacy err = %v, want invalid_config", err)
	}
	if _, statErr := os.Lstat(paths.Settings); statErr != nil {
		t.Fatalf("failed migration must not archive legacy settings: %v", statErr)
	}
}

func TestLoaderMatrixCurrentMarkerVsLock(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	writeMatrixProfile(t, paths, "default.toml", []string{"demo#1.0"})
	writeMatrixProfile(t, paths, "work.toml", []string{"demo#2.0"})
	if err := os.WriteFile(paths.ProfilesLock, []byte("default.toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.CurrentProfile, []byte("work.toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSettingsWithOptions(paths, true)
	if err != nil || loaded.ProfileName != "work.toml" {
		t.Fatalf("read-only current load = %#v, %v; want work.toml", loaded, err)
	}
	loaded, err = LoadDefaultSettingsWithOptions(paths, true)
	if err != nil || loaded.ProfileName != "default.toml" {
		t.Fatalf("read-only default load = %#v, %v; want default.toml", loaded, err)
	}
	loaded, err = LoadEnvironmentSettingsWithOptions(paths, "default", true)
	if err != nil || loaded.ProfileName != "default.toml" {
		t.Fatalf("read-only environment load = %#v, %v; want default.toml", loaded, err)
	}
	loaded, err = LoadSettings(paths)
	if err != nil || loaded.ProfileName != "work.toml" {
		t.Fatalf("writable current load = %#v, %v; want work.toml", loaded, err)
	}
}

func TestLoaderMatrixReadOnlyNoDefaultProfileNotFoundWritablePicksNewest(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	writeMatrixProfile(t, paths, "work.toml", []string{"demo#1.0"})
	_, err := LoadSettingsWithOptions(paths, true)
	assertAppError(t, err, "profile_not_found", "default")

	loaded, err := LoadSettings(paths)
	if err != nil {
		t.Fatalf("writable load should adopt newest profile: %v", err)
	}
	if loaded.ProfileName != "work.toml" {
		t.Fatalf("writable profile = %q, want work.toml", loaded.ProfileName)
	}
}

func TestLoaderMatrixStrictMissingChannelsErrorsReadOnlySynthesizes(t *testing.T) {
	paths := matrixPaths(t, true)
	writeMatrixProfile(t, paths, "default.toml", []string{"demo#1.0"})
	_, err := LoadProfileSettings(paths, "default.toml")
	assertAppError(t, err, "invalid_config", "channels.json is missing")

	loaded, err := LoadSettingsWithOptions(paths, true)
	if err != nil {
		t.Fatalf("read-only load with synthesized channels: %v", err)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "demo#1.0" {
		t.Fatalf("enabled = %#v", loaded.Enabled)
	}
	assertNotExists(t, paths.Channels)
}

func TestLoaderMatrixStrictLoadProfileSettingsWarnsUnknownKeyAndConflicts(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	raw := "[profile]\nenabled = [\"demo#1.0\", \"demo#2.0\"]\nfuture_option = true\n"
	if err := os.WriteFile(profilePath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	var loaded domain.Settings
	warning, err := captureStderr(t, func() error {
		var loadErr error
		loaded, loadErr = LoadProfileSettings(paths, "default.toml")
		return loadErr
	})
	if err != nil {
		t.Fatalf("strict load: %v", err)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "demo#2.0" {
		t.Fatalf("enabled = %#v, want newest only", loaded.Enabled)
	}
	if !strings.Contains(warning, "unknown TOML field") || !strings.Contains(warning, "future_option") {
		t.Fatalf("missing unknown-key warning on strict load: %q", warning)
	}
	if !strings.Contains(warning, "conflicting versions for demo") {
		t.Fatalf("missing conflicting-version warning on strict load: %q", warning)
	}
}

// LEG-01 (option C): the read-only loader merges a legacy settings.toml in
// memory but never migrates it, so a successful read-only load must warn that
// the file is deprecated, name it, and point at the writable migration path.
// The writable loader migrates+archives the file instead, so it must not
// emit the deprecation warning, and a read-only load with no legacy file
// must not warn either.

func TestLoaderMatrixReadOnlyLegacyDeprecationWarnsNamingFile(t *testing.T) {
	resetLegacySettingsDeprecationWarnings()
	paths := matrixPaths(t, true)
	legacy := "channels = []\nenabled = [\"demo#1.0\"]\n"
	if err := os.WriteFile(paths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	var loaded domain.Settings
	warning, err := captureStderr(t, func() error {
		var loadErr error
		loaded, loadErr = LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only legacy load: %v", err)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "demo#1.0" {
		t.Fatalf("legacy enabled should still merge in memory: %#v", loaded.Enabled)
	}
	if !strings.Contains(warning, "deprecated") || !strings.Contains(warning, paths.Settings) {
		t.Fatalf("deprecation warning must name the legacy file %s: %q", paths.Settings, warning)
	}
	if !strings.Contains(warning, "next major version") {
		t.Fatalf("deprecation warning must state the removal horizon: %q", warning)
	}
	// Warning only: read-only still must not migrate/write anything.
	if _, err := os.Lstat(paths.Settings); err != nil {
		t.Fatalf("read-only must not migrate legacy settings: %v", err)
	}
	assertNotExists(t, paths.Settings+".migrated")
}

func TestLoaderMatrixReadOnlyNoLegacyNoDeprecationWarning(t *testing.T) {
	resetLegacySettingsDeprecationWarnings()
	paths := matrixPaths(t, true)
	warning, err := captureStderr(t, func() error {
		_, loadErr := LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load with no legacy file: %v", err)
	}
	if strings.Contains(warning, "deprecated legacy settings") {
		t.Fatalf("no deprecation warning without a legacy file: %q", warning)
	}
}

func TestLoaderMatrixWritableLegacyNoDeprecationWarning(t *testing.T) {
	resetLegacySettingsDeprecationWarnings()
	paths := matrixPaths(t, true)
	legacy := "channels = []\nenabled = [\"demo#1.0\"]\n"
	if err := os.WriteFile(paths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	warning, err := captureStderr(t, func() error {
		_, loadErr := LoadSettings(paths)
		return loadErr
	})
	if err != nil {
		t.Fatalf("writable legacy load: %v", err)
	}
	if strings.Contains(warning, "deprecated legacy settings") {
		t.Fatalf("writable load migrates instead of warning: %q", warning)
	}
	assertNotExists(t, paths.Settings)
	if _, err := os.Lstat(paths.Settings + ".migrated"); err != nil {
		t.Fatalf("writable should archive legacy settings: %v", err)
	}
}

// LEG-01 V1 (police): one CLI invocation can reload settings several times
// (dry-run flows reload in the app layer after the cli load), so the
// deprecation warning must fire at most once per process per legacy file,
// while a different legacy file still warns.

func TestLoaderMatrixReadOnlyLegacyDeprecationWarnsOncePerProcessPerFile(t *testing.T) {
	resetLegacySettingsDeprecationWarnings()
	legacy := "channels = []\nenabled = [\"demo#1.0\"]\n"

	paths := matrixPaths(t, true)
	if err := os.WriteFile(paths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	otherPaths := matrixPaths(t, true)
	if err := os.WriteFile(otherPaths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}

	warning, err := captureStderr(t, func() error {
		for i := 0; i < 3; i++ {
			if _, loadErr := LoadSettingsWithOptions(paths, true); loadErr != nil {
				return loadErr
			}
		}
		_, loadErr := LoadSettingsWithOptions(otherPaths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only legacy loads: %v", err)
	}
	if count := strings.Count(warning, "deprecated legacy settings file"); count != 2 {
		t.Fatalf("expected exactly 1 warning per legacy file (3 loads of the same file + 1 of another), got %d: %q", count, warning)
	}
	if !strings.Contains(warning, paths.Settings) || !strings.Contains(warning, otherPaths.Settings) {
		t.Fatalf("each distinct legacy file must be named once: %q", warning)
	}
}

// LEG-01 V2 (police): the warning must not claim a merge when the legacy
// file contributed nothing. An explicit empty channels/enabled file merges
// nothing, and the "enabled = true" placeholder resolves to the same
// defaults the read-only loader synthesizes anyway when channels.json is
// absent — neither may warn. A legacy channel that genuinely survives the
// merge (legacy-first, no channels.json) must warn even with empty enabled.

func TestLoaderMatrixReadOnlyEmptyLegacyFileNoDeprecationWarning(t *testing.T) {
	resetLegacySettingsDeprecationWarnings()
	paths := matrixPaths(t, true)
	if err := os.WriteFile(paths.Settings, []byte("channels = []\nenabled = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	warning, err := captureStderr(t, func() error {
		_, loadErr := LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load with empty legacy file: %v", err)
	}
	if strings.Contains(warning, "deprecated legacy settings file") {
		t.Fatalf("empty legacy file contributed nothing and must not warn: %q", warning)
	}
}

func TestLoaderMatrixReadOnlyPlaceholderLegacyNoDeprecationWarning(t *testing.T) {
	resetLegacySettingsDeprecationWarnings()
	paths := matrixPaths(t, true)
	if err := os.WriteFile(paths.Settings, []byte("enabled = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	warning, err := captureStderr(t, func() error {
		_, loadErr := LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load with placeholder legacy file: %v", err)
	}
	if strings.Contains(warning, "deprecated legacy settings file") {
		t.Fatalf("placeholder legacy file adds nothing beyond synthesized defaults and must not warn: %q", warning)
	}
}

func TestLoaderMatrixReadOnlyLegacyChannelContributionWarns(t *testing.T) {
	resetLegacySettingsDeprecationWarnings()
	paths := matrixPaths(t, true)
	legacy := "channels = [\n  { name = \"main\", url = \"https://legacy.example/repo\", distribution = \"stable\", component = \"main\", architecture = \"amd64\", keyring = \"\" },\n]\nenabled = []\n"
	if err := os.WriteFile(paths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	var loaded domain.Settings
	warning, err := captureStderr(t, func() error {
		var loadErr error
		loaded, loadErr = LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load with contributing legacy channel: %v", err)
	}
	if len(loaded.Channels) == 0 || loaded.Channels[0].URL != "https://legacy.example/repo" {
		t.Fatalf("legacy channel should survive legacy-first merge: %#v", loaded.Channels)
	}
	if !strings.Contains(warning, "deprecated legacy settings file") || !strings.Contains(warning, paths.Settings) {
		t.Fatalf("surviving legacy channel must trigger the deprecation warning naming the file: %q", warning)
	}
}
