// Package spkg converts SPKG/2 archives (zstd-compressed tar) into the
// internal zip layout shared with the deb converter. Decompression is
// streamed through the external zstd binary (zero-dependency policy):
// the compressed input, the decompressed tar, and every entry are
// streamed, never buffered whole. Maintainer scripts are converted as
// plain members only -- they are extracted/recorded by callers and
// NEVER executed here (INT-01).
package spkg

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
)

// MaxDecompressedSize caps the total decompressed tar size (512 MiB).
// It is a var (not a const) so tests can lower it.
var MaxDecompressedSize = int64(512 << 20)

// MaxFormatVersionSize caps the root format-version member.
var maxFormatVersionSize = int64(1 << 20)

var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// IsSpkgHeader reports whether b starts with the zstd frame magic.
func IsSpkgHeader(b []byte) bool {
	return len(b) >= 4 && bytes.Equal(b[:4], zstdMagic)
}

// countingLimitedReader fails once more than limit bytes pass through.
type countingLimitedReader struct {
	r     io.Reader
	n     int64
	limit int64
}

func (c *countingLimitedReader) Read(p []byte) (int, error) {
	if c.n > c.limit {
		return 0, fmt.Errorf("snowpkg decompressed size exceeds the %d MiB limit", c.limit>>20)
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.limit {
		return n, fmt.Errorf("snowpkg decompressed size exceeds the %d MiB limit", c.limit>>20)
	}
	return n, err
}

// ToZipToWriter streams src (a .spkg: zstd-compressed tar) through the
// external zstd binary and writes the internal zip layout to dst. The
// root format-version member (content "SPKG/2") is validated and
// stripped. On error dst may hold a partial zip and must be discarded
// by the caller.
func ToZipToWriter(ctx context.Context, src io.Reader, dst io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	tool, err := exec.LookPath("zstd")
	if err != nil {
		return fmt.Errorf("zstd is required to read .spkg archives: %w", err)
	}
	cmd := exec.CommandContext(ctx, tool, "-d", "-c", "--")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("snowpkg decompression failed: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("snowpkg decompression failed: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("snowpkg decompression failed: %w", err)
	}
	copyDone := make(chan error, 1)
	go func() {
		_, copyErrVal := io.Copy(stdin, src)
		_ = stdin.Close()
		copyDone <- copyErrVal
	}()

	limited := &countingLimitedReader{r: stdout, limit: MaxDecompressedSize}
	tr := tar.NewReader(limited)
	zw := zip.NewWriter(dst)
	seenFormatVersion := false
	var convErr error
loop:
	for {
		header, herr := tr.Next()
		if herr == io.EOF {
			break
		}
		if herr != nil {
			convErr = fmt.Errorf("invalid snowpkg tar archive: %w", herr)
			break
		}
		name, cleanErr := cleanEntryName(header.Name)
		if cleanErr != nil {
			convErr = cleanErr
			break
		}
		if name == "" {
			continue // root "." entry
		}
		switch header.Typeflag {
		case tar.TypeDir:
			zh := &zip.FileHeader{Name: strings.TrimSuffix(name, "/") + "/", Method: zip.Store}
			zh.SetMode(os.ModeDir | os.FileMode(header.FileInfo().Mode().Perm()&0o777))
			if _, werr := zw.CreateHeader(zh); werr != nil {
				convErr = werr
				break loop
			}
		case tar.TypeSymlink:
			zh := &zip.FileHeader{Name: name, Method: zip.Deflate}
			zh.SetMode(os.ModeSymlink | 0o777)
			w, werr := zw.CreateHeader(zh)
			if werr != nil {
				convErr = werr
				break loop
			}
			if _, werr := w.Write([]byte(header.Linkname)); werr != nil {
				convErr = werr
				break loop
			}
		//lint:ignore SA1019 pre-POSIX tar entries use TypeRegA ('\0'); real spkg archives must keep being accepted
		case tar.TypeReg, tar.TypeRegA:
			if name == "format-version" {
				if seenFormatVersion {
					convErr = fmt.Errorf("duplicate snowpkg format-version member")
					break loop
				}
				seenFormatVersion = true
				content, rerr := io.ReadAll(io.LimitReader(tr, maxFormatVersionSize+1))
				if rerr != nil {
					convErr = fmt.Errorf("invalid snowpkg tar archive: %w", rerr)
					break loop
				}
				if int64(len(content)) > maxFormatVersionSize {
					convErr = fmt.Errorf("snowpkg format-version member exceeds size limit")
					break loop
				}
				if strings.TrimSpace(string(content)) != "SPKG/2" {
					convErr = fmt.Errorf("unsupported snowpkg format version %q", strings.TrimSpace(string(content)))
					break loop
				}
				continue
			}
			zh := &zip.FileHeader{Name: name, Method: zip.Deflate}
			zh.SetMode(os.FileMode(header.FileInfo().Mode().Perm() & 0o777 &^ 0o002))
			w, werr := zw.CreateHeader(zh)
			if werr != nil {
				convErr = werr
				break loop
			}
			if _, werr := io.Copy(w, tr); werr != nil {
				convErr = fmt.Errorf("invalid snowpkg tar archive: %w", werr)
				break loop
			}
		default:
			convErr = fmt.Errorf("unsupported snowpkg entry type for %q", name)
			break loop
		}
	}
	if convErr == nil && !seenFormatVersion {
		convErr = fmt.Errorf("snowpkg archive is missing the format-version member")
	}
	// Drain stdout so zstd can exit; a still-running producer after a
	// conversion error is killed via context cancellation of any
	// remaining copy by waiting for cmd with stdin closed.
	if convErr != nil {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
	<-copyDone
	waitErr := cmd.Wait()
	if convErr == nil {
		if waitErr != nil {
			convErr = fmt.Errorf("snowpkg decompression failed: %w", waitErr)
		} else if err := zw.Close(); err != nil {
			convErr = err
		}
	}
	return convErr
}

func cleanEntryName(raw string) (string, error) {
	if path.IsAbs(raw) || strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("unsafe snowpkg path %q", raw)
	}
	cleaned := path.Clean(strings.TrimPrefix(raw, "./"))
	if cleaned == "." || cleaned == "" {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("unsafe snowpkg path %q", raw)
	}
	return cleaned, nil
}
