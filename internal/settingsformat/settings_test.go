package settingsformat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func captureSettingsStderr(t *testing.T, fn func()) string {
	t.Helper()
	stderrPath := filepath.Join(t.TempDir(), "stderr.log")
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = stderrFile
	fn()
	os.Stderr = previous
	if err := stderrFile.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSettingsParserRejectsRemovedRepositoryFields(t *testing.T) {
	inputs := []string{
		`channels = [{ name = "old", url = "https://example.invalid/repo", format = "apt" }]`,
		`channels = [{ name = "old", url = "https://example.invalid/repo", distribution = "stable" }]`,
		`channels = [{ name = "old", url = "https://example.invalid/repo", component = "main" }]`,
		`channels = [{ name = "old", url = "https://example.invalid/repo", architecture = "arm64" }]`,
	}
	for _, input := range inputs {
		if _, err := ParseSettingsTOML(input); err == nil {
			t.Errorf("legacy repository field was accepted: %s", input)
		}
	}
}

func TestSettingsParserAcceptsStandardSPKGChannelTables(t *testing.T) {
	input := `[[channels]]
name = "custom"
url = "https://example.invalid/snowpkg"
keyring = "/keys/snowpkg.gpg"

enabled = []
`
	settings, err := ParseSettingsTOML(input)
	if err != nil {
		t.Fatalf("standard TOML [[channels]] syntax was rejected: %v", err)
	}
	if err := NormalizeSettings(&settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != 1 || settings.Channels[0].Name != "custom" || settings.Channels[0].Keyring != "/keys/snowpkg.gpg" {
		t.Fatalf("unexpected parsed channel: %#v", settings.Channels)
	}
}

func TestSettingsParserRejectsMixedChannelTableSyntax(t *testing.T) {
	input := `channels = []
[[channels]]
name = "custom"
url = "https://example.invalid/snowpkg"
`
	if _, err := ParseSettingsTOML(input); err == nil {
		t.Fatal("mixed channels array and array-table syntax was accepted")
	}
}

// INT-13: unknown keys (e.g. written by a newer snowman, or a typo) warn
// and are ignored instead of bricking every command; known keys with
// wrong types and malformed TOML remain fatal.
func TestSettingsUnknownKeysWarnAndIgnore(t *testing.T) {
	cases := map[string]string{
		"top level":          "channels = []\nenabled = []\nfuture_opt = \"x\"\n",
		"typo of known key":  "channels = []\nenbled = []\n",
		"unknown table":      "channels = []\n[telemetry]\nendpoint = \"https://example.invalid\"\n",
		"unknown dotted key": "channels = []\nenabled = []\nchannel.mirror = \"https://mirror.invalid\"\n",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			var settings domain.Settings
			var err error
			warning := captureSettingsStderr(t, func() {
				settings, err = ParseSettingsTOML(input)
			})
			if err != nil {
				t.Fatalf("unknown keys must not be fatal: %v", err)
			}
			if !strings.Contains(warning, "× Warning – unknown TOML field") || !strings.Contains(warning, "ignored") {
				t.Fatalf("missing unknown-key warning: %q", warning)
			}
			_ = settings
		})
	}
}

func TestProfileUnknownKeysWarnAndIgnore(t *testing.T) {
	cases := map[string]string{
		"top level key":    "future = 1\n[profile]\nenabled = []\n",
		"unknown table":    "[profile]\nenabled = []\n[future]\nx = 1\n",
		"in profile table": "[profile]\nenabled = []\nfuture = true\n",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			var err error
			warning := captureSettingsStderr(t, func() {
				_, err = ParseProfileTOML(input)
			})
			if err != nil {
				t.Fatalf("unknown keys must not be fatal: %v", err)
			}
			if !strings.Contains(warning, "× Warning – unknown TOML field") || !strings.Contains(warning, "future") {
				t.Fatalf("missing unknown-key warning naming key: %q", warning)
			}
		})
	}
}

func TestProfileDottedEnabledKeyParses(t *testing.T) {
	enabled, err := ParseProfileTOML("profile.enabled = [\"demo#1.0\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(enabled) != 1 || enabled[0] != "demo#1.0" {
		t.Fatalf("dotted profile.enabled = %#v", enabled)
	}
}

func TestSettingsKnownKeyWrongTypeStillFatal(t *testing.T) {
	cases := map[string]string{
		"channel keyring int": "channels = [{ name = \"m\", url = \"https://example.invalid/r\", keyring = 123 }]\n",
		"enabled int":         "enabled = 123\n",
		"channels string":     "channels = \"nope\"\n",
		"malformed":           "channels = [\n",
	}
	for name, input := range cases {
		if _, err := ParseSettingsTOML(input); err == nil {
			t.Errorf("%s: expected fatal error, got success", name)
		}
	}
	if _, err := ParseProfileTOML("[profile]\nenabled = \"demo\"\n"); err == nil {
		t.Error("profile.enabled wrong type: expected fatal error")
	}
	if _, err := ParseProfileTOML("[profile\n"); err == nil {
		t.Error("malformed profile TOML: expected fatal error")
	}
}

func TestLegacySettingsExampleParses(t *testing.T) {
	raw, err := os.ReadFile("testdata/settings.legacy.toml")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := ParseSettingsTOML(string(raw))
	if err != nil {
		t.Fatalf("legacy settings fixture is not accepted by the runtime parser: %v", err)
	}
	if err := NormalizeSettings(&settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != 1 || settings.Channels[0].Name != "legacy" {
		t.Fatalf("unexpected example channels: %#v", settings.Channels)
	}
}

// The root settings.example.toml documents the CURRENT configuration
// layout: a commented set/channels.json block plus a real [profile]
// TOML body that must parse as a profile file.
func TestCurrentSettingsExampleProfileParses(t *testing.T) {
	raw, err := os.ReadFile("../../settings.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseProfileTOML(string(raw)); err != nil {
		t.Fatalf("settings.example.toml is not accepted as a profile file: %v", err)
	}
	if !strings.Contains(string(raw), `"name": "spkg"`) || !strings.Contains(string(raw), "set/channels.json") {
		t.Fatal("settings.example.toml must document the current channels.json layout with the spkg channel")
	}
}

// SEC-07: non-loopback plain-HTTP channels are accepted (integrity is
// signature-covered; LAN mirrors are legitimate) but warned about once
// per URL per process; loopback http and https stay silent; other
// schemes keep being rejected as before.
func TestPlainHTTPChannelWarnsOnceNonLoopback(t *testing.T) {
	resetPlainHTTPChannelWarnings()
	defer resetPlainHTTPChannelWarnings()
	settings := domain.Settings{Channels: []domain.Channel{
		{Name: "lanmirror", URL: "http://192.168.1.10/repository"},
	}}
	var err error
	warning := captureSettingsStderr(t, func() { err = NormalizeSettings(&settings) })
	if err != nil {
		t.Fatalf("plain-HTTP channel must stay accepted (warn, not refuse): %v", err)
	}
	if len(settings.Channels) != 1 {
		t.Fatalf("plain-HTTP channel dropped: %#v", settings.Channels)
	}
	if !strings.Contains(warning, "× Warning –") || !strings.Contains(warning, "plain HTTP") || !strings.Contains(warning, "http://192.168.1.10/repository") {
		t.Fatalf("missing plain-HTTP warning naming the URL: %q", warning)
	}
	// Once per URL per process: a second load in the same invocation is silent.
	again := domain.Settings{Channels: []domain.Channel{
		{Name: "lanmirror", URL: "http://192.168.1.10/repository"},
	}}
	warning = captureSettingsStderr(t, func() { err = NormalizeSettings(&again) })
	if err != nil {
		t.Fatalf("second load failed: %v", err)
	}
	if warning != "" {
		t.Fatalf("plain-HTTP warning must fire once per URL per process, got repeat: %q", warning)
	}
}

func TestPlainHTTPChannelSilentForLoopbackAndHTTPS(t *testing.T) {
	resetPlainHTTPChannelWarnings()
	defer resetPlainHTTPChannelWarnings()
	for name, rawURL := range map[string]string{
		"loopback v4":   "http://127.0.0.1:8080/repository",
		"loopback v6":   "http://[::1]:8080/repository",
		"localhost":     "http://localhost/repository",
		"sub localhost": "http://mirror.localhost/repository",
		"https remote":  "https://packages.example.org/repository",
		"https lan ip":  "https://192.168.1.10/repository",
	} {
		t.Run(name, func(t *testing.T) {
			settings := domain.Settings{Channels: []domain.Channel{
				{Name: "m", URL: rawURL},
			}}
			var err error
			warning := captureSettingsStderr(t, func() { err = NormalizeSettings(&settings) })
			if err != nil {
				t.Fatalf("%s must be accepted: %v", rawURL, err)
			}
			if warning != "" {
				t.Fatalf("%s must not warn, got: %q", rawURL, warning)
			}
		})
	}
}

func TestChannelInvalidSchemeStillRejected(t *testing.T) {
	settings := domain.Settings{Channels: []domain.Channel{
		{Name: "m", URL: "ftp://packages.example.org/repository"},
	}}
	if err := NormalizeSettings(&settings); err == nil {
		t.Fatal("non-HTTP(S) channel scheme must still be rejected")
	}
}
