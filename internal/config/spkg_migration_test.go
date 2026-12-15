package config

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/settingsformat"
)

func countSnowpkgChannels(channels []domain.Channel) int {
	n := 0
	for _, ch := range channels {
		if strings.EqualFold(ch.Name, "snowpkg") {
			n++
		}
	}
	return n
}

func defaultSnowpkgChannel(t *testing.T) domain.Channel {
	t.Helper()
	for _, ch := range settingsformat.DefaultSettings().Channels {
		if strings.EqualFold(ch.Name, "snowpkg") {
			return ch
		}
	}
	t.Skip("platform has no snowpkg default channel")
	return domain.Channel{}
}

func TestSnowpkgMigrationAppendsDefaultWhenAbsent(t *testing.T) {
	_ = defaultSnowpkgChannel(t)
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatalf("EnsureConfiguration: %v", err)
	}
	channels, exists, err := ReadChannels(paths.Channels)
	if err != nil || !exists {
		t.Fatalf("ReadChannels: exists=%v err=%v", exists, err)
	}
	if countSnowpkgChannels(channels) != 1 {
		t.Fatalf("channels after migration = %+v, want exactly one snowpkg", channels)
	}
	for _, ch := range channels {
		if strings.EqualFold(ch.Name, "snowpkg") && ch.Format != "spkg" {
			t.Fatalf("appended snowpkg channel format = %q", ch.Format)
		}
	}
	// Idempotent: a second pass must not duplicate.
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatal(err)
	}
	channels, _, err = ReadChannels(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	if countSnowpkgChannels(channels) != 1 {
		t.Fatalf("channels after second EnsureConfiguration = %+v", channels)
	}
}

// Default-refresh rule (relocation heal): a user entry whose name
// matches a default channel ("SnowPkg" here) is OVERWRITTEN in place
// with the current default when any field differs — the former
// append-only behavior that preserved a custom snowpkg URL is
// deliberately flipped. Non-default channels are untouched (covered by
// TestDefaultChannelRefreshLeavesNonDefaultUntouched).
func TestSnowpkgMigrationDoesNotDuplicateExistingChannel(t *testing.T) {
	def := defaultSnowpkgChannel(t)
	want := domain.DefaultChannel(def)
	paths := matrixPaths(t, true)
	existing := matrixChannel("SnowPkg", "https://example.org/my-snowpkg")
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo"), existing}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatalf("EnsureConfiguration: %v", err)
	}
	channels, _, err := ReadChannels(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	if countSnowpkgChannels(channels) != 1 {
		t.Fatalf("channels = %+v, want exactly one snowpkg after refresh", channels)
	}
	for _, ch := range channels {
		if strings.EqualFold(ch.Name, "snowpkg") && ch != want {
			t.Fatalf("pre-existing SnowPkg channel = %+v, want refreshed default %+v", ch, want)
		}
	}
}
