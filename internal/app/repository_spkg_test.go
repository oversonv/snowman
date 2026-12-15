package app

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

// buildTestSpkg builds a valid SPKG/2 fixture (tar + external zstd),
// mirroring rawPathTestZip's internal layout plus format-version.
func buildTestSpkg(t *testing.T, name string) []byte {
	t.Helper()
	zstdPath, err := exec.LookPath("zstd")
	if err != nil {
		t.Skip("zstd is unavailable; spkg app tests skipped")
	}
	payload := []byte("#!/bin/sh\nexit 0\n")
	digest := sha256.Sum256(payload)
	entries := []struct {
		name string
		body []byte
		mode int64
	}{
		{"format-version", []byte("SPKG/2"), 0o644},
		{"package.toml", rawPathTestManifest(name), 0o644},
		{"checksums.sha256", []byte(hex.EncodeToString(digest[:]) + "  payload/bin/" + name + "\n"), 0o644},
		{"payload/bin/" + name, payload, 0o755},
	}
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(zstdPath, "-c", "-q")
	cmd.Stdin = bytes.NewReader(tarBuf.Bytes())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("zstd compress spkg fixture: %v", err)
	}
	return out
}

func TestDownloadRepositoryPackageSpkg(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	raw := buildTestSpkg(t, "foo")
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(raw)
	}))
	t.Cleanup(server.Close)

	entry := domain.RepositoryVersion{
		URL: "pool/foo_1.0.0.spkg", SHA256: digest, Size: int64(len(raw)), Format: "spkg",
	}
	artifact, err := downloadRepositoryPackageWithContext(context.Background(), server.URL, "foo", "1.0.0", entry, "snowpkg")
	if err != nil {
		t.Fatalf("download spkg: %v", err)
	}
	t.Cleanup(func() { removeArtifactRawPath(artifact) })
	if artifact.Hash != digest {
		t.Fatalf("artifact.Hash = %q, want index sha %q", artifact.Hash, digest)
	}
	if artifact.Manifest.Name != "foo" || artifact.Manifest.Version != "1.0.0" {
		t.Fatalf("manifest = %+v", artifact.Manifest)
	}
	content, err := os.ReadFile(artifact.RawPath)
	if err != nil {
		t.Fatal(err)
	}
	zipSum := sha256.Sum256(content)
	if artifact.RawFileHash != hex.EncodeToString(zipSum[:]) {
		t.Fatalf("RawFileHash = %q, want sha256 of RawPath zip %q", artifact.RawFileHash, hex.EncodeToString(zipSum[:]))
	}
	if artifact.RawFileHash == digest {
		t.Fatal("RawFileHash must bind the converted zip, not the .spkg bytes")
	}

	// SHA mismatch: download temp must be cleaned.
	before := downloadTempSnapshotApp(t)
	badEntry := entry
	badEntry.SHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := downloadRepositoryPackageWithContext(context.Background(), server.URL, "foo", "1.0.0", badEntry, "snowpkg"); err == nil {
		t.Fatal("sha-mismatched spkg download: expected error")
	}
	assertNoNewDownloadTemps(t, before)
}
