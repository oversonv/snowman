package deb

import (
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

func decompressStream(ctx context.Context, raw []byte, memberName string) (io.ReadCloser, error) {
	switch {
	case strings.HasSuffix(memberName, ".gz"):
		return gzip.NewReader(bytes.NewReader(raw))
	case strings.HasSuffix(memberName, ".bz2"):
		return io.NopCloser(bzip2.NewReader(bytes.NewReader(raw))), nil
	case strings.HasSuffix(memberName, ".xz"):
		return startExternalDecompressStream(ctx, raw, "xz")
	case strings.HasSuffix(memberName, ".zst"):
		return startExternalDecompressStream(ctx, raw, "zstd")
	default:
		return io.NopCloser(bytes.NewReader(raw)), nil
	}
}

// externalStreamTimeout bounds one streaming decompression of a
// data.tar member (xz/zstd subprocess). It is a hang-catcher, not a
// throughput limit, mirroring the bounded path's 2-minute timeout in
// runLimitedExternalDecompress — but sized for the data tar: the
// decompressed spool is capped at maxDecompressedDataTarSize
// (~1032 MiB), so 2 minutes could false-timeout a legitimate maximal
// payload on a slow device, while 10 minutes still fails any stream
// sustaining under ~1.7 MiB/s (1032 MiB / 600s) — far below measured
// xz decompression (~200 MiB/s) and any plausible xz+hash+write
// pipeline floor. A hung subprocess (corrupt stream spinning xz, a
// stall) is killed by CommandContext at the bound instead of blocking
// conversion (and the paths lock) until the user cancels. The
// caller's ctx is still honored: an earlier parent deadline wins.
// Tests override this var; production keeps 10 minutes.
var externalStreamTimeout = 10 * time.Minute

type xzStream struct {
	reader   io.Reader
	cmd      *exec.Cmd
	ctx      context.Context
	cancel   context.CancelFunc
	toolName string
	timeout  time.Duration
}

func (s *xzStream) Read(p []byte) (int, error) {
	n, err := s.reader.Read(p)
	if err != nil && errors.Is(s.ctx.Err(), context.DeadlineExceeded) {
		return n, fmt.Errorf("%s decompression timed out after %s: %w", s.toolName, s.timeout, context.DeadlineExceeded)
	}
	return n, err
}
func (s *xzStream) Close() error {
	s.cancel()
	err := s.cmd.Wait()
	if err != nil && errors.Is(s.ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s decompression timed out after %s: %w", s.toolName, s.timeout, context.DeadlineExceeded)
	}
	return err
}

// startExternalDecompressStream starts "<tool> -dc" streaming decompression
// of raw (xz or zstd), mirroring the original xz streaming path.
func startExternalDecompressStream(ctx context.Context, raw []byte, toolName string) (io.ReadCloser, error) {
	tool, err := exec.LookPath(toolName)
	if err != nil {
		return nil, fmt.Errorf("%s is required to read %s-compressed Debian archives", toolName, toolName)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pipeCtx, cancel := context.WithTimeout(ctx, externalStreamTimeout)
	cmd := exec.CommandContext(pipeCtx, tool, "-dc", "--")
	cmd.Stdin = bytes.NewReader(raw)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%s decompression failed: %w", toolName, err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("%s decompression failed: %w", toolName, err)
	}
	return &xzStream{reader: stdout, cmd: cmd, ctx: pipeCtx, cancel: cancel, toolName: toolName, timeout: externalStreamTimeout}, nil
}

// DecompressDebTar decompresses a control.tar.* or data.tar.* member.
func DecompressDebTar(ctx context.Context, raw []byte, memberName string, limit int64) ([]byte, error) {
	var reader io.Reader
	switch {
	case strings.HasSuffix(memberName, ".tar"):
		if int64(len(raw)) > limit {
			return nil, fmt.Errorf("uncompressed tar exceeds size limit")
		}
		return raw, nil
	case strings.HasSuffix(memberName, ".tar.gz") || strings.HasSuffix(memberName, ".tgz"):
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		reader = gz
	case strings.HasSuffix(memberName, ".tar.bz2"):
		reader = bzip2.NewReader(bytes.NewReader(raw))
	case strings.HasSuffix(memberName, ".tar.xz") || strings.HasSuffix(memberName, ".tar.lzma"):
		return RunXZDecompress(ctx, raw, limit)
	case strings.HasSuffix(memberName, ".tar.zst"):
		return RunZstdDecompress(ctx, raw, limit)
	default:
		return nil, fmt.Errorf("unsupported Debian tar compression: %s", memberName)
	}
	result, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(result)) > limit {
		return nil, fmt.Errorf("decompressed tar exceeds size limit")
	}
	return result, nil
}

var errDecompressedOutputLimit = errors.New("decompressed output exceeds size limit")

type limitedOutput struct {
	buffer bytes.Buffer
	limit  int64
}

func (w *limitedOutput) Write(data []byte) (int, error) {
	if int64(w.buffer.Len())+int64(len(data)) > w.limit {
		return 0, errDecompressedOutputLimit
	}
	return w.buffer.Write(data)
}

// RunXZDecompress decompresses raw xz/lzma data with a strict output byte limit.
func RunXZDecompress(parent context.Context, raw []byte, limit int64) ([]byte, error) {
	return runLimitedExternalDecompress(parent, raw, limit, "xz")
}

// RunZstdDecompress decompresses raw zstd data with a strict output byte limit.
func RunZstdDecompress(parent context.Context, raw []byte, limit int64) ([]byte, error) {
	return runLimitedExternalDecompress(parent, raw, limit, "zstd")
}

func runLimitedExternalDecompress(parent context.Context, raw []byte, limit int64, toolName string) ([]byte, error) {
	if parent == nil {
		parent = context.Background()
	}
	if limit <= 0 {
		return nil, fmt.Errorf("invalid decompressed output limit")
	}
	tool, err := exec.LookPath(toolName)
	if err != nil {
		return nil, fmt.Errorf("%s is required to read %s-compressed Debian archives", toolName, toolName)
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, "-dc", "--")
	cmd.Stdin = bytes.NewReader(raw)
	output := &limitedOutput{limit: limit}
	var stderr limitedOutput
	stderr.limit = 64 << 10
	cmd.Stdout = output
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, errDecompressedOutputLimit) {
			return nil, errDecompressedOutputLimit
		}
		if stderr.buffer.Len() > 0 {
			return nil, fmt.Errorf("%s decompression failed: %w: %s", toolName, err, strings.TrimSpace(stderr.buffer.String()))
		}
		return nil, fmt.Errorf("%s decompression failed: %w", toolName, err)
	}
	return output.buffer.Bytes(), nil
}
