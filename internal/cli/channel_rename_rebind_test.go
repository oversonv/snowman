package cli

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/profilefiles"
)

// Channel-rename rebind (residuals Item 1): a qualified entry whose
// channel was renamed in configuration rebinds on profiles update
// when the current generation's lock snapshot proves the new name
// serves the same URL. Documented scope limit: the rebind is a
// profiles-update migration only — env install/remove keep
// refusing unknown channels at the P1 gate, because rewriting the
// declaration is the update's job, not an install side effect.

func renameFixtureChannels(t *testing.T, fix qualifiedFixture, mutate func(channels []domain.Channel) []domain.Channel) {
	t.Helper()
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatal(err)
	}
	channels := mutate(append([]domain.Channel(nil), settings.Channels...))
	// Channels persist in channels.json; the legacy settings.toml
	// channel list is only merged in memory on load (and would
	// resurrect the old name as a ghost entry), so rewrite BOTH:
	// channels.json gets the mutated list, settings.toml loses its
	// legacy channel/enabled lists entirely.
	if err := config.WriteChannels(fix.paths.Channels, channels); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveSettings(pathsSettingsFile(fix.paths), domain.Settings{}); err != nil {
		t.Fatal(err)
	}
}

func fixtureChannelURL(t *testing.T, fix qualifiedFixture, name string) string {
	t.Helper()
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range settings.Channels {
		if ch.Name == name {
			return ch.URL
		}
	}
	t.Fatalf("channel %q not configured in %+v", name, settings.Channels)
	return ""
}

func fixtureSnapshotURL(t *testing.T, fix qualifiedFixture, channel string) string {
	t.Helper()
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatal(err)
	}
	id, err := profilefiles.ReadCurrent(fix.paths.Profiles, settings.ProfileName)
	if err != nil || id == "" {
		t.Fatalf("ReadCurrent = %q, %v", id, err)
	}
	path, err := profilefiles.ManifestPath(fix.paths.Profiles, settings.ProfileName, id)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := profilefiles.ReadManifest(path, settings.ProfileName, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, locked := range gen.Channels {
		if locked.Name == channel {
			return locked.URL
		}
	}
	t.Fatalf("lock snapshot has no %q entry: %+v", channel, gen.Channels)
	return ""
}

func TestProfilesUpdateRebindsRenamedChannelByLockURL(t *testing.T) {
	fix := newQualifiedFixture(t)
	if _, err := fix.install(t, "second#pkgx#1.0.0"); err != nil {
		t.Fatalf("install via second: %v", err)
	}
	secondURL := fixtureChannelURL(t, fix, "second")
	if got := fixtureSnapshotURL(t, fix, "second"); got != secondURL {
		t.Fatalf("lock snapshot URL for second = %q, want configured %q", got, secondURL)
	}
	path := fix.profilePath(t)

	// User renames the channel in configuration; URL unchanged.
	renameFixtureChannels(t, fix, func(channels []domain.Channel) []domain.Channel {
		for i := range channels {
			if channels[i].Name == "second" {
				channels[i].Name = "renamed"
			}
		}
		return channels
	})

	// Fixture keyrings are enrolled per channel name (see
	// signSPKGTestIndex); a renamed channel needs its own env entry
	// so live/snapshot resolution can verify the test repo.
	t.Setenv("SNOWMAN_KEYRING_RENAMED", spkgFixtureKeyring)

	// env install gate behavior is UNCHANGED: still refuses the
	// unknown channel (rebind is profiles-update-only).
	if _, err := fix.install(t, "fixture#pkgb#1.0.0"); err == nil || !strings.Contains(err.Error(), `channel "second" not found`) {
		t.Fatalf("env install with renamed channel err = %v, want unknown-channel refusal", err)
	}

	var warnings []string
	restore := config.SetWarningSink(func(msg string) { warnings = append(warnings, msg) })
	err := app.UpdateProfileWithPlanWithOptions(fix.paths, "", true, app.ExecutionOptions{CacheDir: fix.paths.Cache, Yes: true}, nil)
	restore()
	if err != nil {
		t.Fatalf("profiles update after rename (same URL): %v", err)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "rebased entry second#pkgx#1.0.0") || !strings.Contains(joined, "renamed#pkgx#1.0.0") {
		t.Fatalf("rebind warning missing; warnings=%q", warnings)
	}
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"renamed#pkgx#1.0.0"}) {
		t.Fatalf("entries after rebind = %#v, want declaration rewritten to renamed#pkgx#1.0.0", entries)
	}
	// Same URL => same artifact Dir, so the installed record is
	// untouched (its Source is the name stamped into the artifact
	// at install time). The rebind is declaration-level: the entry
	// above plus the sealed generation now name the new channel,
	// and resolution pins to it from here on.
	if got := fix.installed(t)["pkgx"]; got.Version != "1.0.0" {
		t.Fatalf("installed pkgx after rebind = %+v, want 1.0.0", got)
	}

	// Second update is a clean no-op rebind-wise (entry already
	// qualified under the new name; no further warning needed).
	if err := fix.update(t); err != nil {
		t.Fatalf("second profiles update: %v", err)
	}
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"renamed#pkgx#1.0.0"}) {
		t.Fatalf("entries after second update = %#v", entries)
	}
}

func TestProfilesUpdateRenameWithChangedURLRefuses(t *testing.T) {
	fix := newQualifiedFixture(t)
	if _, err := fix.install(t, "second#pkgx#1.0.0"); err != nil {
		t.Fatalf("install via second: %v", err)
	}
	path := fix.profilePath(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Renamed AND moved: no configured channel serves the locked
	// URL, so the snapshot proves nothing — refuse as today.
	otherServer, _ := newMutableSPKGRepo(t, map[string][]byte{"x1b": fix.spkgX1B})
	renameFixtureChannels(t, fix, func(channels []domain.Channel) []domain.Channel {
		for i := range channels {
			if channels[i].Name == "second" {
				channels[i].Name = "renamed"
				channels[i].URL = otherServer.URL
			}
		}
		return channels
	})

	if err := fix.update(t); err == nil || !strings.Contains(err.Error(), `channel "second" not found for entry second#pkgx#1.0.0`) {
		t.Fatalf("profiles update rename+URL-change err = %v, want unknown-channel refusal", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("declaration changed on refused rebind:\n%s\n%s", before, after)
	}
	if got := fix.installed(t)["pkgx"]; got.Source != "second" || got.Version != "1.0.0" {
		t.Fatalf("installed changed on refusal: %+v", got)
	}
}

func TestProfilesUpdateRenameWithoutSnapshotRefuses(t *testing.T) {
	fix := newQualifiedFixture(t)
	if _, err := fix.install(t, "second#pkgx#1.0.0"); err != nil {
		t.Fatalf("install via second: %v", err)
	}
	path := fix.profilePath(t)

	// Strip the lock snapshot (pre-P2 generation shape, legacy
	// digest restamp as in the lock-enforcement pre-P2 test).
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatal(err)
	}
	id, err := profilefiles.ReadCurrent(fix.paths.Profiles, settings.ProfileName)
	if err != nil || id == "" {
		t.Fatalf("ReadCurrent = %q, %v", id, err)
	}
	manifestPath, err := profilefiles.ManifestPath(fix.paths.Profiles, settings.ProfileName, id)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := profilefiles.ReadManifest(manifestPath, settings.ProfileName, id)
	if err != nil {
		t.Fatal(err)
	}
	gen.Channels = nil
	digest, err := profilefiles.Digest(gen)
	if err != nil {
		t.Fatal(err)
	}
	gen.Digest = digest
	encoded, err := profilefiles.Encode(gen)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, encoded, 0o644); err != nil {
		t.Fatal(err)
	}

	secondURL := fixtureChannelURL(t, fix, "second")
	renameFixtureChannels(t, fix, func(channels []domain.Channel) []domain.Channel {
		for i := range channels {
			if channels[i].Name == "second" {
				channels[i].Name = "renamed"
				channels[i].URL = secondURL
			}
		}
		return channels
	})

	if err := fix.update(t); err == nil || !strings.Contains(err.Error(), `channel "second" not found`) {
		t.Fatalf("profiles update rename without snapshot err = %v, want unknown-channel refusal as today", err)
	}
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"second#pkgx#1.0.0"}) {
		t.Fatalf("entries after refused rebind = %#v, want untouched", entries)
	}
}
