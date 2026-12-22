package store

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

// PERF-04: InspectGeneratedPackageArchiveAt (for ZIPs generated in-process
// by the trusted SPKG converter) skips re-hashing regular payload files, while the
// full InspectPackageArchive must still reject a payload/checksum
// mismatch. Structural checks (checksum-record presence) are retained in
// both modes.
func TestInspectGeneratedSkipsPayloadRehashButFullInspectRejectsMismatch(t *testing.T) {
	build := func(t *testing.T, checksums string) []byte {
		t.Helper()
		manifest := "[package]\nname = \"tool\"\nversion = \"1.0.0\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [\"payload/bin/tool\"]\n"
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
		write("payload/bin/tool", 0o755, []byte("payload\n"))
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	ctx := context.Background()

	// Wrong digest for the regular payload file.
	wrong := build(t, strings.Repeat("0", 64)+"  payload/bin/tool\n")
	if _, _, err := InspectPackageArchive(ctx, wrong); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("full inspect of mismatched archive: err = %v, want checksum mismatch", err)
	}
	if _, _, err := InspectGeneratedPackageArchiveAt(ctx, bytes.NewReader(wrong), int64(len(wrong))); err != nil {
		t.Fatalf("generated inspect must skip payload re-hash, got: %v", err)
	}

	// Missing checksum record is structural and must still be rejected.
	missing := build(t, "")
	if _, _, err := InspectGeneratedPackageArchiveAt(ctx, bytes.NewReader(missing), int64(len(missing))); err == nil {
		t.Fatal("generated inspect with missing checksum record: expected error, got nil")
	}
}
