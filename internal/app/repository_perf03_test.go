package app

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

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

func downloadTempSnapshotApp(t *testing.T) map[string]bool {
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

func assertNoNewDownloadTemps(t *testing.T, before map[string]bool) {
	t.Helper()
	for path := range downloadTempSnapshotApp(t) {
		if !before[path] {
			t.Fatalf("download temp file %s leaked", path)
		}
	}
}

// PERF-03: a repository zip download lands as a file-backed artifact
// (RawPath set, Raw empty, content intact on disk) instead of being held
// in RAM; sha/size mismatches are still rejected with the download temp
// removed.
func TestDownloadRepositoryPackageFileBackedArtifact(t *testing.T) {
	raw := rawPathTestSPKG(t, "foo", "1.0.0")
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(raw)
	}))
	t.Cleanup(server.Close)

	entry := domain.RepositoryVersion{
		URL:    "pool/foo_1.0.0.spkg",
		SHA256: digest,
		Size:   int64(len(raw)),
	}
	artifact, err := downloadRepositoryPackageWithContext(context.Background(), server.URL, "foo", "1.0.0", entry, "test")
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	t.Cleanup(func() { removeArtifactRawPath(artifact) })
	if artifact.RawPath == "" {
		t.Fatal("artifact.RawPath empty, want file-backed download temp")
	}
	if len(artifact.Raw) != 0 {
		t.Fatalf("artifact.Raw holds %d bytes in RAM, want file-backed artifact", len(artifact.Raw))
	}
	content, err := os.ReadFile(artifact.RawPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(content, raw) {
		t.Fatal("artifact file still contains the external SPKG; want converted internal ZIP")
	}
	if artifact.Hash != digest {
		t.Fatalf("artifact.Hash = %q, want %q", artifact.Hash, digest)
	}
	contentSum := sha256.Sum256(content)
	if artifact.RawFileHash != hex.EncodeToString(contentSum[:]) || artifact.RawFileHash == digest {
		t.Fatalf("artifact.RawFileHash = %q, want converted ZIP digest distinct from SPKG digest %q", artifact.RawFileHash, digest)
	}
}

func TestDownloadRepositoryPackageMismatchesRemoveTemp(t *testing.T) {
	// Package test binaries run in parallel under `go test ./...` and
	// share os.TempDir(); other download tests create snowman-download-*
	// temps there too, which the snapshot-diff below would misread as
	// leaks. Isolate TMPDIR.
	t.Setenv("TMPDIR", t.TempDir())
	raw := rawPathTestSPKG(t, "foo", "1.0.0")
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(raw)
	}))
	t.Cleanup(server.Close)

	// Size mismatch (checked before digest, as before).
	before := downloadTempSnapshotApp(t)
	entry := domain.RepositoryVersion{URL: "pool/foo_1.0.0.zip", SHA256: digest, Size: int64(len(raw)) + 1}
	_, err := downloadRepositoryPackageWithContext(context.Background(), server.URL, "foo", "1.0.0", entry, "test")
	if err == nil {
		t.Fatal("size-mismatched download: expected error, got nil")
	}
	if appErr, ok := apperrors.As(err); !ok || appErr.Code != "checksum_mismatch" || !strings.Contains(appErr.Error(), "size mismatch") {
		t.Fatalf("size mismatch error = %v, want checksum_mismatch (size mismatch)", err)
	}
	assertNoNewDownloadTemps(t, before)

	// Digest mismatch.
	before = downloadTempSnapshotApp(t)
	entry = domain.RepositoryVersion{URL: "pool/foo_1.0.0.zip", SHA256: strings.Repeat("0", 64), Size: int64(len(raw))}
	_, err = downloadRepositoryPackageWithContext(context.Background(), server.URL, "foo", "1.0.0", entry, "test")
	if err == nil {
		t.Fatal("digest-mismatched download: expected error, got nil")
	}
	if appErr, ok := apperrors.As(err); !ok || appErr.Code != "checksum_mismatch" {
		t.Fatalf("digest mismatch error = %v, want checksum_mismatch", err)
	}
	assertNoNewDownloadTemps(t, before)
}
