package apt

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

// SEC-02 regression: a verified fetch populates the disk cache; hand-editing
// the cached Packages entries (attacker filename+sha256, still within TTL)
// must not be trusted on a cache hit.
func TestDiskCacheRejectsTamperedPackagesEntries(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/main/d/demo/demo_1.0-1_aarch64.deb\nSize: 800\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	cacheDir := t.TempDir()

	fresh, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	orig := fresh.Packages["demo"]["1.0-1"]
	if orig.File == "" || orig.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("unexpected fresh entry: %#v", orig)
	}

	// Tamper with the cached JSON exactly as an attacker with write access
	// to the cache dir would: substitute attacker file+hash.
	cachePath := repositoryDiskCachePath(cacheDir, channel)
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	// PERF-05: verified saves no longer write a "packages" field at all.
	// Inject one with attacker entries; it must still be ignored.
	doc["packages"] = map[string]any{
		"demo": map[string]any{
			"1.0-1": map[string]any{
				"file":   "pool/evil/evil_1.0-1_aarch64.deb",
				"sha256": strings.Repeat("e", 64),
			},
		},
	}
	tampered, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, tampered, 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.Packages["demo"]["1.0-1"]
	if got.File != orig.File || got.SHA256 != orig.SHA256 {
		t.Fatalf("tampered cache entry was trusted: got file=%q sha256=%q, want original file=%q sha256=%q", got.File, got.SHA256, orig.File, orig.SHA256)
	}
}

// SEC-02 regression: a cache file seeded from scratch (legacy format, no
// verification material — as a poisoned cache from an earlier unverified
// write would look) must be a miss, never a trusted hit.
func TestDiskCacheRejectsSeededLegacyCacheWithoutVerificationMaterial(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/main/d/demo/demo_1.0-1_aarch64.deb\nSize: 800\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	cacheDir := t.TempDir()

	// Seed a legacy-format cache entry pointing at an attacker package.
	idx := domain.RepositoryIndex{
		Debian: true,
		Packages: map[string]map[string]domain.RepositoryVersion{
			"demo": {"1.0-1": {Package: "demo", Version: "1.0-1", File: "pool/evil/evil.deb", SHA256: strings.Repeat("e", 64), Size: 1, Architecture: "aarch64", Debian: true}},
		},
	}
	SaveRepositoryIndexToDiskCache(cacheDir, channel, idx)
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel); ok {
		t.Fatal("seeded legacy cache without verification material was trusted as a hit")
	}

	loaded, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.Packages["demo"]["1.0-1"]
	if got.File != "pool/main/d/demo/demo_1.0-1_aarch64.deb" || got.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("expected verified refetch after rejecting seeded cache, got %#v", got)
	}
}

// A legitimately verified cache must still serve offline (no network):
// re-verification runs against the cached signed Release material.
func TestDiskCacheVerifiedHitWithoutNetwork(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/main/d/demo/demo_1.0-1_aarch64.deb\nSize: 800\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	cacheDir := t.TempDir()
	if _, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir}); err != nil {
		t.Fatal(err)
	}
	server.Close() // no network from here on

	loaded, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel)
	if !ok {
		t.Fatal("verified cache should hit offline")
	}
	got := loaded.Packages["demo"]["1.0-1"]
	if got.File != "pool/main/d/demo/demo_1.0-1_aarch64.deb" || got.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("offline cache entry mismatch: %#v", got)
	}
	info, err := os.Stat(repositoryDiskCachePath(cacheDir, channel))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("cache file permissions = %o, want owner-only", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm()&0o077 != 0 {
		t.Fatalf("cache dir permissions = %o, want owner-only", dirInfo.Mode().Perm())
	}
}

// PERF-05: verified cache saves omit the legacy parsed "packages" JSON
// (verified hits re-parse IndexFiles), and a verified hit does not decode
// a "packages" field even when one is present with a shape that cannot
// decode into the old nested map type.
func TestDiskCacheVerifiedSaveOmitsPackagesAndHitIgnoresIt(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/main/d/demo/demo_1.0-1_aarch64.deb\nSize: 800\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	cacheDir := t.TempDir()
	if _, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir}); err != nil {
		t.Fatal(err)
	}

	cachePath := repositoryDiskCachePath(cacheDir, channel)
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"packages":`) {
		t.Fatalf("verified cache save still writes legacy packages field: %.200s", raw)
	}
	if !strings.Contains(string(raw), `"index_files":`) {
		t.Fatal("verified cache save is missing index_files verification material")
	}

	// Inject a packages field whose value could never decode into the old
	// map type. A verified hit must not decode (or be poisoned by) it.
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["packages"] = json.RawMessage(`"not-a-packages-map"`)
	tampered, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	server.Close() // hit must come from disk cache, not the network

	loaded, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel)
	if !ok {
		t.Fatal("verified cache with undecodable legacy packages field should still hit")
	}
	got := loaded.Packages["demo"]["1.0-1"]
	if got.File != "pool/main/d/demo/demo_1.0-1_aarch64.deb" || got.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("offline cache entry mismatch: %#v", got)
	}
}

// BUG-15 regression (SEC-02 guard pin): a cached entry whose FetchedAt is
// far in the future must be a miss, not a never-expiring hit (pre-SEC-02
// age was negative, so now.Sub(FetchedAt) > TTL never fired). The guard in
// LoadRepositoryIndexFromDiskCache rejects FetchedAt beyond a 10-minute
// clock-skew allowance (same precedent as ValidateReleaseFreshness's
// Release Date check); within-skew future timestamps still hit so a device
// clock slightly ahead of the writer does not brick caching, and their
// expiry is still bounded (FetchedAt + RepositoryCacheTTL).
func TestDiskCacheFutureFetchedAtBeyondSkewIsMiss(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/main/d/demo/demo_1.0-1_aarch64.deb\nSize: 800\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	cacheDir := t.TempDir()
	if _, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir}); err != nil {
		t.Fatal(err)
	}

	cachePath := repositoryDiskCachePath(cacheDir, channel)
	setFetchedAt := func(fetchedAt time.Time) {
		t.Helper()
		raw, err := os.ReadFile(cachePath)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		doc["fetched_at"] = fetchedAt.Format(time.RFC3339Nano)
		tampered, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cachePath, tampered, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Control: honest-age verified cache hits.
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel); !ok {
		t.Fatal("honest-age verified cache should hit")
	}

	// Within the 10-minute clock-skew allowance a future FetchedAt still hits.
	setFetchedAt(time.Now().Add(5 * time.Minute))
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel); !ok {
		t.Fatal("within-skew future FetchedAt should still hit (clock-skew tolerance)")
	}

	// Beyond the skew allowance it must be a miss, never a trusted hit.
	setFetchedAt(time.Now().Add(24 * time.Hour))
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel); ok {
		t.Fatal("far-future FetchedAt cache entry was trusted as a hit (BUG-15)")
	}

	// The miss path refetches+re-verifies over the network and returns the
	// genuine entry, re-saving a fresh cache that hits again.
	loaded, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Packages["demo"]["1.0-1"]; got.File != "pool/main/d/demo/demo_1.0-1_aarch64.deb" || got.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("expected verified refetch after future-FetchedAt miss, got %#v", got)
	}
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel); !ok {
		t.Fatal("cache re-saved after refetch should hit")
	}
}
