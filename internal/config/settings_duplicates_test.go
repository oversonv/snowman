package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/settingsformat"
)

func captureStderr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	stderrPath := filepath.Join(t.TempDir(), "stderr.log")
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = stderrFile
	callErr := fn()
	os.Stderr = previous
	if err := stderrFile.Close(); err != nil {
		t.Fatal(err)
	}
	warning, err := os.ReadFile(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(warning), callErr
}

func TestNormalizeDuplicateChannelWarnsAndFirstWins(t *testing.T) {
	settings := domain.Settings{
		Channels: []domain.Channel{
			{Name: "main", URL: "https://first.example/repo", Distribution: "stable", Component: "main", Architecture: "amd64"},
			{Name: "main", URL: "https://second.example/repo", Distribution: "stable", Component: "main", Architecture: "amd64"},
		},
		Enabled: []string{},
	}
	warning, err := captureStderr(t, func() error {
		return settingsformat.NormalizeSettings(&settings)
	})
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if len(settings.Channels) != 1 || settings.Channels[0].URL != "https://first.example/repo" {
		t.Fatalf("first channel should win deterministically: %#v", settings.Channels)
	}
	if !strings.Contains(warning, "duplicate channel") || !strings.Contains(warning, "main") || !strings.Contains(warning, "https://second.example/repo") {
		t.Fatalf("missing duplicate-channel warning naming dropped entry: %q", warning)
	}
}

func duplicateTestPaths(t *testing.T) platform.AppPaths {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PREFIX", t.TempDir())
	paths := platform.PathsForHome(t.TempDir())
	if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestLoadSettingsReadOnlyWarnsConflictingEnabled(t *testing.T) {
	paths := duplicateTestPaths(t)
	channels := []domain.Channel{{Name: "main", URL: "https://example.org/repo", Distribution: "stable", Component: "main", Architecture: "amd64"}}
	if err := WriteChannels(paths.Channels, channels); err != nil {
		t.Fatal(err)
	}
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML([]string{"python#3.14", "python#3.15"})), 0o644); err != nil {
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
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "python#3.15" {
		t.Fatalf("newer enabled version should win: %#v", loaded.Enabled)
	}
	if !strings.Contains(warning, "conflicting versions for python") || !strings.Contains(warning, "python#3.15") {
		t.Fatalf("missing conflicting-enabled warning on read-only load: %q", warning)
	}
}

func TestLoadSettingsReadOnlyWarnsDuplicateChannels(t *testing.T) {
	paths := duplicateTestPaths(t)
	channels := []domain.Channel{
		{Name: "main", URL: "https://first.example/repo", Distribution: "stable", Component: "main", Architecture: "amd64"},
		{Name: "main", URL: "https://second.example/repo", Distribution: "stable", Component: "main", Architecture: "amd64"},
	}
	if err := WriteChannels(paths.Channels, channels); err != nil {
		t.Fatal(err)
	}
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML([]string{})), 0o644); err != nil {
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
	// SPKG migration may append the default snowpkg channel after "main".
	if len(loaded.Channels) < 1 || loaded.Channels[0].URL != "https://first.example/repo" {
		t.Fatalf("first channel should win: %#v", loaded.Channels)
	}
	if !strings.Contains(warning, "duplicate channel") || !strings.Contains(warning, "https://second.example/repo") {
		t.Fatalf("missing duplicate-channel warning on read-only load: %q", warning)
	}
}

func TestLoadSettingsReadOnlyWarnsLegacyChannelDroppedByMerge(t *testing.T) {
	paths := duplicateTestPaths(t)
	channels := []domain.Channel{{Name: "main", URL: "https://current.example/repo", Distribution: "stable", Component: "main", Architecture: "amd64"}}
	if err := WriteChannels(paths.Channels, channels); err != nil {
		t.Fatal(err)
	}
	legacy := "channels = [\n  { name = \"main\", url = \"https://legacy.example/repo\", distribution = \"stable\", component = \"main\", architecture = \"amd64\", keyring = \"\" },\n]\nenabled = []\n"
	if err := os.WriteFile(paths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML([]string{})), 0o644); err != nil {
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
	if len(loaded.Channels) < 1 || loaded.Channels[0].URL != "https://current.example/repo" {
		t.Fatalf("current channel should win over legacy: %#v", loaded.Channels)
	}
	if !strings.Contains(warning, "duplicate channel") || !strings.Contains(warning, "https://legacy.example/repo") {
		t.Fatalf("missing warning for legacy channel dropped by merge: %q", warning)
	}
}

// INT-13: a profile/settings file with a key from a newer snowman must
// load (read-only path included) with a warning, not a fatal error.
func TestLoadSettingsReadOnlyWarnsUnknownProfileKey(t *testing.T) {
	paths := duplicateTestPaths(t)
	channels := []domain.Channel{{Name: "main", URL: "https://example.org/repo", Distribution: "stable", Component: "main", Architecture: "amd64"}}
	if err := WriteChannels(paths.Channels, channels); err != nil {
		t.Fatal(err)
	}
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	raw := "[profile]\nenabled = [\"demo#1.0\"]\nfuture_option = true\n"
	if err := os.WriteFile(profilePath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	var loaded domain.Settings
	warning, err := captureStderr(t, func() error {
		var loadErr error
		loaded, loadErr = LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load with unknown profile key: %v", err)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "demo#1.0" {
		t.Fatalf("enabled should survive unknown key: %#v", loaded.Enabled)
	}
	if !strings.Contains(warning, "unknown TOML field") || !strings.Contains(warning, "future_option") {
		t.Fatalf("missing unknown-key warning: %q", warning)
	}
}

func TestLoadSettingsReadOnlyWarnsUnknownLegacySettingsKey(t *testing.T) {
	paths := duplicateTestPaths(t)
	channels := []domain.Channel{{Name: "main", URL: "https://example.org/repo", Distribution: "stable", Component: "main", Architecture: "amd64"}}
	if err := WriteChannels(paths.Channels, channels); err != nil {
		t.Fatal(err)
	}
	legacy := "channels = []\nenabled = []\nfuture_opt = \"x\"\n"
	if err := os.WriteFile(paths.Settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML([]string{})), 0o644); err != nil {
		t.Fatal(err)
	}
	var loaded domain.Settings
	warning, err := captureStderr(t, func() error {
		var loadErr error
		loaded, loadErr = LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load with unknown legacy settings key: %v", err)
	}
	if len(loaded.Channels) < 1 || loaded.Channels[0].Name != "main" {
		t.Fatalf("channels should survive unknown legacy key: %#v", loaded.Channels)
	}
	if !strings.Contains(warning, "unknown TOML field") || !strings.Contains(warning, "future_opt") {
		t.Fatalf("missing unknown-key warning: %q", warning)
	}
}

// SEC-07: installing a non-loopback plain-HTTP channel still succeeds
// (warn, not refuse) and warns at install time via NormalizeSettings.
// The URL is unique to this test so the process-wide warn-once set has
// not seen it before.
func TestChannelInstallPlainHTTPWarnsAndInstalls(t *testing.T) {
	paths := duplicateTestPaths(t)
	const rawURL = "http://198.51.100.77/apt/sec07mirror"
	warning, err := captureStderr(t, func() error {
		return ChannelInstallMany(paths, []string{rawURL})
	})
	if err != nil {
		t.Fatalf("plain-HTTP channel install must succeed: %v", err)
	}
	if !strings.Contains(warning, "plain HTTP") || !strings.Contains(warning, rawURL) {
		t.Fatalf("install-time plain-HTTP warning missing: %q", warning)
	}
	channels, exists, err := ReadChannels(paths.Channels)
	if err != nil || !exists {
		t.Fatalf("ReadChannels after install: exists=%v err=%v", exists, err)
	}
	found := false
	for _, ch := range channels {
		if ch.URL == rawURL {
			found = true
		}
	}
	if !found {
		t.Fatalf("installed plain-HTTP channel not persisted: %#v", channels)
	}
}
