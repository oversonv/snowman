package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestRenderErrorTreePlain(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Could not do it.", "detail", "try again", false)
	if got, want := b.String(), "× Error – Could not do it.\n├─▶ detail\n╰─▶ try again\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderErrorTreeMsgAndCauseOnly(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Failure.", "detail", "", false)
	if got, want := b.String(), "× Error – Failure.\n╰─▶ detail\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderErrorTreeMsgAndCorrectionOnly(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Failure.", "", "try again", false)
	if got, want := b.String(), "× Error – Failure.\n╰─▶ try again\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderErrorTreeWithoutCauseOrCorrection(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Interrupted.", "", "", false)
	if got, want := b.String(), "× Error – Interrupted.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderWarningTree(t *testing.T) {
	var b bytes.Buffer
	renderWarningTree(&b, "Cache is old.", "using fallback", "refresh later", false)
	if got, want := b.String(), "× Warning – Cache is old.\n├─▶ using fallback\n╰─▶ refresh later\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderTreeColored(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Failure.", "detail", "retry", true)
	want := "\033[1;96m× \033[1;34mError – \033[0;37mFailure.\033[0m\n" +
		"\033[1;96m├─▶ \033[0;37mdetail\033[0m\n" +
		"\033[1;96m╰─▶ \033[0;37mretry\033[0m\n"
	if got := b.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, code := range []string{"1;34", "1;96", "0;37"} {
		if !strings.Contains(b.String(), code) {
			t.Fatalf("colored error output missing code %q: %q", code, b.String())
		}
	}

	b.Reset()
	renderWarningTree(&b, "Caution.", "detail", "", true)
	want = "\033[1;96m× \033[1;38;5;67mWarning – \033[0;37mCaution.\033[0m\n" +
		"\033[1;96m╰─▶ \033[0;37mdetail\033[0m\n"
	if got := b.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !strings.Contains(b.String(), "1;38;5;67") {
		t.Fatalf("colored warning output missing steel code: %q", b.String())
	}
	for _, glyph := range []string{"×", "╰─▶"} {
		if !strings.Contains(b.String(), glyph) {
			t.Fatalf("colored warning output missing glyph %q: %q", glyph, b.String())
		}
	}
}

func TestRenderTreePlainZeroESC(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Failure.", "", "", false)
	renderWarningTree(&b, "Caution.", "", "", false)
	if strings.ContainsRune(b.String(), '\x1b') {
		t.Fatalf("plain output contains ESC: %q", b.String())
	}
}

func TestRenderTreeMissingHeadlineSafety(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "", "", "", false)
	renderWarningTree(&b, "", "", "", false)
	if got, want := b.String(), "× Error – Missing error\n× Warning – Missing warning\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
