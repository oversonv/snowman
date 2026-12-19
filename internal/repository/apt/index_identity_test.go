package apt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

// PROFILE-P2: spkg identity is the SHA-256 of the raw index.json
// bytes actually parsed.
func TestParseSnowpkgIndexIdentityIsRawIndexHash(t *testing.T) {
	raw, err := json.Marshal(snowpkgIndex{
		Format: 2,
		Packages: []snowpkgEntry{
			{Name: "demo", Version: "1.0.0", Architecture: "all", Filename: "demo.tar", SHA256: strings.Repeat("a", 64)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	index, err := parseSnowpkgIndex(raw)
	if err != nil {
		t.Fatalf("parseSnowpkgIndex: %v", err)
	}
	sum := sha256.Sum256(raw)
	if want := hex.EncodeToString(sum[:]); index.IndexIdentity != want {
		t.Fatalf("IndexIdentity = %q, want sha256(raw index)=%q", index.IndexIdentity, want)
	}
}

// PROFILE-P2: apt identity is SHA-256 over (arch, NUL, decompressed
// Packages bytes, NUL) in load order, and the disk-cache path
// reproduces the identical identity from the verified cached bytes.
func TestAPTIndexIdentityFreshAndCachedAgree(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0.0\nArchitecture: all\nFilename: pool/main/d/demo/demo_1.0.0_all.deb\nSize: 100\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}

	rawPackages := []byte(strings.Join(packages, "\n\n") + "\n")
	h := sha256.New()
	indexIdentityAdd(h, "aarch64", rawPackages)
	want := indexIdentitySum(h)

	index, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{})
	if err != nil {
		t.Fatalf("LoadRepositoryIndex: %v", err)
	}
	if index.IndexIdentity != want {
		t.Fatalf("fresh IndexIdentity = %q, want %q", index.IndexIdentity, want)
	}

	cacheDir := t.TempDir()
	first, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("LoadRepositoryIndex (cache seed): %v", err)
	}
	second, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("LoadRepositoryIndex (cache hit): %v", err)
	}
	if first.IndexIdentity != want || second.IndexIdentity != want {
		t.Fatalf("cache-path identities = %q/%q, want %q", first.IndexIdentity, second.IndexIdentity, want)
	}
}
