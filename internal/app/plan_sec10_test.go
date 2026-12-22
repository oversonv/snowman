package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/store"
)

// SEC-10: the temp RawPath artifact must be digest-bound at inspect time
// and re-verified on the single fd opened for extraction. A same-user
// process that rename-swaps the temp file between download/inspect and
// plan extraction must not smuggle an uninspected (different identity)
// archive into the store.
func TestCommitPackagePlanRejectsRawPathSwappedAfterInspect(t *testing.T) {
	paths := rawPathTestPaths(t)

	// Artifact as produced by download+inspect of the benign "foo" zip.
	rawPath := rawPathTestTemp(t, rawPathTestZip(t, "foo"))
	plan := newPackagePlanWithOptions(ExecutionOptions{})
	plan.Artifacts["foo"] = rawPathTestArtifact(t, "foo", rawPath)
	plan.Resolved["foo"] = installedPackageFromArtifact(plan.Artifacts["foo"])

	// Attacker (same uid, TMPDIR listing reveals the name) rename-swaps
	// the artifact contents with a self-consistent but different package.
	swapPath := rawPathTestTemp(t, rawPathTestZip(t, "evil"))
	if err := os.Rename(swapPath, rawPath); err != nil {
		t.Fatal(err)
	}

	settings := domain.Settings{}
	err := commitPackagePlan(paths, store.EmptyDatabase(), plan, settings, settings, settings, settings, false)
	if err == nil {
		t.Fatal("commitPackagePlan with RawPath swapped after inspect: expected digest-mismatch error, got nil")
	}

	dir := store.PackageDirectory(rawPathTestHash, "foo", "1.0.0")
	if _, statErr := os.Stat(filepath.Join(paths.Store, dir, "payload", "bin", "evil")); !os.IsNotExist(statErr) {
		t.Fatalf("swapped artifact payload installed (stat err=%v)", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(paths.Store, dir, "payload", "bin", "foo")); !os.IsNotExist(statErr) {
		t.Fatalf(" benign payload installed despite aborted extraction (stat err=%v)", statErr)
	}
	assertRawPathRemoved(t, rawPath)
}

// SEC-10: SPKG is converted to an internal ZIP, so RawFileHash must bind
// the generated ZIP independently from the signed archive digest.
func TestDownloadRepositorySPKGPackageRawFileHashBindsConvertedZip(t *testing.T) {
	raw := rawPathTestSPKG(t, "sample", "1.0-1")
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(raw) }))
	t.Cleanup(server.Close)
	entry := domain.RepositoryVersion{URL: "pool/sample_1.0-1.spkg", SHA256: digest, Size: int64(len(raw)), Package: "sample", Version: "1.0-1"}
	artifact, err := downloadRepositoryPackageWithContext(context.Background(), server.URL, "sample", "1.0-1", entry, "test")
	if err != nil {
		t.Fatalf("download SPKG: %v", err)
	}
	t.Cleanup(func() { removeArtifactRawPath(artifact) })
	if artifact.RawPath == "" {
		t.Fatal("artifact.RawPath empty, want file-backed converted ZIP")
	}
	if artifact.Hash != digest {
		t.Fatalf("artifact.Hash = %q, want SPKG index digest %q", artifact.Hash, digest)
	}
	content, err := os.ReadFile(artifact.RawPath)
	if err != nil {
		t.Fatal(err)
	}
	contentSum := sha256.Sum256(content)
	if want := hex.EncodeToString(contentSum[:]); artifact.RawFileHash != want {
		t.Fatalf("artifact.RawFileHash = %q, want sha256(converted ZIP) %q", artifact.RawFileHash, want)
	}
	if artifact.RawFileHash == artifact.Hash {
		t.Fatal("RawFileHash equals Hash: converted ZIP is not separately digest-bound")
	}
	f, err := os.Open(artifact.RawPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyArtifactRawFileHash(f, info.Size(), artifact); err != nil {
		t.Fatalf("verify untouched converted ZIP: %v", err)
	}
	_ = f.Close()
}
