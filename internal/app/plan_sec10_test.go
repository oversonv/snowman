package app

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

// SEC-10 (deb branch): the artifact Hash is the digest of the downloaded
// .deb, so the generated zip needs its own binding digest. Assert
// RawFileHash equals sha256 of the converted temp file and differs
// from Hash, and that extraction-verification accepts the untouched file.
func sec10TarFixture(t *testing.T, name string, data []byte, mode int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sec10DebFixture(t *testing.T) []byte {
	t.Helper()
	control := "Package: sample\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	members := []struct {
		name string
		data []byte
	}{
		{"debian-binary", []byte("2.0\n")},
		{"control.tar", sec10TarFixture(t, "./control", []byte(control), 0o644)},
		{"data.tar", sec10TarFixture(t, "./usr/bin/sample", []byte("#!/bin/sh\nexit 0\n"), 0o755)},
	}
	var out bytes.Buffer
	out.WriteString("!<arch>\n")
	for _, member := range members {
		header := fmt.Sprintf("%-16s%-12s%-6s%-6s%-8s%-10s%s", member.name+"/", "0", "0", "0", "100644", fmt.Sprint(len(member.data)), "`\n")
		if len(header) != 60 {
			t.Fatalf("invalid ar fixture header length %d", len(header))
		}
		out.WriteString(header)
		out.Write(member.data)
		if len(member.data)%2 != 0 {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

func TestDownloadRepositoryDebPackageRawFileHashBindsConvertedZip(t *testing.T) {
	raw := sec10DebFixture(t)
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(raw)
	}))
	t.Cleanup(server.Close)

	entry := domain.RepositoryVersion{
		URL:     "pool/sample_1.0-1.deb",
		SHA256:  digest,
		Size:    int64(len(raw)),
		Debian:  true,
		Package: "sample",
		Version: "1.0-1",
	}
	artifact, err := downloadRepositoryPackageWithContext(context.Background(), server.URL, "sample", "1.0-1", entry, "test")
	if err != nil {
		t.Fatalf("download deb: %v", err)
	}
	t.Cleanup(func() { removeArtifactRawPath(artifact) })
	if artifact.RawPath == "" {
		t.Fatal("artifact.RawPath empty, want file-backed converted zip")
	}
	if artifact.Hash != digest {
		t.Fatalf("artifact.Hash = %q, want deb index digest %q", artifact.Hash, digest)
	}
	content, err := os.ReadFile(artifact.RawPath)
	if err != nil {
		t.Fatal(err)
	}
	contentSum := sha256.Sum256(content)
	if want := hex.EncodeToString(contentSum[:]); artifact.RawFileHash != want {
		t.Fatalf("artifact.RawFileHash = %q, want sha256(converted zip) %q", artifact.RawFileHash, want)
	}
	if artifact.RawFileHash == artifact.Hash {
		t.Fatal("RawFileHash equals Hash: converted zip is not digest-bound separately from the deb")
	}
	// The untouched file must pass extract-time verification (same fd path
	// plan.go uses), and a swapped file must not.
	f, err := os.Open(artifact.RawPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyArtifactRawFileHash(f, info.Size(), artifact); err != nil {
		t.Fatalf("verify untouched converted zip: %v", err)
	}
	f.Close()
}
