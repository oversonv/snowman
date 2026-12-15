package config

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/settingsformat"
)

// countSpkgChannels counts entries under the current default channel
// name ("spkg"); countLegacySnowpkgChannels counts the migration
// predecessor name ("snowpkg").
func countSpkgChannels(channels []domain.Channel) int {
	n := 0
	for _, ch := range channels {
		if strings.EqualFold(ch.Name, "spkg") {
			n++
		}
	}
	return n
}

func countLegacySnowpkgChannels(channels []domain.Channel) int {
	n := 0
	for _, ch := range channels {
		if strings.EqualFold(ch.Name, "snowpkg") {
			n++
		}
	}
	return n
}

func defaultSpkgChannel(t *testing.T) domain.Channel {
	t.Helper()
	for _, ch := range settingsformat.DefaultSettings().Channels {
		if strings.EqualFold(ch.Name, "spkg") {
			return ch
		}
	}
	t.Skip("platform has no spkg default channel")
	return domain.Channel{}
}

func TestSnowpkgMigrationAppendsDefaultWhenAbsent(t *testing.T) {
	_ = defaultSpkgChannel(t)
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
	if countSpkgChannels(channels) != 1 {
		t.Fatalf("channels after migration = %+v, want exactly one spkg", channels)
	}
	for _, ch := range channels {
		if strings.EqualFold(ch.Name, "spkg") && ch.Format != "spkg" {
			t.Fatalf("appended spkg channel format = %q", ch.Format)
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
	if countSpkgChannels(channels) != 1 {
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
	def := defaultSpkgChannel(t)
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
	if countSpkgChannels(channels) != 1 {
		t.Fatalf("channels = %+v, want exactly one spkg after refresh", channels)
	}
	// The case-variant predecessor "SnowPkg" was claimed by the spkg
	// default (rename-in-place), so no legacy name may remain.
	if n := countLegacySnowpkgChannels(channels); n != 0 {
		t.Fatalf("legacy snowpkg entry left behind: %+v", channels)
	}
	for _, ch := range channels {
		if strings.EqualFold(ch.Name, "spkg") && ch != want {
			t.Fatalf("pre-existing SnowPkg channel = %+v, want refreshed default %+v", ch, want)
		}
	}
}

// Migration rename-in-place: a user's legacy "snowpkg" entry (even with
// a CUSTOM url — predecessor name mapping counts as the same default
// channel, defaults authoritative by name) is renamed to "spkg" in its
// original position and overwritten with the current default fields.
// Other channels are untouched, nothing is deleted, and a second load
// reports defaultsChanged=false with identical bytes.
func TestSnowpkgMigrationRenamesLegacyInPlace(t *testing.T) {
	def := defaultSpkgChannel(t)
	want := domain.DefaultChannel(def)
	paths := matrixPaths(t, true)
	legacy := domain.Channel{
		Name: "snowpkg", URL: "https://custom.example/my-snowpkg", Format: "spkg",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/custom.example/snowpkg.gpg",
	}
	mine := domain.Channel{
		Name: "mine", URL: "https://mine.example/repo", Format: "apt",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/mine.example/keyring.gpg",
	}
	other := domain.Channel{
		Name: "other", URL: "https://other.example/repo",
		Distribution: "stable", Component: "main", Architecture: "amd64",
	}
	if err := WriteChannels(paths.Channels, []domain.Channel{mine, legacy, other}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatalf("EnsureConfiguration: %v", err)
	}
	channels, _, err := ReadChannels(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	if countLegacySnowpkgChannels(channels) != 0 {
		t.Fatalf("legacy entry not claimed by rename: %+v", channels)
	}
	got := channels[1]
	if !strings.EqualFold(got.Name, "spkg") {
		t.Fatalf("legacy entry not renamed in place: %+v", channels)
	}
	if got != want {
		t.Fatalf("renamed entry not healed to default:\n got %+v\nwant %+v", got, want)
	}
	// Other channels keep their positions (other platform defaults may be
	// appended after them by the usual append-if-absent rule).
	if channels[0] != mine || channels[2] != other {
		t.Fatalf("neighbouring channels altered:\n mine %+v\n other %+v\nall %+v", channels[0], channels[2], channels)
	}
	// Idempotence: second load is a no-op.
	_, _, _, changed, err := channelsWithLegacyMerge(paths, domain.Settings{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("second load after rename must report defaultsChanged=false")
	}
}

// Both names present: the "spkg" entry is overwritten with the default,
// the legacy "snowpkg" entry is left byte-for-byte untouched (user rule:
// never delete user channels; duplicate same-repo channels are
// tolerable — the loader serves both).
func TestSnowpkgMigrationBothNamesPresent(t *testing.T) {
	def := defaultSpkgChannel(t)
	want := domain.DefaultChannel(def)
	paths := matrixPaths(t, true)
	legacy := domain.Channel{
		Name: "snowpkg", URL: "https://legacy.example/my-snowpkg", Format: "spkg",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/legacy.example/snowpkg.gpg",
	}
	stale := domain.Channel{
		Name: "spkg", URL: "https://stale.example/old-spkg", Format: "spkg",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/stale.example/spkg.gpg",
	}
	if err := WriteChannels(paths.Channels, []domain.Channel{legacy, stale}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatalf("EnsureConfiguration: %v", err)
	}
	channels, _, err := ReadChannels(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	// No deletions: the legacy entry survives byte-for-byte (other
	// platform defaults may be appended after the pair).
	if countLegacySnowpkgChannels(channels) != 1 || channels[0] != legacy {
		t.Fatalf("legacy snowpkg entry must stay untouched:\n got %+v\nwant %+v", channels[0], legacy)
	}
	if channels[1] != want {
		t.Fatalf("spkg entry not refreshed to default:\n got %+v\nwant %+v", channels[1], want)
	}
	// Idempotence: second load is a no-op.
	_, _, _, changed, err := channelsWithLegacyMerge(paths, domain.Settings{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("second load with both names must report defaultsChanged=false")
	}
}
