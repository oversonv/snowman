package store

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
)

type treehashZipEntry struct {
	name    string
	mode    os.FileMode
	content []byte
	mtime   time.Time
}

func buildTreehashZip(t *testing.T, entries []treehashZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, mode os.FileMode, content []byte, mtime time.Time) {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: mtime}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "[package]\nname = \"tool\"\nversion = \"1.0.0\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [\"payload/bin/tool\"]\nmaintainer_scripts = [\"postinst\"]\n"
	var checksumLines []string
	for _, e := range entries {
		if strings.HasPrefix(e.name, "payload/") {
			sum := sha256.Sum256(e.content)
			checksumLines = append(checksumLines, hex.EncodeToString(sum[:])+"  "+e.name)
		}
	}
	write("package.toml", 0o644, []byte(manifest), time.Unix(1700000000, 0))
	write("checksums.sha256", 0o644, []byte(strings.Join(checksumLines, "\n")+"\n"), time.Unix(1700000000, 0))
	for _, e := range entries {
		mtime := e.mtime
		if mtime.IsZero() {
			mtime = time.Unix(1700000000, 0)
		}
		write(e.name, e.mode, e.content, mtime)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func baseTreehashEntries() []treehashZipEntry {
	return []treehashZipEntry{
		{name: "payload/bin/tool", mode: 0o755, content: []byte("#!/bin/sh\necho hi\n")},
		{name: "payload/lib/data.txt", mode: 0o644, content: []byte("data\n")},
		{name: "payload/bin/link", mode: os.ModeSymlink | 0o777, content: []byte("tool")},
		{name: "maintainer/postinst", mode: 0o755, content: []byte("#!/bin/sh\necho post\n")},
	}
}

func treeHashOfZip(t *testing.T, raw []byte) string {
	t.Helper()
	ctx := context.Background()
	manifest, _, err := InspectPackageArchive(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	hash, err := TreeHashFromZip(reader, manifest)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestTreeHashZipMatchesExtractedDir(t *testing.T) {
	ctx := context.Background()
	raw := buildTreehashZip(t, baseTreehashEntries())
	manifest, _, err := InspectPackageArchive(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	zipHash := treeHashOfZip(t, raw)

	dest := filepath.Join(t.TempDir(), "artifact")
	if _, err := ExtractPackageArchive(ctx, raw, dest, manifest); err != nil {
		t.Fatal(err)
	}
	dirHash, err := TreeHashFromDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	if zipHash != dirHash {
		t.Fatalf("zip tree hash %s != extracted tree hash %s", zipHash, dirHash)
	}

	// mtime is excluded: rewriting mtimes on disk (and in a rebuilt zip)
	// must not change the hash.
	later := time.Unix(1800000000, 0)
	if err := os.Chtimes(filepath.Join(dest, "payload", "bin", "tool"), later, later); err != nil {
		t.Fatal(err)
	}
	if again, err := TreeHashFromDir(dest); err != nil || again != dirHash {
		t.Fatalf("after mtime change: hash=%s err=%v, want unchanged %s", again, err, dirHash)
	}
	entries := baseTreehashEntries()
	for i := range entries {
		entries[i].mtime = later
	}
	if rebuilt := treeHashOfZip(t, buildTreehashZip(t, entries)); rebuilt != zipHash {
		t.Fatalf("rebuilt zip with different mtimes: %s != %s", rebuilt, zipHash)
	}
}

func TestTreeHashSensitivity(t *testing.T) {
	base := treeHashOfZip(t, buildTreehashZip(t, baseTreehashEntries()))
	variants := map[string]func(entries []treehashZipEntry){
		"content differs": func(es []treehashZipEntry) { es[1].content = []byte("other\n") },
		"mode differs":    func(es []treehashZipEntry) { es[1].mode = 0o600 },
		"symlink differs": func(es []treehashZipEntry) { es[2].content = []byte("other") },
		"maintainer differs": func(es []treehashZipEntry) {
			es[3].content = []byte("#!/bin/sh\necho changed\n")
		},
	}
	for name, mutate := range variants {
		entries := baseTreehashEntries()
		mutate(entries)
		if got := treeHashOfZip(t, buildTreehashZip(t, entries)); got == base {
			t.Errorf("%s: tree hash unchanged (%s), want different", name, got)
		}
	}
	// Identical reconstruction keeps the hash.
	if got := treeHashOfZip(t, buildTreehashZip(t, baseTreehashEntries())); got != base {
		t.Errorf("identical entries: %s != %s", got, base)
	}
}

func TestVerifyStoredPackageDualReadIdentity(t *testing.T) {
	ctx := context.Background()
	raw := buildTreehashZip(t, baseTreehashEntries())
	manifest, files, err := InspectPackageArchive(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	modes, err := PackageFileModes(raw, manifest)
	if err != nil {
		t.Fatal(err)
	}
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	treeHash := treeHashOfZip(t, raw)
	sourceHash := strings.Repeat("ab", 32)

	writeArtifact := func(dir string) string {
		dest := filepath.Join(paths.Store, dir)
		if _, err := ExtractPackageArchive(ctx, raw, dest, manifest); err != nil {
			t.Fatal(err)
		}
		return dest
	}
	record := func(dir, hash, tree string) domain.InstalledPackage {
		return domain.InstalledPackage{
			Name: manifest.Name, Version: manifest.Version,
			Hash: hash, TreeHash: tree, Dir: dir, Source: "main",
			Files: files, Entrypoints: manifest.Entrypoints,
			MaintainerScripts: manifest.MaintainerScripts, Modes: modes,
		}
	}

	// Legacy-shaped record: Dir derives from the source hash.
	legacyDir := PackageDirectory(sourceHash, manifest.Name, manifest.Version)
	writeArtifact(legacyDir)
	if err := VerifyStoredPackage(paths, record(legacyDir, sourceHash, "")); err != nil {
		t.Fatalf("legacy Dir record must verify: %v", err)
	}

	// Content-addressed record: Dir derives from the tree hash while
	// Hash keeps source provenance.
	treeDir := PackageDirectory(treeHash, manifest.Name, manifest.Version)
	dest := writeArtifact(treeDir)
	if err := VerifyStoredPackage(paths, record(treeDir, sourceHash, treeHash)); err != nil {
		t.Fatalf("tree-hash Dir record must verify: %v", err)
	}

	// Tampered payload must fail the tree-hash identity (and checksums).
	if err := os.WriteFile(filepath.Join(dest, "payload", "lib", "data.txt"), []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStoredPackage(paths, record(treeDir, sourceHash, treeHash)); err == nil {
		t.Fatal("tampered payload verified against tree-hash Dir, want failure")
	}

	// A tree-hash Dir with a wrong TreeHash field is an identity mismatch.
	if err := os.WriteFile(filepath.Join(dest, "payload", "lib", "data.txt"), []byte("data\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStoredPackage(paths, record(treeDir, sourceHash, strings.Repeat("cd", 32))); err == nil {
		t.Fatal("record with mismatched TreeHash verified, want failure")
	}
}
