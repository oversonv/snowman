package apt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
)

// LOCK-P1: a fresh load with a CacheDir persists a content-addressed
// snapshot; LoadIndexSnapshot reconstructs the identical index
// (identity + Packages) from it.
func TestIndexSnapshotPersistAndReconstructAPT(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0.0\nArchitecture: all\nFilename: pool/main/d/demo/demo_1.0.0_all.deb\nSize: 100\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	cacheDir := t.TempDir()

	index, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("LoadRepositoryIndex: %v", err)
	}
	if index.IndexIdentity == "" {
		t.Fatal("loaded index has no identity")
	}
	snapPath := filepath.Join(IndexSnapshotDir(cacheDir), index.IndexIdentity+".json")
	if info, err := os.Lstat(snapPath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("snapshot file missing at %s: %v", snapPath, err)
	}
	loaded, found, err := LoadIndexSnapshot(cacheDir, channel, index.IndexIdentity)
	if err != nil || !found {
		t.Fatalf("LoadIndexSnapshot: found=%v err=%v", found, err)
	}
	if loaded.IndexIdentity != index.IndexIdentity {
		t.Fatalf("reconstructed identity = %q, want %q", loaded.IndexIdentity, index.IndexIdentity)
	}
	if len(loaded.Packages) != len(index.Packages) {
		t.Fatalf("reconstructed Packages = %d keys, want %d", len(loaded.Packages), len(index.Packages))
	}
	for key, versions := range index.Packages {
		for ver, entry := range versions {
			got, ok := loaded.Packages[key][ver]
			if !ok || got.SHA256 != entry.SHA256 || got.File != entry.File || got.Version != entry.Version {
				t.Fatalf("reconstructed entry %s#%s = %+v, want %+v", key, ver, got, entry)
			}
		}
	}
	// Identity is the lookup key: an unknown identity is a miss.
	if _, found, err := LoadIndexSnapshot(cacheDir, channel, strings.Repeat("0", 64)); found || err != nil {
		t.Fatalf("unknown identity: found=%v err=%v, want miss", found, err)
	}
}

// LOCK-P1: spkg snapshots store the raw index bytes keyed by their
// SHA-256 (the identity) and reconstruct identically.
func TestIndexSnapshotPersistAndReconstructSpkg(t *testing.T) {
	server := snowpkgTestServer(t, []snowpkgEntry{snowpkgEntryFor(platform.GOARCH)}, false)
	channel := domain.Channel{Name: "snowpkg", URL: server.URL, Format: "spkg"}
	cacheDir := t.TempDir()

	index, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("LoadRepositoryIndex: %v", err)
	}
	if !IndexSnapshotExists(cacheDir, index.IndexIdentity) {
		t.Fatalf("spkg snapshot missing for identity %s", index.IndexIdentity)
	}
	loaded, found, err := LoadIndexSnapshot(cacheDir, channel, index.IndexIdentity)
	if err != nil || !found {
		t.Fatalf("LoadIndexSnapshot: found=%v err=%v", found, err)
	}
	if loaded.IndexIdentity != index.IndexIdentity {
		t.Fatalf("reconstructed identity = %q, want %q", loaded.IndexIdentity, index.IndexIdentity)
	}
	if _, ok := loaded.Packages["foo"]["1.0.0"]; !ok {
		t.Fatalf("reconstructed spkg index missing foo#1.0.0: %+v", loaded.Packages)
	}
}

// LOCK-P1: tampered snapshot bytes are a hard invalid_repository
// error naming the channel (never a silent miss / live fallback).
func TestIndexSnapshotTamperIsHardError(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0.0\nArchitecture: all\nFilename: pool/main/d/demo/demo_1.0.0_all.deb\nSize: 100\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	cacheDir := t.TempDir()
	index, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("LoadRepositoryIndex: %v", err)
	}
	snapPath := filepath.Join(IndexSnapshotDir(cacheDir), index.IndexIdentity+".json")
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	// Flip one byte inside the stored payload (last byte of file is
	// JSON structure; flip a byte in the middle of the base64 data).
	tampered := append([]byte(nil), raw...)
	idx := len(tampered) / 2
	if tampered[idx] == 'A' {
		tampered[idx] = 'B'
	} else {
		tampered[idx] = 'A'
	}
	if err := os.WriteFile(snapPath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	_, found, err := LoadIndexSnapshot(cacheDir, channel, index.IndexIdentity)
	if err == nil {
		t.Fatalf("tampered snapshot: found=%v err=nil, want hard error", found)
	}
	if found {
		t.Fatal("tampered snapshot reported found")
	}
	if !strings.Contains(err.Error(), "termux") {
		t.Fatalf("tamper error must name the channel: %v", err)
	}
	if !strings.Contains(err.Error(), "mismatch") && !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("tamper error must describe mismatch/corruption: %v", err)
	}
}

// LOCK-P1: DryRun loads never write snapshots (mirrors disk-cache
// write gating).
func TestIndexSnapshotNotWrittenOnDryRun(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0.0\nArchitecture: all\nFilename: pool/main/d/demo/demo_1.0.0_all.deb\nSize: 100\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	cacheDir := t.TempDir()
	index, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir, DryRun: true})
	if err != nil {
		t.Fatalf("LoadRepositoryIndex dry-run: %v", err)
	}
	if IndexSnapshotExists(cacheDir, index.IndexIdentity) {
		t.Fatal("dry-run load wrote an index snapshot")
	}
	if _, err := os.Lstat(IndexSnapshotDir(cacheDir)); !os.IsNotExist(err) {
		t.Fatalf("dry-run load created snapshot dir (err=%v)", err)
	}
}
