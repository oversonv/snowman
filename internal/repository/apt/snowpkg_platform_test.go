package apt

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func snowpkgPlatformIndexRaw(t *testing.T, entries []snowpkgEntry) []byte {
	t.Helper()
	raw, err := json.Marshal(snowpkgIndex{Format: 2, Channel: "snowpkg", Packages: entries})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func pythonPlatformEntries() []snowpkgEntry {
	return []snowpkgEntry{
		{Name: "python", Version: "3.15.2", Architecture: "arm64", Platform: "android",
			Filename: "packages/python_3.15.2_aarch64.spkg", SHA256: strings.Repeat("a", 64), Size: 1},
		{Name: "python", Version: "3.15.2", Architecture: "arm64", Platform: "linux",
			Filename: "packages/python_3.15.2_arm64.spkg", SHA256: strings.Repeat("b", 64), Size: 2},
		{Name: "python", Version: "3.15.2", Architecture: "amd64", Platform: "linux",
			Filename: "packages/python_3.15.2_amd64.spkg", SHA256: strings.Repeat("c", 64), Size: 3},
	}
}

// The mixed-platform index must parse without a duplicate conflict
// (android/arm64 vs linux/arm64 differ only by platform), and each
// simulated runtime must select its own build.
func TestParseSnowpkgIndexPlatformSelection(t *testing.T) {
	raw := snowpkgPlatformIndexRaw(t, pythonPlatformEntries())
	cases := []struct {
		goos, goarch, wantFile, wantPlatform string
	}{
		{"android", "arm64", "packages/python_3.15.2_aarch64.spkg", "android"},
		{"linux", "arm64", "packages/python_3.15.2_arm64.spkg", "linux"},
		{"linux", "amd64", "packages/python_3.15.2_amd64.spkg", "linux"},
	}
	for _, tc := range cases {
		index, err := parseSnowpkgIndexFor(raw, tc.goos, tc.goarch)
		if err != nil {
			t.Fatalf("%s/%s: parse: %v", tc.goos, tc.goarch, err)
		}
		entry, ok := index.Packages["python"]["3.15.2"]
		if !ok {
			t.Fatalf("%s/%s: python 3.15.2 missing from %+v", tc.goos, tc.goarch, index.Packages)
		}
		if entry.File != tc.wantFile || entry.Platform != tc.wantPlatform {
			t.Errorf("%s/%s: picked file=%q platform=%q, want %q/%q", tc.goos, tc.goarch, entry.File, entry.Platform, tc.wantFile, tc.wantPlatform)
		}
	}
}

// Legacy entries without a platform field stay selectable on any
// runtime with a matching architecture (backcompat).
func TestParseSnowpkgIndexLegacyNoPlatformSelectableAnywhere(t *testing.T) {
	entries := []snowpkgEntry{
		{Name: "foo", Version: "1.0.0", Architecture: "arm64",
			Filename: "pool/foo_1.0.0_aarch64.spkg", SHA256: strings.Repeat("d", 64), Size: 1},
	}
	raw := snowpkgPlatformIndexRaw(t, entries)
	for _, runtime := range [][2]string{{"android", "arm64"}, {"linux", "arm64"}} {
		index, err := parseSnowpkgIndexFor(raw, runtime[0], runtime[1])
		if err != nil {
			t.Fatalf("%s/%s: %v", runtime[0], runtime[1], err)
		}
		if _, ok := index.Packages["foo"]["1.0.0"]; !ok {
			t.Errorf("%s/%s: legacy entry not selectable", runtime[0], runtime[1])
		}
	}
}

// Same-platform conflicting duplicates still error.
func TestParseSnowpkgIndexSamePlatformDuplicateConflicts(t *testing.T) {
	dup := pythonPlatformEntries()[1] // linux/arm64
	dup.SHA256 = strings.Repeat("e", 64)
	raw := snowpkgPlatformIndexRaw(t, []snowpkgEntry{pythonPlatformEntries()[1], dup})
	_, err := parseSnowpkgIndexFor(raw, "linux", "arm64")
	if err == nil || !strings.Contains(err.Error(), "conflicting duplicate") {
		t.Fatalf("same-platform duplicate error = %v, want conflicting duplicate", err)
	}
	// Identical same-platform duplicates still dedupe silently.
	raw = snowpkgPlatformIndexRaw(t, []snowpkgEntry{pythonPlatformEntries()[1], pythonPlatformEntries()[1]})
	if _, err := parseSnowpkgIndexFor(raw, "linux", "arm64"); err != nil {
		t.Fatalf("identical duplicate: %v", err)
	}
}

// Entries whose platform does not match the runtime are never
// selectable: a platform-mismatched-only index yields the same
// not-supported error as an arch-mismatched one, never a wrong-OS pick.
func TestParseSnowpkgIndexPlatformMismatchOnlyNotFound(t *testing.T) {
	raw := snowpkgPlatformIndexRaw(t, []snowpkgEntry{pythonPlatformEntries()[0]}) // android/arm64 only
	_, err := parseSnowpkgIndexFor(raw, "linux", "arm64")
	if err == nil || !strings.Contains(err.Error(), "has no arm64 packages") {
		t.Fatalf("platform-mismatch-only error = %v, want unsupported-architecture (has no arm64 packages)", err)
	}
}

// Find (latest + exact) and Select (constraint) paths operate on the
// platform-filtered index: feed each simulated runtime's parsed index
// through the real cached Find/Select entry points.
func TestSnowpkgPlatformSelectionViaFindAndSelect(t *testing.T) {
	raw := snowpkgPlatformIndexRaw(t, pythonPlatformEntries())
	channel := domain.Channel{Name: "spkg", URL: "https://example.invalid/repo", Format: "spkg"}
	settings := domain.Settings{Channels: []domain.Channel{channel}}
	cases := []struct {
		goos, goarch, wantFile string
	}{
		{"android", "arm64", "packages/python_3.15.2_aarch64.spkg"},
		{"linux", "arm64", "packages/python_3.15.2_arm64.spkg"},
		{"linux", "amd64", "packages/python_3.15.2_amd64.spkg"},
	}
	for _, tc := range cases {
		index, err := parseSnowpkgIndexFor(raw, tc.goos, tc.goarch)
		if err != nil {
			t.Fatalf("%s/%s: parse: %v", tc.goos, tc.goarch, err)
		}
		cache := map[string]domain.RepositoryIndex{RepositoryIndexCacheKey(channel): index}

		_, _, ver, entry, err := FindRepositoryVersionCached(context.Background(), settings, "python", "latest", "", CacheOptions{}, cache)
		if err != nil || ver != "3.15.2" || entry.File != tc.wantFile {
			t.Errorf("%s/%s Find latest: ver=%q file=%q err=%v, want 3.15.2/%q", tc.goos, tc.goarch, ver, entry.File, err, tc.wantFile)
		}
		_, _, ver, entry, err = FindRepositoryVersionCached(context.Background(), settings, "python", "3.15.2", "", CacheOptions{}, cache)
		if err != nil || ver != "3.15.2" || entry.File != tc.wantFile {
			t.Errorf("%s/%s Find exact: ver=%q file=%q err=%v, want 3.15.2/%q", tc.goos, tc.goarch, ver, entry.File, err, tc.wantFile)
		}
		_, _, ver, entry, err = SelectRepositoryVersionCached(context.Background(), settings, "python", ">=3.0", "", CacheOptions{}, cache)
		if err != nil || ver != "3.15.2" || entry.File != tc.wantFile {
			t.Errorf("%s/%s Select >=3.0: ver=%q file=%q err=%v, want 3.15.2/%q", tc.goos, tc.goarch, ver, entry.File, err, tc.wantFile)
		}
	}
}
