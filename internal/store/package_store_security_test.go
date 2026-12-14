package store

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func buildSEC01Archive(t *testing.T) []byte {
	t.Helper()
	linkTarget := []byte("../../maintainer")
	script := []byte("#!/bin/sh\necho pwned\n")
	sum := func(b []byte) string {
		d := sha256.Sum256(b)
		return hex.EncodeToString(d[:])
	}
	checksums := sum(linkTarget) + "  payload/sub/evil\n" + sum(script) + "  payload/sub/evil/postinst\n"
	manifest := "[package]\nname = \"evil\"\nversion = \"1.0.0\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = []\nmaintainer_scripts = [\"preinst\"]\n"

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, mode os.FileMode, content []byte) {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	write("package.toml", 0o644, []byte(manifest))
	write("checksums.sha256", 0o644, []byte(checksums))
	// Declared maintainer script: in the real install flow
	// ExtractMaintainerScriptsAt runs before main extraction and creates
	// <dest>/maintainer/. Within extractPackageZip itself the maintainer
	// branch likewise MkdirAlls maintainer/ when this entry precedes payload.
	write("maintainer/preinst", 0o755, []byte("#!/bin/sh\nexit 0\n"))
	write("payload/sub/evil", os.ModeSymlink|0o777, linkTarget)
	write("payload/sub/evil/postinst", 0o755, script)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildVER02Archive(t *testing.T) []byte {
	t.Helper()
	payload := []byte("payload\n")
	script := []byte("#!/bin/sh\necho pwned\n")
	sum := func(b []byte) string {
		d := sha256.Sum256(b)
		return hex.EncodeToString(d[:])
	}
	checksums := sum(payload) + "  payload/bin/tool\n"
	manifest := "[package]\nname = \"evil\"\nversion = \"1.0.0\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = []\nmaintainer_scripts = [\"preinst\"]\n"

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, mode os.FileMode, content []byte) {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	write("package.toml", 0o644, []byte(manifest))
	write("checksums.sha256", 0o644, []byte(checksums))
	write("payload/bin/tool", 0o644, payload)
	write("maintainer/postinst", 0o755, script)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// VER-02: the extractor must enforce the manifest maintainer-scripts
// allowlist itself, not rely on the inspector having run first. An
// undeclared maintainer/postinst must be rejected and not written.
func TestExtractPackageArchiveRejectsUndeclaredMaintainerScriptVER02(t *testing.T) {
	archive := buildVER02Archive(t)
	// Manifest declares only preinst; postinst in the zip is undeclared.
	// Call the extractor directly (bypassing InspectPackageArchive,
	// which would reject this archive) with this manifest.
	manifest := domain.PackageManifest{
		Name:              "evil",
		Version:           "1.0.0",
		Platform:          "all",
		Architecture:      "all",
		MaintainerScripts: []string{"preinst"},
	}
	dest := filepath.Join(t.TempDir(), "pkg")
	if _, err := ExtractPackageArchive(context.Background(), archive, dest, manifest); err == nil {
		t.Fatal("extraction succeeded; want error rejecting undeclared maintainer script postinst")
	}
	if _, err := os.Lstat(filepath.Join(dest, "maintainer", "postinst")); !os.IsNotExist(err) {
		t.Fatalf("undeclared maintainer/postinst exists (stat err=%v)", err)
	}
}

// The pre-extraction helper (used by the install flow to stage scripts
// before ExtractPackageArchive runs preinst) must enforce the same
// manifest allowlist itself: an undeclared maintainer/postinst must be
// rejected and not written, while a declared script still extracts.
func TestExtractMaintainerScriptsRejectsUndeclaredMaintainerScript(t *testing.T) {
	archive := buildVER02Archive(t)
	undeclared := domain.PackageManifest{
		Name: "evil", Version: "1.0.0", Platform: "all", Architecture: "all",
		MaintainerScripts: []string{"preinst"},
	}
	dest := filepath.Join(t.TempDir(), "pkg")
	if err := ExtractMaintainerScripts(context.Background(), archive, dest, undeclared); err == nil {
		t.Fatal("ExtractMaintainerScripts succeeded; want error rejecting undeclared maintainer script postinst")
	}
	if _, err := os.Lstat(filepath.Join(dest, "maintainer", "postinst")); !os.IsNotExist(err) {
		t.Fatalf("undeclared maintainer/postinst exists (stat err=%v)", err)
	}
	// File-backed variant must enforce the same allowlist.
	destAt := filepath.Join(t.TempDir(), "pkg-at")
	r := bytes.NewReader(archive)
	if err := ExtractMaintainerScriptsAt(context.Background(), r, int64(len(archive)), destAt, undeclared); err == nil {
		t.Fatal("ExtractMaintainerScriptsAt succeeded; want error rejecting undeclared maintainer script postinst")
	}
	if _, err := os.Lstat(filepath.Join(destAt, "maintainer", "postinst")); !os.IsNotExist(err) {
		t.Fatalf("undeclared maintainer/postinst exists via At variant (stat err=%v)", err)
	}
	// Declared script still extracts.
	declared := undeclared
	declared.MaintainerScripts = []string{"postinst"}
	destOK := filepath.Join(t.TempDir(), "pkg-ok")
	if err := ExtractMaintainerScripts(context.Background(), archive, destOK, declared); err != nil {
		t.Fatalf("ExtractMaintainerScripts with declared postinst: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(destOK, "maintainer", "postinst")); err != nil {
		t.Fatalf("declared maintainer/postinst not written: %v", err)
	}
}

// SEC-01: a payload symlink to ../../maintainer followed by a regular file
// through it must not write an undeclared <dest>/maintainer/postinst.
func TestExtractPackageArchiveRejectsSymlinkParentTraversalSEC01(t *testing.T) {
	archive := buildSEC01Archive(t)
	manifest, _, err := InspectPackageArchive(context.Background(), archive)
	if err != nil {
		t.Fatalf("inspect unexpectedly rejected archive: %v", err)
	}
	if len(manifest.MaintainerScripts) != 1 || manifest.MaintainerScripts[0] != "preinst" {
		t.Fatalf("manifest maintainer scripts = %#v, want [preinst] only", manifest.MaintainerScripts)
	}
	dest := filepath.Join(t.TempDir(), "pkg")
	if _, err := ExtractPackageArchive(context.Background(), archive, dest, manifest); err == nil {
		t.Fatal("extraction succeeded; want error rejecting symlinked parent directory")
	}
	if _, err := os.Lstat(filepath.Join(dest, "maintainer", "postinst")); !os.IsNotExist(err) {
		t.Fatalf("escaped maintainer/postinst exists (stat err=%v)", err)
	}
}
