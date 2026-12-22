package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

// PERF-04: the artifact Hash must be the already-verified index digest
// (lower-cased), not a recomputation over the downloaded bytes, and a
// download whose bytes do not match the index digest must still be
// rejected before any inspect/convert work.
func TestDownloadRepositoryPackageHashReusesVerifiedDigestAndRejectsCorruption(t *testing.T) {
	raw := rawPathTestSPKG(t, "foo", "1.0.0")
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(raw)
	}))
	t.Cleanup(server.Close)

	entry := domain.RepositoryVersion{
		URL:    "pool/foo_1.0.0.spkg",
		SHA256: strings.ToUpper(digest), // index digests may be upper-case
		Size:   int64(len(raw)),
	}
	artifact, err := downloadRepositoryPackageWithContext(context.Background(), server.URL, "foo", "1.0.0", entry, "test")
	if err != nil {
		t.Fatalf("download with correct digest: %v", err)
	}
	// PERF-03: the artifact is file-backed; remove its temp on cleanup.
	t.Cleanup(func() { removeArtifactRawPath(artifact) })
	if artifact.Hash != digest {
		t.Fatalf("artifact.Hash = %q, want verified index digest %q", artifact.Hash, digest)
	}

	entry.SHA256 = strings.Repeat("0", 64)
	if _, err := downloadRepositoryPackageWithContext(context.Background(), server.URL, "foo", "1.0.0", entry, "test"); err == nil {
		t.Fatal("download with corrupted digest: expected error, got nil")
	} else if appErr, ok := apperrors.As(err); !ok || appErr.Code != "checksum_mismatch" {
		t.Fatalf("corrupted download error = %v, want checksum_mismatch", err)
	}
}
