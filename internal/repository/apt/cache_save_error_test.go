package apt

import (
	"os"
	"path/filepath"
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
