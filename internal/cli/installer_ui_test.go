package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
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

// syncBuffer is a mutex-guarded buffer for tests where the UI goroutine
// writes while the test polls the output.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestInstallerUIEmptyWordShimmerReturnsPromptly(t *testing.T) {
	ui, _ := testUI(true)
	done := make(chan error, 1)
	go func() {
		done <- ui.Shimmer("Installing ", "", func() error { return nil })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("empty-word shimmer: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("empty-word shimmer did not return promptly (busy-spin regression)")
	}
}

// C-2: completion during a long sweep must be noticed within a pause or
// two, not after the whole sweep. Deterministic-ish: work is released
// only after several sweep frames are observed, then return must come
// well before the remaining ~47 runes x pause would elapse.
func TestInstallerUIShimmerNoticesCompletionMidSweep(t *testing.T) {
	buf := &syncBuffer{}
	ui := newInstallerUI(buf)
	ui.color = true
	ui.pause = 20 * time.Millisecond

	release := make(chan struct{})
	workDone := make(chan error, 1)
	go func() {
		workDone <- ui.Shimmer("Installing ", strings.Repeat("x", 50), func() error {
			<-release
			return nil
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(buf.String(), "\r\033[K") < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("sweep frames not observed; output=%q", buf.String())
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	close(release)
	select {
	case err := <-workDone:
		if err != nil {
			t.Fatalf("shimmer: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shimmer did not return after work completion")
	}
	// Remaining sweep would take ~47*20ms ≈ 940ms; notice within ~10
	// pauses is generous for scheduling yet proves mid-sweep polling.
	if elapsed := time.Since(start); elapsed > 10*ui.pause+200*time.Millisecond {
		t.Fatalf("completion noticed after %s, want within ~2 pauses (generous bound)", elapsed)
	}
	if !strings.Contains(buf.String(), "38;2;138;178;204m") {
		t.Fatalf("final blue word missing: %q", buf.String())
	}
}

// C-7: cancelling ctx while Spinner work is blocked must return
// ctx.Err() promptly instead of animating until work finishes.
func TestInstallerUISpinnerCtxCancel(t *testing.T) {
	for _, color := range []bool{true, false} {
		ui, _ := testUI(color)
		ctx, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		var once sync.Once
		release := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- ui.SpinnerCtx(ctx, "Working", "", func() error {
				once.Do(func() { close(started) })
				<-release
				return nil
			})
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatalf("color=%v: work never started", color)
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("color=%v: spinner err = %v, want context.Canceled", color, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("color=%v: SpinnerCtx did not return promptly after cancel", color)
		}
		close(release) // let the abandoned work goroutine finish
	}
}

// C-7: same cancellation contract for ShimmerCtx.
func TestInstallerUIShimmerCtxCancel(t *testing.T) {
	ui, _ := testUI(true)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	var once sync.Once
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- ui.ShimmerCtx(ctx, "Installing ", "Snowman", func() error {
			once.Do(func() { close(started) })
			<-release
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("work never started")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("shimmer err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ShimmerCtx did not return promptly after cancel")
	}
	close(release)
}
