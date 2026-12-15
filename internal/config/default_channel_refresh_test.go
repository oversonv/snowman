package config

import (
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/settingsformat"
)

// Default-channel refresh rule: a new release's default channels are
// authoritative by name. An existing entry with a default's name is
// overwritten in place when any field differs (repo relocation heal);
// absent defaults are appended; non-default channels are never touched.
// All expectations are computed from settingsformat.DefaultSettings()
// for the test binary's GOOS, never hardcoded URLs/keyrings.

func refreshDefaultByName(t *testing.T, name string) domain.Channel {
	t.Helper()
	for _, ch := range settingsformat.DefaultSettings().Channels {
		if strings.EqualFold(ch.Name, name) {
			return domain.DefaultChannel(ch)
		}
	}
	t.Skipf("platform has no default channel %q", name)
	return domain.Channel{}
}

func findChannel(t *testing.T, channels []domain.Channel, name string) (domain.Channel, int) {
	t.Helper()
	for i, ch := range channels {
		if strings.EqualFold(strings.TrimSpace(ch.Name), name) {
			return ch, i
		}
	}
	t.Fatalf("channel %q not found in %+v", name, channels)
	return domain.Channel{}, -1
}

// Relocation heal + rename-in-place: a legacy "snowpkg" entry with a
// custom URL and a custom keyring is claimed by the "spkg" default —
// renamed in place (position preserved) and replaced field-for-field by
// the current default.
func TestDefaultChannelRefreshHealsStaleSnowpkg(t *testing.T) {
	def := defaultSpkgChannel(t)
	want := domain.DefaultChannel(def)
	paths := matrixPaths(t, true)
	stale := domain.Channel{
		Name: "snowpkg", URL: "https://old.example/snowpkg", Format: "spkg",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/old.example/share/snowpkg.gpg",
	}
	mine := domain.Channel{
		Name: "mine", URL: "https://mine.example/repo", Format: "apt",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/mine.example/keyring.gpg",
	}
	if err := WriteChannels(paths.Channels, []domain.Channel{stale, mine}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatalf("EnsureConfiguration: %v", err)
	}
	channels, _, err := ReadChannels(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	got, idx := findChannel(t, channels, "spkg")
	if idx != 0 {
		t.Fatalf("renamed spkg should keep its position 0, got index %d in %+v", idx, channels)
	}
	if got != want {
		t.Fatalf("stale legacy entry not renamed and healed to default:\n got %+v\nwant %+v", got, want)
	}
	if channels[1] != mine {
		t.Fatalf("non-default channel altered: %+v", channels)
	}
}

// A user-customized channel carrying a DEFAULT name (termux on android,
// debian on linux) is overwritten with the default — this is the
// relocation rule applied uniformly, stated plainly.
func TestDefaultChannelRefreshOverwritesCustomizedDefaultName(t *testing.T) {
	defaults := settingsformat.DefaultSettings().Channels
	if len(defaults) == 0 {
		t.Skip("platform has no default channels")
	}
	var target domain.Channel
	for _, ch := range defaults {
		if !strings.EqualFold(ch.Name, "spkg") {
			target = ch
			break
		}
	}
	if target.Name == "" {
		t.Skip("platform has no non-spkg default channel")
	}
	want := domain.DefaultChannel(target)
	paths := matrixPaths(t, true)
	custom := domain.Channel{
		Name: target.Name, URL: "https://custom.example/repo",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/custom.example/keyring.gpg",
	}
	if err := WriteChannels(paths.Channels, []domain.Channel{custom}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatalf("EnsureConfiguration: %v", err)
	}
	channels, _, err := ReadChannels(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := findChannel(t, channels, target.Name)
	if got != want {
		t.Fatalf("customized default-name channel not overwritten to default:\n got %+v\nwant %+v", got, want)
	}
}

// Non-default channels are never deleted or altered: a custom channel's
// fields survive byte-for-byte (struct equality after load+normalize,
// which its already-normalized fields satisfy) and order is preserved.
func TestDefaultChannelRefreshLeavesNonDefaultUntouched(t *testing.T) {
	_ = defaultSpkgChannel(t)
	paths := matrixPaths(t, true)
	mine := domain.Channel{
		Name: "mine", URL: "https://mine.example/repo", Format: "apt",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/mine.example/keyring.gpg",
	}
	other := domain.Channel{
		Name: "other", URL: "https://other.example/repo",
		Distribution: "stable", Component: "main", Architecture: "amd64",
	}
	if err := WriteChannels(paths.Channels, []domain.Channel{mine, other}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatalf("EnsureConfiguration: %v", err)
	}
	channels, _, err := ReadChannels(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	if len(channels) < 2 || channels[0] != mine || channels[1] != other {
		t.Fatalf("non-default channels altered or reordered: %+v", channels)
	}
}

// Append-if-absent now applies to every default, not only snowpkg.
func TestDefaultChannelRefreshAppendsAllAbsentDefaults(t *testing.T) {
	defaults := settingsformat.DefaultSettings().Channels
	if len(defaults) == 0 {
		t.Skip("platform has no default channels")
	}
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.org/repo")}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatalf("EnsureConfiguration: %v", err)
	}
	channels, _, err := ReadChannels(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	for _, def := range defaults {
		want := domain.DefaultChannel(def)
		got, _ := findChannel(t, channels, def.Name)
		if got != want {
			t.Fatalf("absent default %q not appended as default:\n got %+v\nwant %+v\nall=%+v", def.Name, got, want, channels)
		}
	}
}

// Idempotence: first writable pass heals (here: renames the legacy
// "snowpkg" entry to "spkg") and persists; the second pass reports
// defaultsChanged=false and leaves file bytes unchanged.
func TestDefaultChannelRefreshIdempotent(t *testing.T) {
	def := defaultSpkgChannel(t)
	_ = def
	paths := matrixPaths(t, true)
	stale := domain.Channel{
		Name: "snowpkg", URL: "https://old.example/snowpkg", Format: "spkg",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/old.example/share/snowpkg.gpg",
	}
	if err := WriteChannels(paths.Channels, []domain.Channel{stale}); err != nil {
		t.Fatal(err)
	}
	_, _, _, changed, err := channelsWithLegacyMerge(paths, domain.Settings{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("first refresh pass should report defaultsChanged=true")
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, changed, err = channelsWithLegacyMerge(paths, domain.Settings{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("second refresh pass should report defaultsChanged=false (idempotence)")
	}
	if err := EnsureConfiguration(paths); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("second writable pass rewrote channels.json:\nbefore=%s\nafter=%s", before, after)
	}
}

// Read-only (dry-run) loads show the refreshed default in memory only
// and never write channels.json.
func TestDefaultChannelRefreshReadOnlyInMemoryOnly(t *testing.T) {
	def := defaultSpkgChannel(t)
	want := domain.DefaultChannel(def)
	paths := matrixPaths(t, true)
	stale := domain.Channel{
		Name: "snowpkg", URL: "https://old.example/snowpkg-ro", Format: "spkg",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/old.example/share/snowpkg.gpg",
	}
	if err := WriteChannels(paths.Channels, []domain.Channel{stale}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSettingsWithOptions(paths, true)
	if err != nil {
		t.Fatalf("read-only load: %v", err)
	}
	got, _ := findChannel(t, loaded.Channels, "spkg")
	if got != want {
		t.Fatalf("read-only in-memory renamed spkg = %+v, want refreshed default %+v", got, want)
	}
	after, err := os.ReadFile(paths.Channels)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("read-only load rewrote channels.json:\nbefore=%s\nafter=%s", before, after)
	}
}

// Duplicate same-name entries: refresh replaces the first folded match
// only; dropping of the exact-name duplicate remains NormalizeSettings'
// existing behavior (first wins, with its warning). The surviving
// legacy "snowpkg" entry is then renamed to "spkg" by the default's
// predecessor mapping.
func TestDefaultChannelRefreshDuplicateSameName(t *testing.T) {
	def := defaultSpkgChannel(t)
	want := domain.DefaultChannel(def)
	paths := matrixPaths(t, true)
	first := domain.Channel{
		Name: "snowpkg", URL: "https://old1.example/snowpkg", Format: "spkg",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/old1.example/snowpkg.gpg",
	}
	second := domain.Channel{
		Name: "snowpkg", URL: "https://old2.example/snowpkg", Format: "spkg",
		Distribution: "stable", Component: "main", Architecture: "amd64",
		Keyring: "/old2.example/snowpkg.gpg",
	}
	if err := WriteChannels(paths.Channels, []domain.Channel{first, second}); err != nil {
		t.Fatal(err)
	}
	var loaded domain.Settings
	_, err := captureStderr(t, func() error {
		var loadErr error
		loaded, loadErr = LoadSettingsWithOptions(paths, true)
		return loadErr
	})
	if err != nil {
		t.Fatalf("read-only load: %v", err)
	}
	if n := countSpkgChannels(loaded.Channels); n != 1 {
		t.Fatalf("duplicate snowpkg entries should dedupe and rename to one spkg, got %d in %+v", n, loaded.Channels)
	}
	got, _ := findChannel(t, loaded.Channels, "spkg")
	if got != want {
		t.Fatalf("surviving spkg = %+v, want refreshed default %+v", got, want)
	}
	// refreshDefaultByName is exercised here to keep the helper honest
	// for GOOS-independent expectations in future tests.
	if w := refreshDefaultByName(t, "spkg"); w != want {
		t.Fatalf("helper mismatch: %+v vs %+v", w, want)
	}
}
