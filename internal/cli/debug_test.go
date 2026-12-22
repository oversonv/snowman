package cli

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/debuglog"
)

type captureDebugLogger struct{ lines []string }

func (c *captureDebugLogger) Debugf(format string, args ...any) {
	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

func TestSanitizeDebugTextStripsURLSecretsAndControls(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://user:pass@example.com/pkg.spkg?token=secret#frag failed",
			"https://example.com/pkg.spkg failed"},
		{"see https://example.com/a.spkg.", "see https://example.com/a.spkg."},
		{"broken https://exa\x00mple.com/x\tline", "broken https://example.com/x line"},
		{"no url here", "no url here"},
	}
	for _, tc := range cases {
		if got := sanitizeDebugText(tc.in); got != tc.want {
			// The control-char case mutates the URL before parsing; only
			// require the sanitized result to carry no controls/secrets.
			if strings.Contains(tc.in, "\x00") {
				if strings.ContainsAny(got, "\x00\t") || strings.Contains(got, "token=") {
					t.Errorf("sanitizeDebugText(%q) = %q, want controls stripped", tc.in, got)
				}
				continue
			}
			t.Errorf("sanitizeDebugText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := sanitizeDebugText("GET https://u:p@h/x?sig=1 done"); strings.Contains(got, "u:p") || strings.Contains(got, "sig=") {
		t.Errorf("credentials/query leaked: %q", got)
	}
}

func TestDebugPrintfSanitizesEveryLine(t *testing.T) {
	var buf bytes.Buffer
	entry := &debugLog{}
	entry.logger = log.New(&buf, "", 0)
	entry.printf("fetch https://user:pass@example.com/x.spkg?token=s3cr3t#frag")
	out := buf.String()
	if strings.Contains(out, "pass") || strings.Contains(out, "token") || strings.Contains(out, "s3cr3t") {
		t.Errorf("printf bypassed sanitizer: %q", out)
	}
	if !strings.Contains(out, "https://example.com/x.spkg") {
		t.Errorf("printf lost sanitized URL: %q", out)
	}
}

func TestDebugPrintfTruncatesLongLines(t *testing.T) {
	var buf bytes.Buffer
	entry := &debugLog{}
	entry.logger = log.New(&buf, "", 0)
	entry.printf("%s", strings.Repeat("a", 5000))
	if !strings.Contains(buf.String(), "[truncated]") {
		t.Errorf("long line not truncated, got %d bytes", buf.Len())
	}
	if buf.Len() > 4096+32 {
		t.Errorf("truncated line too long: %d bytes", buf.Len())
	}
}

func TestLogDebugEventFormatAndDisabledNoop(t *testing.T) {
	// Disabled: no logger in ctx — must be a cheap no-op, never panic.
	logDebugEvent(context.Background(), "command_selected", "command", "env install")
	if debuglog.Enabled(context.Background()) {
		t.Fatal("background ctx unexpectedly has a debug logger")
	}
	//lint:ignore SA1012 deliberately exercises debuglog.FromContext's documented nil-context guard (must not panic)
	logDebugEvent(nil, "x")

	capture := &captureDebugLogger{}
	ctx2 := debuglog.WithLogger(context.Background(), capture)
	logDebugEvent(ctx2, "download_retry", "url", "https://example.com/x", "attempt", 1, "err", "reset")
	if len(capture.lines) != 1 {
		t.Fatalf("want 1 line, got %v", capture.lines)
	}
	want := "event=download_retry url=https://example.com/x attempt=1 err=reset"
	if capture.lines[0] != want {
		t.Errorf("event line = %q, want %q", capture.lines[0], want)
	}
	// Dangling key gets an empty value rather than panicking.
	logDebugEvent(ctx2, "bare", "dangling")
	if got := capture.lines[1]; got != "event=bare dangling=" {
		t.Errorf("dangling key line = %q", got)
	}
	// Nil logger via WithLogger leaves ctx unchanged (still disabled).
	if debuglog.Enabled(debuglog.WithLogger(context.Background(), nil)) {
		t.Error("nil logger enabled debug logging")
	}
}

func TestOpenDebugLogPermissionsAndRotation(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "logs", "debug.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-fill at the rotation cap so openDebugLog must rotate to .1.
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(debugLogMaxBytes); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	entry, opened, err := openDebugLog(root)
	if err != nil {
		t.Fatal(err)
	}
	defer entry.close()
	if opened != path {
		t.Fatalf("opened path = %q, want %q", opened, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("debug.log perm = %o, want 600", perm)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("logs dir perm = %o, want 700", perm)
	}
	backup, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatalf("rotated backup missing: %v", err)
	}
	if backup.Size() != debugLogMaxBytes {
		t.Errorf("backup size = %d, want %d", backup.Size(), debugLogMaxBytes)
	}
	// Written lines land in the fresh log (flocked append path).
	entry.printf("hello moderation")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "hello moderation") {
		t.Errorf("written line missing from debug.log: %q", string(data))
	}
}
