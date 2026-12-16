package settingsformat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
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

func TestTermuxChannelDefaultsAndSettingsTOMLRoundTrip(t *testing.T) {
	channel := domain.DefaultChannel(domain.Channel{Name: "termux", URL: "https://packages-cf.termux.dev/apt/termux-main"})
	if channel.Distribution != "stable" || channel.Component != "main" || channel.Architecture != platform.DebianArchitecture() {
		t.Fatalf("wrong Termux main defaults: %#v", channel)
	}
	root := domain.DefaultChannel(domain.Channel{Name: "root", URL: "https://packages-cf.termux.dev/apt/termux-root"})
	if root.Distribution != "root" || root.Component != "stable" {
		t.Fatalf("wrong Termux root defaults: %#v", root)
	}
	x11 := domain.DefaultChannel(domain.Channel{Name: "x11", URL: "https://packages-cf.termux.dev/apt/termux-x11"})
	if x11.Distribution != "x11" || x11.Component != "main" {
		t.Fatalf("wrong Termux X11 defaults: %#v", x11)
	}
	settings := domain.Settings{Channels: []domain.Channel{channel}, Enabled: []string{}}
	encoded := EncodeSettingsTOML(settings)
	parsed, err := ParseSettingsTOML(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := NormalizeSettings(&parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Channels) != 1 || parsed.Channels[0].Distribution != "stable" || parsed.Channels[0].Component != "main" {
		t.Fatalf("APT channel did not survive TOML round trip: %#v", parsed.Channels)
	}
	empty, err := ParseSettingsTOML("channels = []\nenabled = []\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Channels) != 0 {
		t.Fatalf("explicit empty channels array should remain empty: %#v", empty.Channels)
	}
}
func TestSettingsParserAcceptsStandardChannelArrayTables(t *testing.T) {
	input := `[[channels]]
name = "termux"
url = "https://packages-cf.termux.dev/apt/termux-main"
distribution = "stable"
component = "main"

enabled = []
`
	settings, err := ParseSettingsTOML(input)
	if err != nil {
		t.Fatalf("standard TOML [[channels]] syntax was rejected: %v", err)
	}
	if err := NormalizeSettings(&settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != 1 || settings.Channels[0].Name != "termux" || settings.Channels[0].Distribution != "stable" || settings.Channels[0].Component != "main" {
		t.Fatalf("unexpected parsed channel: %#v", settings.Channels)
	}
}
func TestSettingsParserRejectsMixedChannelTableSyntax(t *testing.T) {
	input := `channels = []
[[channels]]
name = "termux"
url = "https://packages-cf.termux.dev/apt/termux-main"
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
		"nested in channel":  "channels = [{ name = \"m\", url = \"https://example.invalid/r\", mirror = \"https://mirror.invalid\" }]\nenabled = []\n",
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
			if !strings.Contains(warning, "warning: unknown TOML field") || !strings.Contains(warning, "ignored") {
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
			if !strings.Contains(warning, "warning: unknown TOML field") || !strings.Contains(warning, "future") {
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
		"channel distribution int": "channels = [{ name = \"m\", url = \"https://example.invalid/r\", distribution = 123 }]\n",
		"enabled int":              "enabled = 123\n",
		"channels string":          "channels = \"nope\"\n",
		"malformed":                "channels = [\n",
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
	if len(settings.Channels) != 1 || settings.Channels[0].Name != "termux" {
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
		{Name: "lanmirror", URL: "http://192.168.1.10/apt/stable", Distribution: "stable", Component: "main", Architecture: "amd64"},
	}}
	var err error
	warning := captureSettingsStderr(t, func() { err = NormalizeSettings(&settings) })
	if err != nil {
		t.Fatalf("plain-HTTP channel must stay accepted (warn, not refuse): %v", err)
	}
	if len(settings.Channels) != 1 {
		t.Fatalf("plain-HTTP channel dropped: %#v", settings.Channels)
	}
	if !strings.Contains(warning, "warning:") || !strings.Contains(warning, "plain HTTP") || !strings.Contains(warning, "http://192.168.1.10/apt/stable") {
		t.Fatalf("missing plain-HTTP warning naming the URL: %q", warning)
	}
	// Once per URL per process: a second load in the same invocation is silent.
	again := domain.Settings{Channels: []domain.Channel{
		{Name: "lanmirror", URL: "http://192.168.1.10/apt/stable", Distribution: "stable", Component: "main", Architecture: "amd64"},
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
		"loopback v4":   "http://127.0.0.1:8080/apt/stable",
		"loopback v6":   "http://[::1]:8080/apt/stable",
		"localhost":     "http://localhost/apt/stable",
		"sub localhost": "http://mirror.localhost/apt/stable",
		"https remote":  "https://deb.example.org/debian",
		"https lan ip":  "https://192.168.1.10/apt/stable",
	} {
		t.Run(name, func(t *testing.T) {
			settings := domain.Settings{Channels: []domain.Channel{
				{Name: "m", URL: rawURL, Distribution: "stable", Component: "main", Architecture: "amd64"},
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
		{Name: "m", URL: "ftp://deb.example.org/debian", Distribution: "stable", Component: "main", Architecture: "amd64"},
	}}
	if err := NormalizeSettings(&settings); err == nil {
		t.Fatal("non-HTTP(S) channel scheme must still be rejected")
	}
}
