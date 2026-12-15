package store

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

// SEC-08: dangerous permission bits from an (externally supplied) zip must
// not survive to disk. Setuid/setgid/sticky arrive as separate os.FileMode
// bits in zip external attrs and are dropped by Perm(); other-write (0o002)
// is within Perm() and was previously preserved (0777-style files/dirs).
// Expected after fix: setuid/setgid/sticky stripped, other-write stripped,
// normal modes and entrypoint exec augmentation preserved.
func TestExtractPackageArchiveStripsDangerousModeBitsSEC08(t *testing.T) {
	manifestTOML := "[package]\nname = \"tool\"\nversion = \"1.0.0\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [\"payload/bin/tool\", \"payload/bin/entry\"]\n"
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, mode os.FileMode, content string) {
		t.Helper()
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	writeDir := func(name string, mode os.FileMode) {
		t.Helper()
		hdr := &zip.FileHeader{Name: name, Method: zip.Store}
		hdr.SetMode(mode)
		if _, err := zw.CreateHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}
	write("package.toml", 0o644, manifestTOML)
	write("checksums.sha256", 0o644, "")
	// Dir with setgid+sticky+0777, before its files so MkdirAll applies it.
	writeDir("payload/share/", os.ModeDir|os.ModeSetgid|os.ModeSticky|0o777)
	writeDir("payload/bin/", os.ModeDir|0o755)
	// Setuid+0777 regular file.
	write("payload/share/suid", os.ModeSetuid|0o777, "x")
	// Setgid+0666 regular file.
	write("payload/share/gid", os.ModeSetgid|0o666, "x")
	// Sticky+0644.
	write("payload/share/sticky", os.ModeSticky|0o644, "x")
	// Normal modes must be preserved.
	write("payload/share/normal-exec", 0o755, "x")
	write("payload/share/normal-file", 0o640, "x")
	// Entrypoints: 0777 -> 0775 (other-write stripped), exec kept.
	write("payload/bin/tool", 0o777, "x")
	// Entrypoint with no exec bits: augmentation |=0o111 must survive.
	write("payload/bin/entry", 0o600, "x")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	// PackageFileModes must agree with what extraction writes, otherwise
	// VerifyStoredPackage would reject the clamped on-disk modes.
	raw := buf.Bytes()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	manifest := domain.PackageManifest{
		Name: "tool", Version: "1.0.0", Platform: "all", Architecture: "all",
		Entrypoints: []string{"payload/bin/tool", "payload/bin/entry"},
	}
	recorded, err := PackageFileModesFromZip(zr, manifest)
	if err != nil {
		t.Fatal(err)
	}

	dest := t.TempDir()
	if _, err := ExtractPackageArchive(context.Background(), raw, dest, manifest); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path string
		want os.FileMode
	}{
		{"payload/share", 0o775},             // setgid/sticky/other-write stripped
		{"payload/share/suid", 0o775},        // setuid + other-write stripped
		{"payload/share/gid", 0o664},         // setgid + other-write stripped
		{"payload/share/sticky", 0o644},      // sticky stripped, mode unchanged
		{"payload/share/normal-exec", 0o755}, // preserved
		{"payload/share/normal-file", 0o640}, // preserved
		{"payload/bin/tool", 0o775},          // entrypoint: exec kept, other-write stripped
		{"payload/bin/entry", 0o711},         // entrypoint: 0o600|0o111, untouched
	}
	for _, tc := range cases {
		info, err := os.Stat(dest + "/" + tc.path)
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		got := info.Mode()
		if got.Perm() != tc.want {
			t.Errorf("%s: on-disk perm = %#o (full mode %#o), want %#o", tc.path, got.Perm(), got, tc.want)
		}
		if got&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			t.Errorf("%s: dangerous bits survived: %#o", tc.path, got)
		}
		if recordedMode, ok := recorded[tc.path]; ok && os.FileMode(recordedMode) != tc.want {
			t.Errorf("%s: PackageFileModes = %#o, want %#o (must match extraction)", tc.path, recordedMode, tc.want)
		}
	}
}
