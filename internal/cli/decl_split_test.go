package cli

import (
	"os"
	"reflect"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
)

// Phase 2 declaration/state split: profiles/<name>.toml `enabled` is
// user-owned. The tool may write it only for explicit named-package
// deltas (env install/remove of that package, env update version bump
// of a package it actually updated) plus the pre-existing in-place
// legacy name==version canonicalization. Everything else — notably
// NormalizeSettings' sort/dedupe/max-pick — must never be persisted.

func declRawEntries(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	entries, err := settingsformat.ParseProfileTOML(string(raw))
	if err != nil {
		t.Fatalf("parse profile: %v", err)
	}
	return entries
}

func declWriteRaw(t *testing.T, path string, entries []string) []byte {
	t.Helper()
	data := []byte(settingsformat.EncodeProfileTOML(entries))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	return data
}

type declFixture struct {
	seedClosureFixture
	spkgC []byte
	spkgD []byte
}

func newDeclFixture(t *testing.T) declFixture {
	t.Helper()
	fix := newSeedClosureFixture(t)
	spkgC := makeTestPackage(t, "pkgc", "1.0.0", nil, []byte("#!/bin/sh\necho pkgc-v1\n"))
	spkgD := makeTestPackage(t, "pkgd", "1.0.0", nil, []byte("#!/bin/sh\necho pkgd-v1\n"))
	fix.repo.set(t, map[string][]byte{"a1": fix.spkgA1, "b": fix.spkgB, "c": spkgC, "d": spkgD})
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga: %v", err)
	}
	if _, err := fix.install(t, "fixture#pkgb#1.0.0"); err != nil {
		t.Fatalf("install pkgb: %v", err)
	}
	return declFixture{seedClosureFixture: fix, spkgC: spkgC, spkgD: spkgD}
}

func (f declFixture) profilePath(t *testing.T) string {
	t.Helper()
	settings, err := config.LoadSettings(f.paths)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	return settings.ProfilePath
}

// Named delta: installing pkgd appends ONLY pkgd's concrete entry;
// pre-existing entries (weird order + staged manual addition pkgc)
// are preserved verbatim and in order. The sealed generation's
// Enabled carries only resolved roots (pkgc excluded: staged, not
// installed by env install).
func TestDeclSplitInstallNamedDeltaOnly(t *testing.T) {
	fix := newDeclFixture(t)
	path := fix.profilePath(t)
	before := declWriteRaw(t, path, []string{"pkgb#1.0.0", "pkgc#1.0.0", "pkga#1.0.0"})

	// Reinstalling pkgb seals its QUALIFIED entry (named delta by
	// normalized name replaces the legacy entry in place); every
	// other entry stays verbatim.
	if _, err := fix.install(t, "fixture#pkgb#1.0.0"); err != nil {
		t.Fatalf("reinstall pkgb: %v", err)
	}
	wantAfterReinstall := []string{"fixture#pkgb#1.0.0", "pkgc#1.0.0", "pkga#1.0.0"}
	if got := declRawEntries(t, path); !reflect.DeepEqual(got, wantAfterReinstall) {
		t.Fatalf("after reinstall entries = %#v, want %#v", got, wantAfterReinstall)
	}
	_ = before
	if _, present := fix.installed(t)["pkgc"]; present {
		t.Fatal("staged manual addition pkgc was installed by env install")
	}

	if _, err := fix.install(t, "fixture#pkgd#1.0.0"); err != nil {
		t.Fatalf("install pkgd: %v", err)
	}
	want := []string{"fixture#pkgb#1.0.0", "pkgc#1.0.0", "pkga#1.0.0", "fixture#pkgd#1.0.0"}
	if got := declRawEntries(t, path); !reflect.DeepEqual(got, want) {
		t.Fatalf("after named install entries = %#v, want %#v", got, want)
	}

	// Generation manifest Enabled = resolved concrete roots only.
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatal(err)
	}
	gens, _, err := config.ListProfileGenerations(fix.paths, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) == 0 {
		t.Fatal("no generations")
	}
	current := gens[len(gens)-1]
	// ListProfileGenerations order is not guaranteed; find current.
	for _, g := range gens {
		if g.ID == settings.GenerationID {
			current = g
		}
	}
	seen := map[string]bool{}
	for _, e := range current.Enabled {
		seen[e] = true
	}
	for _, wantRoot := range []string{"fixture#pkga#1.0.0", "fixture#pkgb#1.0.0", "fixture#pkgd#1.0.0"} {
		if !seen[wantRoot] {
			t.Fatalf("generation Enabled %#v missing resolved root %s", current.Enabled, wantRoot)
		}
	}
	if seen["pkgc#1.0.0"] {
		t.Fatalf("generation Enabled %#v leaked staged manual addition pkgc", current.Enabled)
	}
	_ = profilefiles.ReadCurrent // (generation resolved via settings above)
}

// profiles update applies the declaration (installs staged pkgc)
// and qualifies legacy entries in place with the channel actually
// resolved from; a second profiles update leaves the (now qualified)
// file byte-identical.
func TestDeclSplitProfilesUpdateLeavesFileByteIdentical(t *testing.T) {
	fix := newDeclFixture(t)
	path := fix.profilePath(t)
	declWriteRaw(t, path, []string{"pkgb#1.0.0", "pkgc#1.0.0", "pkga#1.0.0"})

	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.UpdateProfileWithPlanWithOptions(fix.paths, "", true, opts, nil); err != nil {
		t.Fatalf("profiles update: %v", err)
	}
	want := []string{"fixture#pkgb#1.0.0", "fixture#pkgc#1.0.0", "fixture#pkga#1.0.0"}
	if got := declRawEntries(t, path); !reflect.DeepEqual(got, want) {
		t.Fatalf("after profiles update entries = %#v, want qualified %#v", got, want)
	}
	if got := fix.installed(t)["pkgc"]; got.Version != "1.0.0" {
		t.Fatalf("profiles update did not apply manual addition pkgc: %+v", got)
	}
	afterFirst, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateProfileWithPlanWithOptions(fix.paths, "", true, opts, nil); err != nil {
		t.Fatalf("second profiles update: %v", err)
	}
	afterSecond, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterSecond) != string(afterFirst) {
		t.Fatalf("second profiles update rewrote qualified declaration:\nfirst: %s\nsecond: %s", afterFirst, afterSecond)
	}
}

// Named delta: env remove deletes ONLY the target's entry, preserving
// the order/content of every other entry.
func TestDeclSplitRemoveNamedDeltaOnly(t *testing.T) {
	fix := newDeclFixture(t)
	path := fix.profilePath(t)
	declWriteRaw(t, path, []string{"pkgb#1.0.0", "pkga#1.0.0"})

	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(fix.paths, []string{"pkgb#latest"}, "", opts, nil, nil); err != nil {
		t.Fatalf("remove pkgb: %v", err)
	}
	want := []string{"pkga#1.0.0"}
	if got := declRawEntries(t, path); !reflect.DeepEqual(got, want) {
		t.Fatalf("after remove entries = %#v, want %#v", got, want)
	}
	if _, present := fix.installed(t)["pkgb"]; present {
		t.Fatal("pkgb still installed after remove")
	}
	if got := fix.installed(t)["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("pkga disturbed by remove: %+v", got)
	}
}

// env update scope: an update that bumps nothing leaves the file
// byte-identical; an update that bumps pkga rewrites ONLY pkga's
// entry version, preserving order and the untouched pkgb entry.
func TestDeclSplitEnvUpdateDeltaScope(t *testing.T) {
	fix := newDeclFixture(t)
	path := fix.profilePath(t)
	before := declWriteRaw(t, path, []string{"pkgb#1.0.0", "pkga#1.0.0"})

	// No newer pkgb exists: no-op update must not touch the file.
	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(fix.paths, "fixture#pkgb#latest", "", opts, nil, nil); err != nil {
		t.Fatalf("env update pkgb (no bump): %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("no-bump env update rewrote declaration:\nbefore: %s\nafter:  %s", before, after)
	}

	// Bump pkga 1.0.0 -> 2.0.0 (add a2 to the index).
	fix.repo.set(t, map[string][]byte{"a1": fix.spkgA1, "a2": fix.spkgA2, "b": fix.spkgB, "c": fix.spkgC, "d": fix.spkgD})
	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(fix.paths, "fixture#pkga#latest", "", opts, nil, nil); err != nil {
		t.Fatalf("env update pkga: %v", err)
	}
	want := []string{"pkgb#1.0.0", "pkga#2.0.0"}
	if got := declRawEntries(t, path); !reflect.DeepEqual(got, want) {
		t.Fatalf("after env update entries = %#v, want %#v", got, want)
	}
	if got := fix.installed(t)["pkga"]; got.Version != "2.0.0" {
		t.Fatalf("pkga not bumped: %+v", got)
	}
	if got := fix.installed(t)["pkgb"]; got.Version != "1.0.0" {
		t.Fatalf("pkgb disturbed by env update: %+v", got)
	}
}

// Legacy name==version: the pre-existing migration canonicalizes the
// entry in place (order preserved, no sorting churn) on the next
// writable commit, and nothing else in the file changes.
func TestDeclSplitLegacyEntryCanonicalizedInPlace(t *testing.T) {
	fix := newDeclFixture(t)
	path := fix.profilePath(t)
	declWriteRaw(t, path, []string{"pkgb==1.0.0", "pkga#1.0.0"})

	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.UpdateProfileWithPlanWithOptions(fix.paths, "", true, opts, nil); err != nil {
		t.Fatalf("profiles update with legacy entry: %v", err)
	}
	want := []string{"fixture#pkgb#1.0.0", "fixture#pkga#1.0.0"}
	if got := declRawEntries(t, path); !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy canonicalization+qualification entries = %#v, want %#v (order preserved)", got, want)
	}
}
