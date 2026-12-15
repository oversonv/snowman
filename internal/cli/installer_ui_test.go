package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// The unified installer UI mirrors install.sh/main.py: without a TTY
// (or with NO_COLOR) it prints finished labels plain; with color it
// emits the truecolor paint + braille spinner / shimmer animations.

func testUI(color bool) (*installerUI, *bytes.Buffer) {
	var buf bytes.Buffer
	ui := newInstallerUI(&buf)
	ui.color = color
	ui.pause = time.Millisecond
	return ui, &buf
}

func TestInstallerUINonColorSpinnerAndShimmer(t *testing.T) {
	ui, buf := testUI(false)
	ran := false
	if err := ui.Spinner("Downloading Snowman", "Downloaded", func() error { ran = true; return nil }); err != nil {
		t.Fatalf("spinner: %v", err)
	}
	if !ran {
		t.Fatal("spinner work did not run")
	}
	if err := ui.Shimmer("Installing ", "Snowman", func() error { return nil }); err != nil {
		t.Fatalf("shimmer: %v", err)
	}
	ui.PrintVersionLine("1.4.0")
	ui.PrintReady()
	out := buf.String()
	for _, want := range []string{"Downloaded\n", "Installing Snowman\n", "Version: 1.4.0\n", "Snowman is ready — run snowman --help\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\033[") {
		t.Fatalf("non-color output contains escape sequences:\n%s", out)
	}
}

func TestInstallerUINonColorSpinnerErrorPropagates(t *testing.T) {
	ui, buf := testUI(false)
	err := ui.Spinner("Checking your linux", "Catalogs Snowman are built", func() error { return errors.New("boom") })
	if err == nil || err.Error() != "boom" {
		t.Fatalf("spinner error = %v, want boom", err)
	}
	if !strings.Contains(buf.String(), "✗ Checking your linux\n") {
		t.Fatalf("error label not printed on error path:\n%s", buf.String())
	}
	if strings.Contains(buf.String(), "\033[") {
		t.Fatalf("plain error output contains escapes:\n%s", buf.String())
	}
	if strings.Contains(buf.String(), "Catalogs Snowman are built") {
		t.Fatalf("success text printed on error path:\n%s", buf.String())
	}
}

func TestInstallerUINonColorShimmerError(t *testing.T) {
	ui, buf := testUI(false)
	err := ui.Shimmer("Installing ", "Snowman", func() error { return errors.New("boom") })
	if err == nil || err.Error() != "boom" {
		t.Fatalf("shimmer error = %v, want boom", err)
	}
	if buf.String() != "✗ Installing Snowman\n" {
		t.Fatalf("plain shimmer error = %q, want exact ✗ line", buf.String())
	}
	if strings.Contains(buf.String(), "\033[") {
		t.Fatalf("plain shimmer error contains escapes:\n%s", buf.String())
	}
}

// lastFinishLine returns the text after the last \r\033[K draw/finish.
func lastFinishLine(out string) string {
	idx := strings.LastIndex(out, "\r\033[K")
	if idx < 0 {
		return out
	}
	return out[idx+len("\r\033[K"):]
}

func TestInstallerUIColorSpinnerError(t *testing.T) {
	ui, buf := testUI(true)
	err := ui.Spinner("Checking your linux", "Catalogs Snowman are built", func() error { return errors.New("boom") })
	if err == nil {
		t.Fatal("want error")
	}
	out := buf.String()
	last := lastFinishLine(out)
	if !strings.Contains(last, "38;2;154;165;177m✗ ") {
		t.Fatalf("finish line missing gray ✗ marker: %q", last)
	}
	if !strings.Contains(last, "38;2;255;255;255mChecking your linux") {
		t.Fatalf("finish line missing white label: %q", last)
	}
	if strings.Contains(last, "Catalogs Snowman are built") {
		t.Fatalf("success text on error finish: %q", last)
	}
	if n := strings.Count(out, "\r\033[K"); n >= 20 {
		t.Fatalf("error path drew %d frames, want < 20 (floor skipped)", n)
	}
}

func TestInstallerUIColorShimmerError(t *testing.T) {
	ui, buf := testUI(true)
	err := ui.Shimmer("Installing ", "Snowman", func() error { return errors.New("boom") })
	if err == nil {
		t.Fatal("want error")
	}
	out := buf.String()
	last := lastFinishLine(out)
	if !strings.Contains(last, "38;2;154;165;177m✗ ") {
		t.Fatalf("finish missing gray ✗: %q", last)
	}
	if !strings.Contains(last, "38;2;255;255;255mInstalling ") {
		t.Fatalf("finish missing white label: %q", last)
	}
	if !strings.Contains(last, "38;2;154;165;177mSnowman") {
		t.Fatalf("finish missing gray word: %q", last)
	}
	if strings.Contains(last, "38;2;138;178;204mSnowman") {
		t.Fatalf("blue success word on error finish: %q", last)
	}
}

func TestInstallerUIColorPaintSpinnerShimmer(t *testing.T) {
	ui, buf := testUI(true)
	if got := ui.paint("Version:", uiBlue); !strings.Contains(got, "\033[38;2;138;178;204mVersion:\033[0m") {
		t.Fatalf("blue paint = %q", got)
	}
	ui.Begin()
	if err := ui.Spinner("Downloading Snowman", "", func() error { return nil }); err != nil {
		t.Fatalf("spinner: %v", err)
	}
	if err := ui.Shimmer("Installing ", "Snowman", func() error { return nil }); err != nil {
		t.Fatalf("shimmer: %v", err)
	}
	ui.End()
	out := buf.String()
	if !strings.Contains(out, "\033[?25l") || !strings.Contains(out, "\033[?25h") {
		t.Fatalf("cursor hide/show missing:\n%q", out)
	}
	if n := strings.Count(out, "\r\033[K"); n < 20 {
		t.Fatalf("spinner drew %d frames, want >= 20 (two-cycle floor)", n)
	}
	if !strings.Contains(out, "⠋") {
		t.Fatalf("braille frame missing:\n%q", out)
	}
	if !strings.Contains(out, "38;2;255;255;255mInstalling ") {
		t.Fatalf("shimmer final line missing:\n%q", out)
	}
}
