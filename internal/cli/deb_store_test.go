package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	debarchive "github.com/oversonv/snowman/internal/archive/deb"
	"github.com/oversonv/snowman/internal/store"
)

func TestDebPackageWithMaintainerScriptsIsAcceptedAndReported(t *testing.T) {
	control := "Package: uv\nVersion: 0.1.0-1\nArchitecture: all\nDescription: test package\n"
	deb := makeDebFixtureWithControlEntries(t, control, []debFixtureEntry{
		{Name: "./postinst", Data: []byte("#!/bin/sh\nuv generate-shell-completion bash > /tmp/uv-completion\n"), Mode: 0o755},
	}, []debFixtureEntry{
		{Name: "./usr/bin/uv", Data: []byte("#!/bin/sh\necho uv\n"), Mode: 0o755},
	}, "")

	archive, err := debarchive.ToZip(context.Background(), deb)
	if err != nil {
		t.Fatalf("Debian package with postinst should be accepted: %v", err)
	}
	manifest, files, err := store.InspectPackageArchive(context.Background(), archive)
	if err != nil {
		t.Fatalf("converted package failed validation: %v", err)
	}
	if len(manifest.MaintainerScripts) != 1 || manifest.MaintainerScripts[0] != "postinst" {
		t.Fatalf("maintainer scripts = %#v, want [postinst]", manifest.MaintainerScripts)
	}
	if len(manifest.Entrypoints) != 1 || filepath.Base(manifest.Entrypoints[0]) != "uv" {
		t.Fatalf("package executable was not preserved: %#v", manifest.Entrypoints)
	}
	if containsStringValue(files, "payload/postinst") {
		t.Fatal("maintainer script must not be installed as package payload")
	}
}
func TestDebPackageWithNestedPostinstNameIsNotTreatedAsMaintainerScript(t *testing.T) {
	control := "Package: demo\nVersion: 1.0-1\nArchitecture: all\nDescription: test package\n"
	deb := makeDebFixtureWithControlEntries(t, control, []debFixtureEntry{
		{Name: "./docs/postinst", Data: []byte("documentation, not a script"), Mode: 0o644},
	}, []debFixtureEntry{
		{Name: "./usr/bin/demo", Data: []byte("#!/bin/sh\nexit 0\n"), Mode: 0o755},
	}, "")
	archive, err := debarchive.ToZip(context.Background(), deb)
	if err != nil {
		t.Fatalf("nested postinst-looking file should not be treated as a hook: %v", err)
	}
	manifest, _, err := store.InspectPackageArchive(context.Background(), archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.MaintainerScripts) != 0 {
		t.Fatalf("unexpected maintainer scripts: %#v", manifest.MaintainerScripts)
	}
}
func TestDebPackageConversionWithoutDpkgDeb(t *testing.T) {
	control := "Package: demo\nVersion: 2:1.0~rc1-2\nArchitecture: all\nDepends: bash (>= 5.2), coreutils | busybox, libc (<< 2.0) [!arm]\nDescription: test package\n"
	deb := makeDebFixture(t, control, []debFixtureEntry{
		{Name: "./data/data/com.termux/files/usr/bin", Type: tar.TypeDir, Mode: 0o755},
		{Name: "./data/data/com.termux/files/usr/bin/demo", Data: []byte("#!/data/data/com.termux/files/usr/bin/bash\necho demo\n"), Mode: 0o755},
		{Name: "./data/data/com.termux/files/usr/bin/demo-link", Linkname: "demo", Type: tar.TypeSymlink, Mode: 0o777},
		{Name: "./data/data/com.termux/files/usr/share/demo/data.txt", Data: []byte("payload")},
	}, "")
	t.Setenv("PATH", t.TempDir())
	archive, err := debarchive.ToZip(context.Background(), deb)
	if err != nil {
		t.Fatalf("native .deb parser failed without dpkg-deb: %v", err)
	}
	manifest, files, err := store.InspectPackageArchive(context.Background(), archive)
	if err != nil {
		t.Fatalf("converted archive failed validation: %v", err)
	}
	if manifest.Name != "demo" || manifest.Version != "2:1.0~rc1-2" || manifest.Architecture != "all" {
		t.Fatalf("unexpected manifest: %#v", manifest)
	}
	if got, want := strings.Join(manifest.Dependencies, ";"), "bash>=5.2;coreutils | busybox;libc<2.0"; got != want {
		t.Fatalf("dependency metadata = %q, want %q", got, want)
	}
	if len(manifest.Entrypoints) != 2 {
		t.Fatalf("expected two binary entrypoints, got %#v", manifest.Entrypoints)
	}
	if !containsStringValue(files, "payload/usr/share/demo/data.txt") {
		t.Fatalf("Termux prefix share path was not normalized: %#v", files)
	}
	zipReader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	foundSymlink := false
	for _, file := range zipReader.File {
		if file.Name == "payload/bin/demo-link" {
			foundSymlink = file.Mode()&os.ModeSymlink != 0
		}
	}
	if !foundSymlink {
		t.Fatal("relative Debian symlink was not preserved in the staging archive")
	}
	destination := filepath.Join(t.TempDir(), "store")
	if _, err := store.ExtractPackageArchive(context.Background(), archive, destination, manifest); err != nil {
		t.Fatalf("package extraction failed: %v", err)
	}
	linkTarget, err := os.Readlink(filepath.Join(destination, "payload", "bin", "demo-link"))
	if err != nil || linkTarget != "demo" {
		t.Fatalf("symlink extraction failed: target=%q err=%v", linkTarget, err)
	}
}
func TestDebParserMapsAbsoluteTermuxSymlinksToRelativeStorePaths(t *testing.T) {
	control := "Package: links\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	deb := makeDebFixture(t, control, []debFixtureEntry{
		{Name: "./data/data/com.termux/files/usr/bin/tool", Data: []byte("x"), Mode: 0o755},
		{Name: "./data/data/com.termux/files/usr/bin/tool-alias", Linkname: "/data/data/com.termux/files/usr/bin/tool", Type: tar.TypeSymlink},
	}, "")
	archive, err := debarchive.ToZip(context.Background(), deb)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, err := store.InspectPackageArchive(context.Background(), archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Entrypoints) != 2 {
		t.Fatalf("expected normalized symlink entrypoint, got %#v", manifest.Entrypoints)
	}
}
func TestDebianRelativeLibrarySymlinkRemainsInsidePayload(t *testing.T) {
	control := "Package: libdemo\nVersion: 1.0-1\nArchitecture: all\nDescription: link test\n"
	deb := makeDebFixture(t, control, []debFixtureEntry{
		{Name: "./usr/bin/demo", Data: []byte("#!/bin/sh\nexit 0\n"), Mode: 0o755},
		{Name: "./usr/lib/libdemo.so.1", Data: []byte("library")},
		{Name: "./usr/lib/libdemo.so", Linkname: "libdemo.so.1", Type: tar.TypeSymlink, Mode: 0o777},
		{Name: "./usr/bin/demo-lib", Linkname: "../lib/libdemo.so", Type: tar.TypeSymlink, Mode: 0o777},
	}, "")
	archive, err := debarchive.ToZip(context.Background(), deb)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, err := store.InspectPackageArchive(context.Background(), archive)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "store")
	if _, err := store.ExtractPackageArchive(context.Background(), archive, destination, manifest); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(destination, "payload", "bin", "demo-lib")
	linkTarget, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(linkPath), linkTarget))
	want := filepath.Join(destination, "payload", "usr", "lib", "libdemo.so")
	if resolved != want {
		t.Fatalf("relative library symlink resolves to %q, want %q", resolved, want)
	}
}
func TestDebParserPreservesEmptyDirectories(t *testing.T) {
	control := "Package: dirs\nVersion: 1.0-1\nArchitecture: all\nDescription: directory fixture\n"
	deb := makeDebFixture(t, control, []debFixtureEntry{
		{Name: "./usr/bin/dirs", Data: []byte("#!/bin/sh\nexit 0\n"), Mode: 0o755},
		{Name: "./usr/share/dirs/empty", Type: tar.TypeDir, Mode: 0o750},
	}, "")
	archive, err := debarchive.ToZip(context.Background(), deb)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, file := range reader.File {
		if file.Name == "payload/usr/share/dirs/empty/" && file.FileInfo().IsDir() {
			found = true
		}
	}
	if !found {
		t.Fatal("empty directory was dropped from the converted package archive")
	}
	manifest, _, err := store.InspectPackageArchive(context.Background(), archive)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "store")
	if _, err := store.ExtractPackageArchive(context.Background(), archive, destination, manifest); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(destination, "payload", "usr", "share", "dirs", "empty"))
	if err != nil || !info.IsDir() {
		t.Fatalf("empty directory was not restored into the store: info=%v err=%v", info, err)
	}
}
