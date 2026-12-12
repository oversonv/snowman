package snowman

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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
	if colorUsageBlue != "38;5;75" {
		t.Fatalf("unexpected accent color: %q", colorUsageBlue)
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
	if progressTickInterval != 40*time.Millisecond {
		t.Fatalf("tick interval = %s, want 40ms", progressTickInterval)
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
	if !strings.Contains(colored, "\033[38;5;") || !strings.HasSuffix(colored, resetColor) {
		t.Fatalf("colored snow missing ANSI shades: %q", colored)
	}
}

func TestFormatDownloadLineResponsiveWidth(t *testing.T) {
	narrow := formatDownloadLine("httpx", 35*1024, 70*1024, 6, 50, true)
	if !strings.Contains(narrow, "35/ 70K") && !strings.Contains(narrow, "35/70K") {
		t.Fatalf("expected compact K tail on narrow terminal, got %q", narrow)
	}
	wide := formatDownloadLine("httpx", 35*1024, 70*1024, 6, 90, true)
	if !strings.Contains(wide, "KiB") || !strings.Contains(wide, "\033[38;5;75m") {
		t.Fatalf("expected KiB tail and accent bar on wide terminal, got %q", wide)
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
