package app

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"testing"
	"time"
)

// rawPathTestSPKG creates a minimal SPKG/2 archive exactly as the
// production downloader expects: zstd-compressed tar with a manifest,
// checksums, and one executable payload file.
func rawPathTestSPKG(t *testing.T, name, version string) []byte {
	t.Helper()
	zstd, err := exec.LookPath("zstd")
	if err != nil {
		t.Skip("zstd is unavailable; SPKG repository fixture skipped")
	}
	payload := []byte("#!/bin/sh\nexit 0\n")
	sum := sha256.Sum256(payload)
	manifest := fmt.Sprintf("[package]\nname = %q\nversion = %q\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [%q]\n", name, version, "payload/bin/"+name)
	entries := []struct {
		name string
		body []byte
		mode int64
	}{
		{"checksums.sha256", []byte(hex.EncodeToString(sum[:]) + "  payload/bin/" + name + "\n"), 0o644},
		{"format-version", []byte("SPKG/2"), 0o644},
		{"package.toml", []byte(manifest), 0o644},
		{"payload/bin/" + name, payload, 0o755},
	}
	var tarBytes bytes.Buffer
	tw := tar.NewWriter(&tarBytes)
	for _, entry := range entries {
		hdr := &tar.Header{Name: entry.name, Mode: entry.mode, Size: int64(len(entry.body)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatPAX}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(zstd, "-q", "-c", "-T1")
	cmd.Stdin = bytes.NewReader(tarBytes.Bytes())
	compressed, err := cmd.Output()
	if err != nil {
		t.Fatalf("compress SPKG fixture: %v", err)
	}
	return compressed
}
