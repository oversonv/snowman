package spkg

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

type spkgTestEntry struct {
	name     string
	body     []byte
	typeflag byte
	linkname string
	mode     int64
}

func buildSpkg(t *testing.T, entries []spkgTestEntry) []byte {
	t.Helper()
	zstdPath, err := exec.LookPath("zstd")
	if err != nil {
		t.Skip("zstd is unavailable; spkg fixture tests skipped")
	}
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: e.name, Mode: mode, Typeflag: e.typeflag, Linkname: e.linkname, Size: int64(len(e.body))}
		if e.typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		if hdr.Typeflag == tar.TypeDir || hdr.Typeflag == tar.TypeSymlink {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if hdr.Size > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(zstdPath, "-c", "-q")
	cmd.Stdin = bytes.NewReader(tarBuf.Bytes())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("zstd compress fixture: %v", err)
	}
	return out
}

func validEntries() []spkgTestEntry {
	return []spkgTestEntry{
		{name: "format-version", body: []byte("SPKG/2"), mode: 0o644},
		{name: "package.toml", body: []byte("[package]\nname = \"foo\"\nversion = \"1.0.0\"\n"), mode: 0o644},
		{name: "payload/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "payload/bin/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "payload/bin/foo", body: []byte("#!/bin/sh\nexit 0\n"), mode: 0o755},
		{name: "payload/bin/foo-link", typeflag: tar.TypeSymlink, linkname: "foo", mode: 0o777},
		{name: "maintainer/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "maintainer/postinst", body: []byte("#!/bin/sh\nexit 0\n"), mode: 0o755},
	}
}

func convert(t *testing.T, raw []byte) (map[string]*zip.File, error) {
	t.Helper()
	var buf bytes.Buffer
	if err := ToZipToWriter(context.Background(), bytes.NewReader(raw), &buf); err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("converted zip unreadable: %v", err)
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	return files, nil
}

func TestSpkgConversionPreservesMembersAndStripsFormatVersion(t *testing.T) {
	raw := buildSpkg(t, validEntries())
	if !IsSpkgHeader(raw) {
		t.Fatal("fixture lacks zstd magic")
	}
	files, err := convert(t, raw)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if _, ok := files["format-version"]; ok {
		t.Fatal("format-version member was not stripped")
	}
	for _, want := range []string{"package.toml", "payload/", "payload/bin/", "payload/bin/foo", "payload/bin/foo-link", "maintainer/", "maintainer/postinst"} {
		if _, ok := files[want]; !ok {
			t.Errorf("converted zip missing %q", want)
		}
	}
	link := files["payload/bin/foo-link"]
	if link == nil || link.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("foo-link is not a symlink entry: %v", link)
	}
	rc, err := link.Open()
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	if _, err := body.ReadFrom(rc); err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if body.String() != "foo" {
		t.Fatalf("symlink body = %q, want %q", body.String(), "foo")
	}
	if !files["payload/bin/foo"].FileInfo().Mode().IsRegular() {
		t.Error("payload/bin/foo is not a regular file entry")
	}
}

func TestSpkgRejectsInvalidArchives(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd is unavailable; spkg fixture tests skipped")
	}
	cases := []struct {
		name    string
		entries []spkgTestEntry
		want    string
	}{
		{"missing format-version", []spkgTestEntry{{name: "package.toml", body: []byte("x")}}, "missing the format-version"},
		{"wrong version", []spkgTestEntry{{name: "format-version", body: []byte("SPKG/1")}, {name: "package.toml", body: []byte("x")}}, "unsupported snowpkg format version"},
		{"duplicate format-version", []spkgTestEntry{{name: "format-version", body: []byte("SPKG/2")}, {name: "format-version", body: []byte("SPKG/2")}}, "duplicate snowpkg format-version"},
		{"traversal", append(validEntries(), spkgTestEntry{name: "../escape", body: []byte("x")}), "unsafe snowpkg path"},
		{"absolute", append(validEntries(), spkgTestEntry{name: "/abs/path", body: []byte("x")}), "unsafe snowpkg path"},
		{"hardlink", append(validEntries(), spkgTestEntry{name: "payload/bin/hard", typeflag: tar.TypeLink, linkname: "payload/bin/foo"}), "unsupported snowpkg entry type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			err := ToZipToWriter(context.Background(), bytes.NewReader(buildSpkg(t, tc.entries)), &buf)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("convert error = %v, want containing %q", err, tc.want)
			}
		})
	}
	// Non-zstd input: zstd must reject it.
	var buf bytes.Buffer
	if err := ToZipToWriter(context.Background(), strings.NewReader("this is not zstd data at all"), &buf); err == nil {
		t.Fatal("non-zstd input accepted")
	}
}

func TestSpkgDecompressedCap(t *testing.T) {
	raw := buildSpkg(t, validEntries())
	old := MaxDecompressedSize
	MaxDecompressedSize = 64
	t.Cleanup(func() { MaxDecompressedSize = old })
	var buf bytes.Buffer
	err := ToZipToWriter(context.Background(), bytes.NewReader(raw), &buf)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("over-cap conversion error = %v, want cap exceeded", err)
	}
}

func TestIsSpkgHeader(t *testing.T) {
	if !IsSpkgHeader([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00}) {
		t.Fatal("zstd magic not detected")
	}
	if IsSpkgHeader([]byte("!<arch>\n")) || IsSpkgHeader(nil) || IsSpkgHeader([]byte{0x28}) {
		t.Fatal("false positive on non-zstd header")
	}
}
