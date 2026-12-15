package deb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeHangToolShim installs a fake <tool> executable that never
// produces output and never exits on its own (it sleeps). Returns the
// shim directory. The sleep binary is referenced by absolute path
// because the test narrows PATH to the shim directory only.
func writeHangToolShim(t *testing.T, toolName string) string {
	t.Helper()
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("no sleep binary for hang shim: %v", err)
	}
	dir := t.TempDir()
	shim := "#!/bin/sh\nexec " + sleepPath + " 120\n"
	if err := os.WriteFile(filepath.Join(dir, toolName), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func withShortStreamTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := externalStreamTimeout
	externalStreamTimeout = d
	t.Cleanup(func() { externalStreamTimeout = old })
}

// INT-10: a hung xz/zstd subprocess on the streaming data.tar path
// must be killed at the bound and surface context.DeadlineExceeded,
// instead of blocking conversion forever on a background ctx.
func TestStreamingDecompressTimeout(t *testing.T) {
	for _, tc := range []struct{ tool, member string }{
		{"xz", "data.tar.xz"},
		{"zstd", "data.tar.zst"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			withShortStreamTimeout(t, 300*time.Millisecond)
			t.Setenv("PATH", writeHangToolShim(t, tc.tool))

			stream, err := decompressStream(context.Background(), []byte("fake-data"), tc.member)
			if err != nil {
				t.Fatalf("decompressStream: %v", err)
			}
			defer stream.Close()

			done := make(chan error, 1)
			go func() {
				_, err := io.ReadAll(stream)
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("read error = %v, want context.DeadlineExceeded chain", err)
				}
				if !strings.Contains(err.Error(), "timed out") {
					t.Fatalf("read error %q does not mention timeout", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("streaming decompress hung past its timeout (shim not killed)")
			}
		})
	}
}

// INT-10: the deadline must surface through a full conversion
// (collectMeta) as a DeadlineExceeded chain, not silently truncate
// the spool. Control tar is uncompressed so only the streaming
// data.tar.xz path sees the hanging shim.
func TestDebConversionStreamingXzTimeoutSurfaces(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skipf("xz not available to build fixture: %v", err)
	}
	control := "Package: sample\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	controlArchive := makeTarFixture(t, []debFixtureEntry{{Name: "./control", Data: []byte(control), Mode: 0o644}}, "")
	dataArchive := makeTarFixture(t, []debFixtureEntry{{Name: "./usr/bin/sample", Data: []byte("#!/bin/sh\nexit 0\n"), Mode: 0o755}}, "xz")

	var deb bytes.Buffer
	deb.WriteString("!<arch>\n")
	for _, member := range []struct {
		name string
		data []byte
	}{
		{"debian-binary", []byte("2.0\n")},
		{"control.tar", controlArchive},
		{"data.tar.xz", dataArchive},
	} {
		name := member.name + "/"
		header := fmt.Sprintf("%-16s%-12s%-6s%-6s%-8s%-10s%s", name, "0", "0", "0", "100644", fmt.Sprint(len(member.data)), "`\n")
		if len(header) != 60 {
			t.Fatalf("invalid ar fixture header length %d", len(header))
		}
		deb.WriteString(header)
		deb.Write(member.data)
		if len(member.data)%2 != 0 {
			deb.WriteByte('\n')
		}
	}

	withShortStreamTimeout(t, 300*time.Millisecond)
	t.Setenv("PATH", writeHangToolShim(t, "xz"))

	done := make(chan error, 1)
	go func() {
		done <- ToZipToWriter(context.Background(), deb.Bytes(), io.Discard)
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("conversion error = %v, want context.DeadlineExceeded chain", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("conversion hung past streaming timeout")
	}
}

// INT-10 (second sub-claim): with no xz/zstd on PATH, both the
// streaming and bounded paths fail with a clean named error.
func TestDecompressMissingToolCleanError(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	if _, err := decompressStream(context.Background(), []byte("x"), "data.tar.xz"); err == nil || !strings.Contains(err.Error(), "xz is required") {
		t.Fatalf("streaming xz missing-tool error = %v, want clean named error", err)
	}
	if _, err := decompressStream(context.Background(), []byte("x"), "data.tar.zst"); err == nil || !strings.Contains(err.Error(), "zstd is required") {
		t.Fatalf("streaming zstd missing-tool error = %v, want clean named error", err)
	}
	if _, err := RunXZDecompress(context.Background(), []byte("x"), 1<<20); err == nil || !strings.Contains(err.Error(), "xz is required") {
		t.Fatalf("bounded xz missing-tool error = %v, want clean named error", err)
	}
	if _, err := RunZstdDecompress(context.Background(), []byte("x"), 1<<20); err == nil || !strings.Contains(err.Error(), "zstd is required") {
		t.Fatalf("bounded zstd missing-tool error = %v, want clean named error", err)
	}
}
