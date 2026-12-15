package domain_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

// domain has no executable behaviour of its own: the risk here is the
// persisted / emitted JSON wire format. store.json, channels.json and
// profile-generation manifests are read back by later releases, and CLI
// --json reports are consumed by scripts, so a tag rename or an omitempty
// flip is a breaking change that same-version round-trips cannot catch.
// These tests pin the wire format (key sets), not Go field behaviour.

func marshalMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("re-decode %s: %v", raw, err)
	}
	return out
}

func assertKeys(t *testing.T, what string, got map[string]any, want []string) {
	t.Helper()
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Fatalf("%s: missing JSON key %q in %v", what, key, got)
		}
	}
}

func assertNoKeys(t *testing.T, what string, got map[string]any, unwanted ...string) {
	t.Helper()
	for _, key := range unwanted {
		if _, ok := got[key]; ok {
			t.Fatalf("%s: unexpected JSON key %q in %v", what, key, got)
		}
	}
}

func TestInstalledPackageWireFormat(t *testing.T) {
	// Zero value: required keys are always emitted (store.json consumers
	// index them unconditionally); omitempty keys disappear. In
	// particular there must be no "frozen" key: LEG-15 removed
	// InstalledPackage.Frozen, frozen-ness derives from
	// Database.ProfileFrozen via LoadDatabase helpers.
	got := marshalMap(t, domain.InstalledPackage{})
	assertKeys(t, "zero InstalledPackage", got, []string{
		"name", "version", "hash", "manifest_hash", "checksums_hash",
		"dir", "source", "dependencies", "files", "entrypoints",
	})
	assertNoKeys(t, "zero InstalledPackage", got,
		"frozen", "description", "architecture", "size", "provides",
		"maintainer_scripts", "modes")

	full := domain.InstalledPackage{
		Name: "demo", Version: "1.0", Hash: "h", ManifestHash: "mh",
		ChecksumsHash: "ch", Dir: "d", Source: "main", Description: "demo pkg",
		Architecture: "amd64", Size: 42, Provides: "virt",
		Dependencies: []string{"dep#1"}, Files: []string{"bin/demo"},
		Entrypoints: []string{"demo"}, MaintainerScripts: []string{"postinst"},
		Modes: map[string]uint32{"bin/demo": 0o755},
	}
	got = marshalMap(t, full)
	assertKeys(t, "full InstalledPackage", got, []string{
		"description", "architecture", "size", "provides",
		"maintainer_scripts", "modes",
	})
	assertNoKeys(t, "full InstalledPackage", got, "frozen")

	// Round-trip preserves every field, including modes.
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var back domain.InstalledPackage
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, full) {
		t.Fatalf("round trip mismatch:\n got %#v\nwant %#v", back, full)
	}
}

func TestDatabaseWireFormat(t *testing.T) {
	got := marshalMap(t, domain.Database{})
	assertKeys(t, "zero Database", got, []string{"schema_version", "packages"})
	assertNoKeys(t, "zero Database", got,
		"legacy_packages", "artifacts", "profile_closures", "profile_frozen")

	full := domain.Database{
		SchemaVersion:   3,
		Packages:        map[string]domain.InstalledPackage{"demo#1.0": {Name: "demo"}},
		LegacyPackages:  map[string]domain.InstalledPackage{"old#1": {Name: "old"}},
		Artifacts:       map[string]domain.InstalledPackage{"demo#1.0": {Name: "demo"}},
		ProfileClosures: map[string]map[string]string{"default.toml": {"demo": "demo#1.0"}},
		ProfileFrozen:   map[string]map[string]string{"default.toml": {"demo": "1.0"}},
	}
	got = marshalMap(t, full)
	assertKeys(t, "full Database", got, []string{
		"schema_version", "packages", "legacy_packages", "artifacts",
		"profile_closures", "profile_frozen",
	})
	if got["schema_version"] != float64(3) {
		t.Fatalf("schema_version = %v, want 3 (persisted store schema numbering)", got["schema_version"])
	}
}

func TestSettingsWireFormatExcludesRuntimeState(t *testing.T) {
	// ProfileName/ProfilePath/GenerationID/EnabledNeedsNormalization are
	// process-local loader state (json:"-"); they must never leak into a
	// serialized settings/channels document.
	got := marshalMap(t, domain.Settings{
		Channels:                  []domain.Channel{{Name: "main", URL: "https://example.org/repo"}},
		Enabled:                   []string{"demo#1.0"},
		ProfileName:               "default.toml",
		ProfilePath:               "/home/user/.snowman/profiles/default.toml",
		GenerationID:              "gen1",
		EnabledNeedsNormalization: true,
	})
	assertKeys(t, "Settings", got, []string{"channels", "enabled"})
	assertNoKeys(t, "Settings", got,
		"ProfileName", "profile_name", "ProfilePath", "profile_path",
		"GenerationID", "generation_id", "EnabledNeedsNormalization",
		"enabled_needs_normalization")
}

func TestChannelWireFormat(t *testing.T) {
	minimal := marshalMap(t, domain.Channel{Name: "main", URL: "https://example.org/repo"})
	assertKeys(t, "minimal Channel", minimal, []string{"name", "url"})
	assertNoKeys(t, "minimal Channel", minimal,
		"distribution", "component", "architecture", "keyring")

	full := marshalMap(t, domain.Channel{
		Name: "main", URL: "https://example.org/repo", Distribution: "stable",
		Component: "main", Architecture: "amd64", Keyring: "/keys/main.gpg",
	})
	assertKeys(t, "full Channel", full, []string{
		"distribution", "component", "architecture", "keyring",
	})
}

func TestRepositoryIndexIsNeverSerialized(t *testing.T) {
	// Every field is json:"-": an index is a transient parse result.
	// Serializing it (even as {}) must not grow keys if a field is added.
	idx := domain.RepositoryIndex{
		Packages:         map[string]map[string]domain.RepositoryVersion{"demo": {}},
		Provides:         map[string][]string{"virt": {"demo"}},
		ProvidesVersions: map[string][]domain.ProvidedPackage{"virt": {{Package: "demo", Version: "1.0"}}},
		Debian:           true,
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(raw)) != "{}" {
		t.Fatalf("RepositoryIndex marshaled to %s, want {}", raw)
	}
	var back domain.RepositoryIndex
	if err := json.Unmarshal([]byte(`{"Packages":{},"Debian":true}`), &back); err != nil {
		t.Fatal(err)
	}
	if back.Packages != nil || back.Debian {
		t.Fatalf("json:\"-\" fields populated from JSON: %#v", back)
	}
}

func TestProfileGenerationWireFormat(t *testing.T) {
	// Pins the generation-manifest keys profilefiles hashes and persists:
	// digest covers this document with Digest cleared (profilefiles.Digest),
	// so every other key name here is part of the digest input format.
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	gen := domain.ProfileGeneration{
		SchemaVersion: 1, ID: "gen1", Profile: "default.toml", CreatedAt: created,
		Enabled: []string{"demo#1.0"}, Closure: map[string]string{"demo": "demo#1.0"},
		Frozen: map[string]string{"demo": "1.0"}, Digest: "abc123",
	}
	got := marshalMap(t, gen)
	assertKeys(t, "ProfileGeneration", got, []string{
		"schema_version", "id", "profile", "created_at", "enabled",
		"closure", "frozen", "digest",
	})
	if got["created_at"] != "2026-01-02T03:04:05Z" {
		t.Fatalf("created_at = %v, want RFC3339 UTC", got["created_at"])
	}
	raw, err := json.Marshal(gen)
	if err != nil {
		t.Fatal(err)
	}
	var back domain.ProfileGeneration
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.SchemaVersion != gen.SchemaVersion || back.ID != gen.ID ||
		back.Profile != gen.Profile || !back.CreatedAt.Equal(created) ||
		back.Digest != gen.Digest || back.Closure["demo"] != "demo#1.0" ||
		back.Frozen["demo"] != "1.0" || len(back.Enabled) != 1 {
		t.Fatalf("round trip mismatch: %#v", back)
	}
}

func TestCLIReportWireFormat(t *testing.T) {
	// SearchResult.Installed has no omitempty: scripts distinguish
	// "installed":false from an absent key, so false must be emitted.
	got := marshalMap(t, domain.SearchResult{Channel: "main", Name: "demo", Version: "1.0"})
	assertKeys(t, "SearchResult", got, []string{"channel", "name", "version", "installed"})
	if got["installed"] != false {
		t.Fatalf("installed = %v, want false emitted explicitly", got["installed"])
	}
	assertNoKeys(t, "SearchResult", got, "description")

	// PackageInfo.Size likewise has no omitempty (a 0-byte/unknown size is
	// still reported), while descriptive extras are omitted when empty.
	got = marshalMap(t, domain.PackageInfo{Channel: "main", Name: "demo", Version: "1.0", Architecture: "amd64"})
	assertKeys(t, "PackageInfo", got, []string{
		"channel", "name", "version", "architecture", "size",
	})
	assertNoKeys(t, "PackageInfo", got,
		"dependencies", "host_dependencies", "provides", "description",
		"installed_version", "available_versions")
}
