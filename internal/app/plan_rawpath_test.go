package app

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

const rawPathTestHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func rawPathTestManifest(name string) []byte {
	return []byte("[package]\nname = \"" + name + "\"\nversion = \"1.0.0\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [\"payload/bin/" + name + "\"]\n")
}

func rawPathTestArtifact(t *testing.T, name, rawPath string) domain.PackageArtifact {
	t.Helper()
	// Mirror the download producers (SEC-10): bind the artifact to the
	// digest of the exact temp-file bytes present at inspect time.
	content, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	rawSum := sha256.Sum256(content)
	return domain.PackageArtifact{
		Manifest:    domain.PackageManifest{Name: name, Version: "1.0.0", Dependencies: []string{}, Entrypoints: []string{"payload/bin/" + name}},
		RawPath:     rawPath,
		RawFileHash: hex.EncodeToString(rawSum[:]),
		Hash:        rawPathTestHash,
		Files:       []string{"package.toml", "checksums.sha256", "payload/bin/" + name},
		Modes:       map[string]uint32{"package.toml": 0o644, "checksums.sha256": 0o644, "payload/bin/" + name: 0o755},
	}
}

func rawPathTestZip(t *testing.T, name string) []byte {
	t.Helper()
	payload := []byte("#!/bin/sh\nexit 0\n")
	digest := sha256.Sum256(payload)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{"package.toml", rawPathTestManifest(name), 0o644},
		{"checksums.sha256", []byte(hex.EncodeToString(digest[:]) + "  payload/bin/" + name + "\n"), 0o644},
		{"payload/bin/" + name, payload, 0o755},
	} {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		hdr.SetMode(e.mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func rawPathTestTemp(t *testing.T, content []byte) string {
	t.Helper()
	f, err := os.CreateTemp("", "snowman-artifact-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(f.Name()) })
	return f.Name()
}

func rawPathTestPaths(t *testing.T) platform.AppPaths {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(filepath.Dir(paths.Database), 0o755); err != nil {
		t.Fatal(err)
	}
	return paths
}

// writeVerifiedStorePackage writes a store dir that VerifyStoredPackage
// accepts, so commitPackagePlan takes the needsExtract==false path.
func writeVerifiedStorePackage(t *testing.T, paths platform.AppPaths, name string) {
	t.Helper()
	dir := store.PackageDirectory(rawPathTestHash, name, "1.0.0")
	root := filepath.Join(paths.Store, dir)
	if err := os.MkdirAll(filepath.Join(root, "payload", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("#!/bin/sh\nexit 0\n")
	digest := sha256.Sum256(payload)
	files := map[string]struct {
		data []byte
		mode os.FileMode
	}{
		"package.toml":        {rawPathTestManifest(name), 0o644},
		"checksums.sha256":    {[]byte(hex.EncodeToString(digest[:]) + "  payload/bin/" + name + "\n"), 0o644},
		"payload/bin/" + name: {payload, 0o755},
	}
	for rel, f := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.WriteFile(p, f.data, f.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, f.mode); err != nil {
			t.Fatal(err)
		}
	}
}

func assertRawPathRemoved(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("RawPath temp file %s still exists after commit (err=%v)", path, err)
	}
}

func TestCommitPackagePlanRemovesRawPathWhenExtractionSkipped(t *testing.T) {
	paths := rawPathTestPaths(t)
	writeVerifiedStorePackage(t, paths, "foo")

	rawPath := rawPathTestTemp(t, []byte("not-a-zip"))
	plan := newPackagePlanWithOptions(ExecutionOptions{})
	plan.Artifacts["foo"] = rawPathTestArtifact(t, "foo", rawPath)
	plan.Resolved["foo"] = installedPackageFromArtifact(plan.Artifacts["foo"])

	settings := domain.Settings{}
	if err := commitPackagePlan(paths, store.EmptyDatabase(), plan, settings, settings, settings, settings, false); err != nil {
		t.Fatalf("commitPackagePlan (skipped extraction): %v", err)
	}
	assertRawPathRemoved(t, rawPath)
}

func TestCommitPackagePlanRemovesRawPathAfterExtraction(t *testing.T) {
	paths := rawPathTestPaths(t)

	rawPath := rawPathTestTemp(t, rawPathTestZip(t, "foo"))
	plan := newPackagePlanWithOptions(ExecutionOptions{})
	plan.Artifacts["foo"] = rawPathTestArtifact(t, "foo", rawPath)
	plan.Resolved["foo"] = installedPackageFromArtifact(plan.Artifacts["foo"])

	settings := domain.Settings{}
	if err := commitPackagePlan(paths, store.EmptyDatabase(), plan, settings, settings, settings, settings, false); err != nil {
		t.Fatalf("commitPackagePlan (extraction): %v", err)
	}
	assertRawPathRemoved(t, rawPath)
	dir := store.PackageDirectory(rawPathTestHash, "foo", "1.0.0")
	if _, err := os.Stat(filepath.Join(paths.Store, dir, "payload", "bin", "foo")); err != nil {
		t.Fatalf("extracted payload missing: %v", err)
	}
}

func TestCommitPackagePlanRemovesLaterRawPathsWhenExtractionFails(t *testing.T) {
	paths := rawPathTestPaths(t)

	badPath := rawPathTestTemp(t, []byte("not-a-zip"))
	goodPath := rawPathTestTemp(t, rawPathTestZip(t, "zzz"))
	plan := newPackagePlanWithOptions(ExecutionOptions{})
	// "aaa" sorts first and fails extraction; "zzz" is never reached.
	plan.Artifacts["aaa"] = rawPathTestArtifact(t, "aaa", badPath)
	plan.Artifacts["zzz"] = rawPathTestArtifact(t, "zzz", goodPath)

	settings := domain.Settings{}
	if err := commitPackagePlan(paths, store.EmptyDatabase(), plan, settings, settings, settings, settings, false); err == nil {
		t.Fatal("commitPackagePlan with invalid first artifact: expected error, got nil")
	}
	assertRawPathRemoved(t, badPath)
	if _, err := os.Lstat(goodPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	} else if err == nil {
		t.Fatalf("later RawPath %s leaked after earlier extraction failure", goodPath)
	}
	if !strings.Contains(goodPath, "snowman-artifact-") {
		t.Fatalf("unexpected temp path %s", goodPath)
	}
}
