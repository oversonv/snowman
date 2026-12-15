package apt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

// QUAL-11 pocket 2: a failed disk-cache write must surface as an error
// from the internal save path instead of being silently discarded
// (`_ = AtomicWriteFile`). The fetch itself stays best-effort (see
// LoadRepositoryIndex), but the failure is no longer invisible.
func TestSaveCachedRepositoryIndexReportsWriteFailure(t *testing.T) {
	// cacheDir is a regular file, so MkdirAll inside the save fails.
	blocker := filepath.Join(t.TempDir(), "cache-blocker")
	if err := os.WriteFile(blocker, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	ch := domain.Channel{Name: "main", URL: "https://example.org/repo", Distribution: "stable", Component: "main", Architecture: "amd64"}
	err := saveCachedRepositoryIndex(blocker, ch, cachedRepositoryIndex{
		ChannelURL: ch.URL,
		FetchedAt:  time.Now().UTC(),
	})
	if err == nil {
		t.Fatal("expected cache-save failure to be returned, got nil (silently discarded)")
	}
}

func TestSaveCachedRepositoryIndexSucceedsOnWritableDir(t *testing.T) {
	ch := domain.Channel{Name: "main", URL: "https://example.org/repo", Distribution: "stable", Component: "main", Architecture: "amd64"}
	cacheDir := filepath.Join(t.TempDir(), "cache")
	if err := saveCachedRepositoryIndex(cacheDir, ch, cachedRepositoryIndex{
		ChannelURL: ch.URL,
		FetchedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("writable cache save: %v", err)
	}
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, ch); ok {
		t.Fatal("entry without verification material must be a miss (SEC-02), got hit")
	}
}

// QUAL-11 police V2: LoadRepositoryIndex itself must stay best-effort
// when the cache save fails -- warn on stderr naming the channel, but
// return the fetched index with a nil error. The cacheDir is a regular
// file (structural failure, same mechanism as the test above) so
// MkdirAll inside the save fails after a successful signed fetch.
func TestLoadRepositoryIndexCacheSaveFailureWarnsAndReturnsIndex(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/main/d/demo/demo_1.0-1_aarch64.deb\nSize: 800\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	channel := domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}

	blocker := filepath.Join(t.TempDir(), "cache-blocker")
	if err := os.WriteFile(blocker, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}

	stderrPath := filepath.Join(t.TempDir(), "stderr.log")
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = stderrFile
	index, loadErr := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: blocker})
	os.Stderr = previousStderr
	if err := stderrFile.Close(); err != nil {
		t.Fatal(err)
	}
	stderrText, err := os.ReadFile(stderrPath)
	if err != nil {
		t.Fatal(err)
	}

	if loadErr != nil {
		t.Fatalf("cache-save failure must not fail the fetch outcome: %v (stderr %q)", loadErr, stderrText)
	}
	got := index.Packages["demo"]["1.0-1"]
	if got.File != "pool/main/d/demo/demo_1.0-1_aarch64.deb" || got.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("fetched index not returned usable after cache-save failure: %#v", got)
	}
	if !strings.Contains(string(stderrText), "warning: could not save repository cache for termux:") {
		t.Fatalf("expected channel-named cache-save warning on stderr, got %q", stderrText)
	}
}
