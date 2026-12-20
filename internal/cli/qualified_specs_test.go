package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
)

// Two-channel fixture: cha sorts first, chb carries the same pkgx
// versions with different payloads (different hashes/Dirs).
type qualifiedFixture struct {
	seedClosureFixture
	repoB  *mutableAPTRepo
	debX1A []byte
	debX1B []byte
	debX2B []byte
	debX2A []byte
}

func newQualifiedFixture(t *testing.T) qualifiedFixture {
	t.Helper()
	fix := newSeedClosureFixture(t)
	// Seed fixture channel is named "fixture"; rename semantics: we add
	// a second channel "second" by rewriting settings channels. The
	// first repo's URL is recovered from the loaded settings.
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatal(err)
	}
	firstURL := settings.Channels[0].URL

	debX1A := makeTestPackage(t, "pkgx", "1.0.0", nil, []byte("#!/bin/sh\necho pkgx-A-v1\n"))
	debX1B := makeTestPackage(t, "pkgx", "1.0.0", nil, []byte("#!/bin/sh\necho pkgx-B-v1-different\n"))
	debX2B := makeTestPackage(t, "pkgx", "2.0.0", nil, []byte("#!/bin/sh\necho pkgx-B-v2\n"))
	debX2A := makeTestPackage(t, "pkgx", "2.0.0", nil, []byte("#!/bin/sh\necho pkgx-A-v2\n"))

	serverB, repoB := newMutableAPTRepo(t, map[string][]byte{"x1b": debX1B})
	fix.repo.set(t, map[string][]byte{"a1": fix.debA1, "b": fix.debB, "x1a": debX1A})

	channels := []domain.Channel{
		{Name: "fixture", URL: firstURL, Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture()},
		{Name: "second", URL: serverB.URL, Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture()},
	}
	if err := config.SaveSettings(pathsSettingsFile(fix.paths), domain.Settings{Channels: channels, Enabled: settings.Enabled}); err != nil {
		t.Fatal(err)
	}
	return qualifiedFixture{seedClosureFixture: fix, repoB: repoB, debX1A: debX1A, debX1B: debX1B, debX2B: debX2B, debX2A: debX2A}
}

func pathsSettingsFile(paths platform.AppPaths) string { return paths.Settings }

func (f qualifiedFixture) profilePath(t *testing.T) string {
	t.Helper()
	settings, err := config.LoadSettings(f.paths)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	return settings.ProfilePath
}

func (f qualifiedFixture) update(t *testing.T) error {
	t.Helper()
	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	return app.UpdateProfileWithPlanWithOptions(f.paths, "", true, opts, nil)
}

// Qualified entry resolves ONLY via its channel even when the other
// channel sorts first and was the previous source.
func TestQualifiedSpecResolvesPinnedChannel(t *testing.T) {
	fix := newQualifiedFixture(t)
	if _, err := fix.install(t, "fixture#pkgx#1.0.0"); err != nil {
		t.Fatalf("install via fixture: %v", err)
	}
	got := fix.installed(t)["pkgx"]
	if got.Source != "fixture" || got.Version != "1.0.0" {
		t.Fatalf("after fixture install pkgx = %+v, want fixture 1.0.0", got)
	}
	firstDir := got.Dir

	path := fix.profilePath(t)
	declWriteRaw(t, path, []string{"second#pkgx#1.0.0"})
	if err := fix.update(t); err != nil {
		t.Fatalf("profiles update pinned to second: %v", err)
	}
	got = fix.installed(t)["pkgx"]
	if got.Source != "second" {
		t.Fatalf("qualified update pkgx Source = %q, want second (dir %s -> %s)", got.Source, firstDir, got.Dir)
	}
	if got.Dir == firstDir {
		t.Fatal("qualified update kept fixture artifact Dir; want second channel artifact")
	}
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"second#pkgx#1.0.0"}) {
		t.Fatalf("entries = %#v, want qualified preserved", entries)
	}
}

// env install seals a qualified entry; reinstall keeps a single
// qualified entry. Nonexistent channel refuses at the gate for both
// profiles update and env install, committing nothing.
func TestQualifiedSpecEnvInstallSealsAndGateRefusesBadChannel(t *testing.T) {
	fix := newQualifiedFixture(t)
	if _, err := fix.install(t, "second#pkgx#1.0.0"); err != nil {
		t.Fatalf("install via second: %v", err)
	}
	path := fix.profilePath(t)
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"second#pkgx#1.0.0"}) {
		t.Fatalf("entries after env install = %#v, want single qualified", entries)
	}
	if _, err := fix.install(t, "second#pkgx#1.0.0"); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"second#pkgx#1.0.0"}) {
		t.Fatalf("entries after reinstall = %#v, want single qualified", entries)
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	declWriteRaw(t, path, []string{"nope#pkgx#1.0.0"})
	bad, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := fix.update(t); err == nil || !strings.Contains(err.Error(), `channel "nope" not found for entry nope#pkgx#1.0.0`) {
		t.Fatalf("profiles update bad channel err = %v, want channel-not-found naming entry", err)
	}
	if _, err := fix.install(t, "fixture#pkgb#1.0.0"); err == nil || !strings.Contains(err.Error(), `channel "nope" not found`) {
		t.Fatalf("env install bad channel err = %v, want refusal", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(bad) {
		t.Fatalf("file changed on gate refusal:\n%s\n%s", bad, after)
	}
	_ = before
	if got := fix.installed(t)["pkgx"]; got.Version != "1.0.0" || got.Source != "second" {
		t.Fatalf("installed changed on refusal: %+v", got)
	}
	// Mixed duplicate (qualified+legacy same name) refuses.
	declWriteRaw(t, path, []string{"second#pkgx#1.0.0", "pkgx#1.0.0"})
	if err := fix.update(t); err == nil || !strings.Contains(err.Error(), "duplicate package in profile") {
		t.Fatalf("mixed dup err = %v, want duplicate refusal", err)
	}
}

// env update with a qualified entry only takes newer versions from
// the pinned channel.
func TestQualifiedSpecEnvUpdateStaysInPinnedChannel(t *testing.T) {
	fix := newQualifiedFixture(t)
	if _, err := fix.install(t, "second#pkgx#1.0.0"); err != nil {
		t.Fatalf("install via second: %v", err)
	}
	path := fix.profilePath(t)

	// Newer version appears ONLY in fixture (other channel).
	fix.repo.set(t, map[string][]byte{"a1": fix.debA1, "b": fix.debB, "x1a": fix.debX1A, "x2a": fix.debX2A})
	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(fix.paths, "fixture#pkgx#latest", "", opts, nil, nil); err != nil {
		t.Fatalf("env update via fixture: %v", err)
	}
	if got := fix.installed(t)["pkgx"]; got.Version != "1.0.0" || got.Source != "second" {
		t.Fatalf("env update took other-channel version: %+v, want pinned second 1.0.0", got)
	}
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"second#pkgx#1.0.0"}) {
		t.Fatalf("entries after pinned-out update = %#v", entries)
	}

	// Newer version in the pinned channel updates, entry stays qualified.
	fix.repoB.set(t, map[string][]byte{"x1b": fix.debX1B, "x2b": fix.debX2B})
	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(fix.paths, "second#pkgx#latest", "", opts, nil, nil); err != nil {
		t.Fatalf("env update via second: %v", err)
	}
	if got := fix.installed(t)["pkgx"]; got.Version != "2.0.0" || got.Source != "second" {
		t.Fatalf("env update in pinned channel = %+v, want second 2.0.0", got)
	}
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"second#pkgx#2.0.0"}) {
		t.Fatalf("entries after pinned update = %#v, want second#pkgx#2.0.0", entries)
	}
}

// Rollback to a pre-qualification (legacy) generation restores legacy
// entries; the next profiles update re-qualifies (no brick).
func TestQualifiedRollbackToLegacyGenerationRequalifies(t *testing.T) {
	fix := newQualifiedFixture(t)
	if _, err := fix.install(t, "fixture#pkgx#1.0.0"); err != nil {
		t.Fatalf("install: %v", err)
	}
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.LoadDatabase(fix.paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := profilefiles.NewGeneration([]string{"pkgx#1.0.0"}, db.ProfileClosures[settings.ProfileName], db.ProfileFrozen[settings.ProfileName], settings.ProfileName)
	if err != nil {
		t.Fatal(err)
	}
	gen.ID = "legacygen1"
	gen.Digest, err = profilefiles.Digest(gen)
	if err != nil {
		t.Fatal(err)
	}
	content, err := profilefiles.Encode(gen)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := profilefiles.ManifestPath(fix.paths.Profiles, settings.ProfileName, gen.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(filepath.Dir(manifestPath)), ".generation"), []byte("legacygen1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.RollbackProfileWithPlan(fix.paths, "default", "legacygen1", nil); err != nil {
		t.Fatalf("rollback to legacy generation: %v", err)
	}
	path := fix.profilePath(t)
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"pkgx#1.0.0"}) {
		t.Fatalf("entries after legacy rollback = %#v, want legacy restored", entries)
	}
	if err := fix.update(t); err != nil {
		t.Fatalf("profiles update after legacy rollback: %v", err)
	}
	if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"fixture#pkgx#1.0.0"}) {
		t.Fatalf("entries after re-qualifying update = %#v, want fixture#pkgx#1.0.0", entries)
	}
}

// M-1 regression: a staged channel-only declaration edit must NOT be
// applied by an unrelated env install. The installed package stays
// put (Source/Dir unchanged, absent from Changes), the file entry
// remains staged, and the install succeeds even when the pinned
// channel lacks the version entirely.
func TestQualifiedStagedChannelEditInertOnUnrelatedInstall(t *testing.T) {
	run := func(t *testing.T, secondHasPkgx bool) {
		fix := newQualifiedFixture(t)
		if _, err := fix.install(t, "fixture#pkgx#1.0.0"); err != nil {
			t.Fatalf("install via fixture: %v", err)
		}
		before := fix.installed(t)["pkgx"]
		path := fix.profilePath(t)
		declWriteRaw(t, path, []string{"second#pkgx#1.0.0"})
		if secondHasPkgx {
			fix.repoB.set(t, map[string][]byte{"x1b": fix.debX1B})
		} else {
			// Pinned channel lacks pkgx entirely: previously this
			// hard-failed the unrelated install with version_not_found.
			fix.repoB.set(t, map[string][]byte{"b": fix.debB})
		}

		plan, err := fix.install(t, "fixture#pkgb#1.0.0")
		if err != nil {
			t.Fatalf("unrelated install with staged channel edit: %v", err)
		}
		for _, ch := range plan.Changes {
			if ch.Package.Name == "pkgx" {
				t.Fatalf("unrelated install changed pkgx: %+v", ch)
			}
		}
		got := fix.installed(t)["pkgx"]
		if got.Source != before.Source || got.Dir != before.Dir || got.Version != before.Version {
			t.Fatalf("pkgx switched on unrelated install: before %+v after %+v", before, got)
		}
		if entries := declRawEntries(t, path); !reflect.DeepEqual(entries, []string{"second#pkgx#1.0.0", "fixture#pkgb#1.0.0"}) {
			t.Fatalf("entries = %#v, want staged pkgx entry untouched plus qualified pkgb delta", entries)
		}
	}
	t.Run("pinned channel has different artifact", func(t *testing.T) { run(t, true) })
	t.Run("pinned channel lacks version", func(t *testing.T) { run(t, false) })
}
