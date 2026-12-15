package settingsformat

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func TestDefaultSettingsContainsSnowpkgChannel(t *testing.T) {
	channel, ok := DefaultSnowpkgChannel()
	if !ok {
		t.Skip("platform has no snowpkg default channel")
	}
	if channel.Name != "snowpkg" || channel.URL != "https://oversonv.github.io/snowpkg" || channel.Format != "spkg" {
		t.Fatalf("default snowpkg channel = %+v", channel)
	}
	if channel.Keyring == "" {
		t.Fatal("default snowpkg channel has no keyring")
	}
	found := 0
	for _, ch := range DefaultSettings().Channels {
		if strings.EqualFold(ch.Name, "snowpkg") {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("DefaultSettings snowpkg channels = %d, want 1", found)
	}
}

func TestSettingsTOMLFormatRoundTripAndNormalizeWhitelist(t *testing.T) {
	settings := domain.Settings{Channels: []domain.Channel{
		{Name: "snowpkg", URL: "https://oversonv.github.io/snowpkg", Format: "spkg"},
		{Name: "main", URL: "https://example.org/repo"},
	}, Enabled: []string{}}
	encoded := EncodeSettingsTOML(settings)
	parsed, err := ParseSettingsTOML(encoded)
	if err != nil {
		t.Fatalf("parse encoded settings: %v", err)
	}
	if len(parsed.Channels) != 2 || parsed.Channels[0].Format != "spkg" {
		t.Fatalf("round-tripped channels = %+v", parsed.Channels)
	}
	bad := domain.Settings{Channels: []domain.Channel{{Name: "x", URL: "https://example.org/r", Format: "rpm"}}}
	if err := NormalizeSettings(&bad); err == nil {
		t.Fatal("NormalizeSettings accepted invalid format")
	}
	good := domain.Settings{Channels: []domain.Channel{{Name: "x", URL: "https://example.org/r", Format: "apt"}}}
	if err := NormalizeSettings(&good); err != nil {
		t.Fatalf("NormalizeSettings rejected apt format: %v", err)
	}
}
