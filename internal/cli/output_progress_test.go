package cli

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/oversonv/snowman/internal/app"
)

func TestProgressInstallLabel(t *testing.T) {
	if got := progressCompletionLabel("Install"); got != "Installation" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressRemoveLabel(t *testing.T) {
	if got := progressCompletionLabel("Remove"); got != "Removal" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressUpdateLabel(t *testing.T) {
	if got := progressCompletionLabel("Updates"); got != "Update" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressChannelLabel(t *testing.T) {
	if got := progressCompletionLabel("Checking channel"); got != "Channel Check" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressSuccessText(t *testing.T) {
	if got := progressCompletionText("Install", true); got != "Installation Complete" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressFailureText(t *testing.T) {
	if got := progressCompletionText("Install", false); got != "Installation Failed" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressLineShowsSpinnerBeforeAction(t *testing.T) {
	if got := progressLine("⠋", progressActiveLabel("Install")); got != "⠋ Installing" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressRemoveUsesRemovingLabel(t *testing.T) {
	if got := progressLine("⠋", progressActiveLabel("Remove")); got != "⠋ Removing" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressUpdatesUsesUpdatingLabel(t *testing.T) {
	if got := progressLine("⠋", progressActiveLabel("Updates")); got != "⠋ Updating" {
		t.Fatalf("got %q", got)
	}
}

func TestProgressSpinnerUsesWhiteAccent(t *testing.T) {
	if colorProgressWhite != "37" {
		t.Fatalf("unexpected spinner color: %q", colorProgressWhite)
	}
	// DESIGN-UNIFY: the legacy 256-color accent (38;5;75) and its
	// bold variant are removed; headings use the canonical truecolor
	// blue and values bright white.
	if colorUsageHeading != "38;2;138;178;204" {
		t.Fatalf("unexpected heading color: %q", colorUsageHeading)
	}
	if colorUsageBright != "97" {
		t.Fatalf("unexpected bright value color: %q", colorUsageBright)
	}
}

func TestProgressSpinnerMatchesBrailleFramesAndRates(t *testing.T) {
	want := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	if len(progressFrames) != len(want) {
		t.Fatalf("got %d frames, want %d", len(progressFrames), len(want))
	}
	for i := range want {
		if progressFrames[i] != want[i] {
			t.Fatalf("frame %d = %q, want %q", i, progressFrames[i], want[i])
		}
	}
	if progressTickInterval != 80*time.Millisecond {
		t.Fatalf("tick interval = %s, want 80ms (C-6)", progressTickInterval)
	}
	if spinnerFrameInterval != 80*time.Millisecond {
		t.Fatalf("spinner frame interval = %s, want 80ms", spinnerFrameInterval)
	}
}

func TestSnowFieldRendersFiveBrailleCells(t *testing.T) {
	snow := newSnowField()
	plain := snow.render(false)
	if len([]rune(plain)) != snowWidth {
		t.Fatalf("plain snow rune length = %d, want %d (%q)", len([]rune(plain)), snowWidth, plain)
	}
	for _, r := range plain {
		if r < 0x2800 || r > 0x28FF {
			t.Fatalf("unexpected non-braille rune %U in %q", r, plain)
		}
	}
	colored := snow.render(true)
	// DESIGN-UNIFY: truecolor gray ramp derived from uiGray, no
	// 256-color (38;5;) shades.
	if !strings.Contains(colored, "\033[38;2;") || strings.Contains(colored, "38;5;") || !strings.HasSuffix(colored, resetColor) {
		t.Fatalf("colored snow missing truecolor shades: %q", colored)
	}
}

func TestFormatDownloadLineResponsiveWidth(t *testing.T) {
	narrow := formatDownloadLine("httpx", 35*1024, 70*1024, 6, 50, true)
	if !strings.Contains(narrow, "35/ 70K") && !strings.Contains(narrow, "35/70K") {
		t.Fatalf("expected compact K tail on narrow terminal, got %q", narrow)
	}
	wide := formatDownloadLine("httpx", 35*1024, 70*1024, 6, 90, true)
	if !strings.Contains(wide, "KiB") || !strings.Contains(wide, "\033[37m") {
		t.Fatalf("expected KiB tail and white bar on wide terminal, got %q", wide)
	}
}

func TestFormatDownloadLineSingleSpaceBeforeSize(t *testing.T) {
	const tail = "9.6/11.7M"
	done := int64(96 * 1024 * 1024 / 10)
	total := int64(117 * 1024 * 1024 / 10)
	for _, colored := range []bool{false, true} {
		got := formatDownloadLine("uv", done, total, 2, 50, colored)
		if !strings.HasSuffix(got, " "+tail) || strings.Contains(got, "  "+tail) {
			t.Errorf("colored=%t: download size should follow the bar by one space, got %q", colored, got)
		}
	}
}

func TestFormatInstallBarUsesBlockCharacters(t *testing.T) {
	got := formatInstallBar("⠋", "Installing", 3, 6, true)
	if !strings.Contains(got, "━━━━━━━━━━") || !strings.Contains(got, "──────────") || !strings.Contains(got, "3/6") {
		t.Fatalf("unexpected install bar: %q", got)
	}
}

func TestProgressActionLineHasNoIndent(t *testing.T) {
	got := progressLine("⠋", progressActiveLabel("Install"))
	if strings.HasPrefix(got, " ") {
		t.Fatalf("got %q", got)
	}
}

func TestProgressCompletionHasNoSpinnerOrCheckmark(t *testing.T) {
	got := progressCompletionText("Install", true)
	if strings.ContainsAny(got, "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏✓✔") {
		t.Fatalf("got %q", got)
	}
}

func TestProgressFrameRedrawsOnOneTerminalLine(t *testing.T) {
	frame := progressFrameOutput("⠋ Resolving dependencies...")
	if !strings.HasPrefix(frame, "\r\033[2K") {
		t.Fatalf("frame does not return to and clear the current line: %q", frame)
	}
	if strings.ContainsRune(frame, '\n') || strings.Contains(frame, "\033[1A") {
		t.Fatalf("frame uses a line break or cursor-up movement: %q", frame)
	}
}

// countingWriter records each Write call separately so tests can assert
// exact frame-write counts (PERF-12) without any wall-clock timing.
type countingWriter struct {
	writes int
	bytes  int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.writes++
	w.bytes += len(p)
	return len(p), nil
}

func newProgressForTest(out *countingWriter) *operationProgress {
	return &operationProgress{
		label:     "Install",
		started:   time.Now(),
		snow:      newSnowField(),
		downloads: map[string]*downloadEntryState{},
		out:       out,
	}
}

// PERF-12 harness: N identical frames (the common ticker case between
// spinner/snow/download-byte changes) must produce exactly one terminal
// write; a changed frame produces exactly one more. Deterministic: frames
// are supplied directly, no ticker or sleep involved.
func TestProgressDrawCoalescesIdenticalFrames(t *testing.T) {
	w := &countingWriter{}
	p := newProgressForTest(w)
	lines := []string{"⠋ Snowflake Build", "⠋ Preparing packages... (0/1)"}
	written := 0
	for i := 0; i < 20; i++ {
		if p.drawLinesLocked(lines) {
			written++
		}
	}
	if written != 1 || w.writes != 1 {
		t.Fatalf("20 identical frames: written=%d writes=%d, want 1/1", written, w.writes)
	}
	changed := []string{"⠙ Snowflake Build", "⠙ Preparing packages... (0/1)"}
	if !p.drawLinesLocked(changed) {
		t.Fatalf("changed frame was coalesced away")
	}
	if p.drawLinesLocked(changed) {
		t.Fatalf("repeat of changed frame was rewritten")
	}
	if w.writes != 2 {
		t.Fatalf("writes = %d, want 2", w.writes)
	}
	// After clearDrawnLocked (pause/resume), the same frame must redraw.
	p.mu.Lock() // clearDrawnLocked is called with mu held by its callers
	_ = p.clearDrawnLocked()
	p.mu.Unlock()
	if !p.drawLinesLocked(changed) {
		t.Fatalf("frame after clearDrawnLocked was coalesced away")
	}
	if w.writes != 3 {
		t.Fatalf("writes after redraw = %d, want 3", w.writes)
	}
}

// PERF-12: simulated stalled download — repeated unchanged byte callbacks
// are no-ops, and the preparing phase transition renders immediately
// without waiting for a ticker tick.
func TestProgressPhaseTransitionRendersImmediately(t *testing.T) {
	w := &countingWriter{}
	p := newProgressForTest(w)
	p.startPreparing([]app.DownloadProgressItem{{Name: "httpx", Total: 70 * 1024}})
	if w.writes == 0 {
		t.Fatalf("startPreparing did not render a frame immediately")
	}
	before := w.writes
	for i := 0; i < 50; i++ {
		p.updateDownload("httpx", 0, 70*1024) // unchanged done/total
	}
	if got := p.downloads["httpx"].done; got != 0 {
		t.Fatalf("done = %d, want 0", got)
	}
	p.updateDownload("httpx", 35*1024, 70*1024)
	if got := p.downloads["httpx"].done; got != 35*1024 {
		t.Fatalf("done = %d, want %d", got, 35*1024)
	}
	if w.writes != before {
		t.Fatalf("byte callbacks rendered synchronously: writes %d -> %d, want ticker-only", before, w.writes)
	}
	p.startInstalling("Installing", 1)
	if w.writes <= before {
		t.Fatalf("startInstalling did not render a frame immediately")
	}
}

// PERF-12: terminal width is cached for progressWidthCacheTTL instead of
// ioctl-ing every tick; expiry re-queries.
func TestProgressTerminalWidthCached(t *testing.T) {
	p := newProgressForTest(&countingWriter{})
	p.termWidthCache = 123
	p.termWidthAt = time.Now()
	if got := p.terminalWidthLocked(); got != 123 {
		t.Fatalf("cached width = %d, want 123", got)
	}
	p.termWidthAt = time.Now().Add(-progressWidthCacheTTL - time.Second)
	before := p.termWidthAt
	_ = p.terminalWidthLocked()
	if !p.termWidthAt.After(before) {
		t.Fatalf("stale width was not refreshed: at=%v before=%v", p.termWidthAt, before)
	}
	if p.termWidthCache <= 0 {
		t.Fatalf("refreshed width = %d, want > 0", p.termWidthCache)
	}
}

func TestTruncateProgressLineCountsVisibleCharactersNotANSI(t *testing.T) {
	got := truncateProgressLine("\033[37m⠋\033[0m Resolving dependencies...", 8)
	if strings.ContainsRune(got, '\n') {
		t.Fatalf("truncated progress line contains a newline: %q", got)
	}
	visible := 0
	for i := 0; i < len(got); {
		if got[i] == '\033' && i+1 < len(got) && got[i+1] == '[' {
			i += 2
			for i < len(got) {
				c := got[i]
				i++
				if c >= 0x40 && c <= 0x7e {
					break
				}
			}
			continue
		}
		_, size := utf8.DecodeRuneInString(got[i:])
		if size == 0 {
			break
		}
		visible++
		i += size
	}
	if visible > 8 {
		t.Fatalf("visible width = %d, want <= 8: %q", visible, got)
	}
}
