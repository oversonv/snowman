package apt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// PERF-03: FetchToFileLimitedWithProgress streams to a temp file (hashing
// while copying) instead of buffering the body in RAM; oversize bodies are
// rejected and their partial temp file removed.
func downloadTempSnapshot(t *testing.T) map[string]bool {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(os.TempDir(), "snowman-download-*"))
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	for _, m := range matches {
		set[m] = true
	}
	return set
}

func TestFetchToFileLimitedWithProgressStreamsAndHashes(t *testing.T) {
	payload := bytes.Repeat([]byte("snowman-"), 10000)
	sum := sha256.Sum256(payload)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(payload)
	}))
	t.Cleanup(server.Close)

	var progress [][2]int64
	fetched, err := FetchToFileLimitedWithProgress(context.Background(), server.URL+"/pkg.deb", int64(len(payload)), func(done, total int64) {
		progress = append(progress, [2]int64{done, total})
	})
	if err != nil {
		t.Fatalf("fetch to file: %v", err)
	}
	t.Cleanup(func() { os.Remove(fetched.Path) })
	if fetched.Size != int64(len(payload)) {
		t.Fatalf("size = %d, want %d", fetched.Size, len(payload))
	}
	if fetched.SHA256Hex != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha256 = %q, want streaming digest %q", fetched.SHA256Hex, hex.EncodeToString(sum[:]))
	}
	content, err := os.ReadFile(fetched.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, payload) {
		t.Fatal("downloaded file content differs from served payload")
	}
	if len(progress) == 0 || progress[len(progress)-1][0] != int64(len(payload)) {
		t.Fatalf("progress callbacks = %v, want final done == payload size", progress)
	}
}

func TestFetchToFileLimitedWithProgressOversizeRemovesTemp(t *testing.T) {
	// Package test binaries run in parallel under `go test ./...` and
	// share os.TempDir(); the app package's download tests create
	// snowman-download-* temps there too, which the snapshot-diff below
	// would misread as leaks (observed CI flake). Isolate TMPDIR.
	t.Setenv("TMPDIR", t.TempDir())
	payload := bytes.Repeat([]byte("x"), 4096)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(payload)
	}))
	t.Cleanup(server.Close)

	before := downloadTempSnapshot(t)
	_, err := FetchToFileLimitedWithProgress(context.Background(), server.URL+"/pkg.deb", 1024, nil)
	if err == nil || !strings.Contains(err.Error(), "response exceeds size limit") {
		t.Fatalf("oversize fetch error = %v, want size-limit error", err)
	}
	for path := range downloadTempSnapshot(t) {
		if !before[path] {
			t.Fatalf("oversize download leaked temp file %s", path)
		}
	}
}
