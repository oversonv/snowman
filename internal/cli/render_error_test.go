package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestRenderErrorTreePlain(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Could not do it.", "detail", "try again", false)
	if got, want := b.String(), "Error: Could not do it.\n  Cause: detail\n    Correction: try again\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderErrorTreeWithoutCauseOrCorrection(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Interrupted.", "", "", false)
	if got, want := b.String(), "Error: Interrupted.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderWarningTree(t *testing.T) {
	var b bytes.Buffer
	renderWarningTree(&b, "Cache is old.", "using fallback", "refresh later", false)
	if got, want := b.String(), "Warning: Cache is old.\n  Cause: using fallback\n    Correction: refresh later\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderTreeColored(t *testing.T) {
	var b bytes.Buffer
	renderErrorTree(&b, "Failure.", "detail", "retry", true)
	want := "\033[38;2;138;178;204mError:\033[0m \033[97mFailure.\033[0m\n" +
		"  \033[38;2;138;178;204mCause:\033[0m \033[97mdetail\033[0m\n" +
		"    \033[38;2;138;178;204mCorrection:\033[0m \033[97mretry\033[0m\n"
	if got := b.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	b.Reset()
	renderWarningTree(&b, "Caution.", "", "", true)
	want = "\033[96mWarning:\033[0m \033[97mCaution.\033[0m\n"
	if got := b.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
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
	if got, want := b.String(), "Error: Missing error\nWarning: Missing warning\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
