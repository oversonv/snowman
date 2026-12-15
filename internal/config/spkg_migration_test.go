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

func TestSnowpkgMigrationAppendsDefaultWhenAbsent(t *testing.T) {
	if _, ok := settingsformat.DefaultSnowpkgChannel(); !ok {
		t.Skip("platform has no snowpkg default channel")
	}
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

func TestSnowpkgMigrationDoesNotDuplicateExistingChannel(t *testing.T) {
	if _, ok := settingsformat.DefaultSnowpkgChannel(); !ok {
		t.Skip("platform has no snowpkg default channel")
	}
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
		t.Fatalf("channels = %+v, want the pre-existing SnowPkg only", channels)
	}
	for _, ch := range channels {
		if strings.EqualFold(ch.Name, "snowpkg") && ch.URL != existing.URL {
			t.Fatalf("pre-existing SnowPkg channel was replaced: %+v", ch)
		}
	}
}
