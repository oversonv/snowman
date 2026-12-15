package settingsformat

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func TestDefaultSettingsContainsSpkgChannel(t *testing.T) {
	var channel domain.Channel
	found := 0
	for _, ch := range DefaultSettings().Channels {
		if strings.EqualFold(ch.Name, "spkg") {
			channel = ch
			found++
		}
	}
	if found == 0 {
		t.Skip("platform has no spkg default channel")
	}
	if channel.URL != "https://oversonv.github.io/snowpkg" || channel.Format != "spkg" {
		t.Fatalf("default spkg channel = %+v", channel)
	}
	if channel.Keyring == "" {
		t.Fatal("default spkg channel has no keyring")
	}
	if found != 1 {
		t.Fatalf("DefaultSettings spkg channels = %d, want 1", found)
	}
	// The default channel must no longer be named "snowpkg": that name is
	// only a migration predecessor claimed by refreshDefaultChannels.
	for _, ch := range DefaultSettings().Channels {
		if strings.EqualFold(ch.Name, "snowpkg") {
			t.Fatalf("DefaultSettings still seeds legacy name %q", ch.Name)
		}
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
