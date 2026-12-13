package settingsformat

import (
	"os"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/repository/apt"
)

func TestTermuxChannelDefaultsAndSettingsTOMLRoundTrip(t *testing.T) {
	channel := apt.DefaultChannel(domain.Channel{Name: "termux", URL: "https://packages-cf.termux.dev/apt/termux-main"})
	if channel.Distribution != "stable" || channel.Component != "main" || channel.Architecture != platform.DebianArchitecture() {
		t.Fatalf("wrong Termux main defaults: %#v", channel)
	}
	root := apt.DefaultChannel(domain.Channel{Name: "root", URL: "https://packages-cf.termux.dev/apt/termux-root"})
	if root.Distribution != "root" || root.Component != "stable" {
		t.Fatalf("wrong Termux root defaults: %#v", root)
	}
	x11 := apt.DefaultChannel(domain.Channel{Name: "x11", URL: "https://packages-cf.termux.dev/apt/termux-x11"})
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
func TestSettingsExampleParses(t *testing.T) {
	raw, err := os.ReadFile("../../settings.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := ParseSettingsTOML(string(raw))
	if err != nil {
		t.Fatalf("settings.example.toml is not accepted by the runtime parser: %v", err)
	}
	if err := NormalizeSettings(&settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Channels) != 1 || settings.Channels[0].Name != "termux" {
		t.Fatalf("unexpected example channels: %#v", settings.Channels)
	}
}
