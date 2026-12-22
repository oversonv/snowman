package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
)

// DESIGN-UNIFY canonical-render assertions: doctor tags and channel
// status codes use the B/W ladder (bright 97 / gray 37 / dim 2) —
// never the legacy 38;5;75 blue, 38;5;203 red, 38;5;114 green, or the
// hardcoded yellow "33".
func TestDoctorTagsUseBWladder(t *testing.T) {
	if got, want := doctorTag(app.DoctorOK, true), "\033[97m[ok]\033[0m"; got != want {
		t.Fatalf("ok tag = %q, want %q", got, want)
	}
	if got, want := doctorTag(app.DoctorWarn, true), "\033[37m[warn]\033[0m"; got != want {
		t.Fatalf("warn tag = %q, want %q", got, want)
	}
	if got, want := doctorTag(app.DoctorFail, true), "\033[2m[fail]\033[0m"; got != want {
		t.Fatalf("fail tag = %q, want %q", got, want)
	}
	if got := doctorTag(app.DoctorOK, false); got != "[ok]" {
		t.Fatalf("plain ok tag = %q, want unpadded [ok]", got)
	}
}

func TestDoctorReportPlainSingleSpaceTags(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	report := app.DoctorReport{Items: []app.DoctorCheckItem{
		{Status: app.DoctorOK, Label: "paths fine"},
		{Status: app.DoctorWarn, Label: "bin missing", Detail: "/some/bin"},
		{Status: app.DoctorFail, Label: "store broken"},
	}, Failures: 1}
	var code int
	_, stdout := captureOutputFile(t, &os.Stdout, func() int {
		code = renderDoctorReport(report)
		return code
	})
	want := "[ok] paths fine\n[warn] bin missing (/some/bin)\n[fail] store broken\n"
	if stdout != want {
		t.Fatalf("doctor plain output = %q, want %q", stdout, want)
	}
	if code != 1 {
		t.Fatalf("doctor exit = %d, want 1", code)
	}
}

func TestStatusCodeStyleLadder(t *testing.T) {
	cases := []struct {
		code   string
		status int
		want   string
	}{
		{"200", 200, "\033[97m200\033[0m"},
		{"302", 302, "\033[37m302\033[0m"},
		{"404", 404, "\033[2m404\033[0m"},
		{"500", 500, "\033[2m500\033[0m"},
	}
	for _, tc := range cases {
		if got := statusCodeStyleColored(tc.code, tc.status, true); got != tc.want {
			t.Fatalf("status %d style = %q, want %q", tc.status, got, tc.want)
		}
	}
}

func TestChannelFetchFieldLinesPlain(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_, stdout := captureOutputFile(t, &os.Stdout, func() int {
		renderChannelFetch(
			Channel{Name: "main", URL: "https://example.invalid/repository"},
			ChannelStatus{Status: 200, Reason: "OK", ContentType: "text/html", PackageCount: 3, ElapsedMS: 12},
		)
		return 0
	})
	want := "Channel: main\n" +
		"  URL: https://example.invalid/repository\n" +
		"  Status: 200 OK\n" +
		"  Type: text/html\n" +
		"  Packages: 3\n" +
		"  Fetched in: 12ms\n"
	if stdout != want {
		t.Fatalf("channel fetch output = %q, want %q", stdout, want)
	}
}

func TestActionSuccessPlainUnchanged(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_, stdout := captureOutputFile(t, &os.Stdout, func() int {
		renderActionSuccess("Added channel", "main", "https://example.invalid/repository")
		renderActionSuccess("[dry-run] Would add channel", "main", "https://example.invalid/repository")
		return 0
	})
	want := "Added channel main https://example.invalid/repository\n[dry-run] Would add channel main https://example.invalid/repository\n"
	if stdout != want {
		t.Fatalf("action success plain = %q, want %q", stdout, want)
	}
}

func TestProfileGenerationsFieldLinesPlain(t *testing.T) {
	paths := setupProfilesShowHome(t)
	_, stdout := captureOutputFile(t, &os.Stdout, func() int {
		if err := renderProfileGenerations(paths, "work"); err != nil {
			t.Fatalf("renderProfileGenerations: %v", err)
		}
		return 0
	})
	// B9: InstallProfile's seed generation holds seq 1; legacy fixtures
	// showgen1/showgen2 derive virtual seqs 2/3 after collision-shifting.
	for _, want := range []string{
		"Generation: 2\nID: showgen1\nCreated: 2026-01-02 03:05:05 UTC\nRoots: 1 root\n",
		"Generation: 3\nID: showgen2 (current)\nCreated: 2026-01-02 03:06:05 UTC\nRoots: 2 roots\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("generations output missing %q:\n%s", want, stdout)
		}
	}
}

func TestProgressFallbackUnicodeBars(t *testing.T) {
	got := formatInstallBar("⠋", "Installing", 3, 6, false)
	if !strings.Contains(got, "[━━━━━━━━━━──────────]") || strings.Contains(got, "#") {
		t.Fatalf("plain install bar = %q, want unicode fill/track in brackets", got)
	}
	dl := formatDownloadLine("httpx", 35*1024, 70*1024, 6, 90, false)
	if !strings.Contains(dl, "━") || strings.Contains(dl, "#") || strings.Contains(dl, "\033[") {
		t.Fatalf("plain download line = %q, want uncolored unicode bar", dl)
	}
	coloredDL := formatDownloadLine("httpx", 35*1024, 70*1024, 6, 90, true)
	if !strings.Contains(coloredDL, "━") {
		t.Fatalf("colored download line should use the same unicode glyphs: %q", coloredDL)
	}
}

func TestWhyReportHeadingLabelsPlain(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_, stdout := captureOutputFile(t, &os.Stdout, func() int {
		renderPackageWhyReport(PackageWhyReport{
			Name: "demo", Version: "1.0.0", ProfileName: "default.toml",
			DeclaredBy: []string{"tool#2.0.0"},
			DependsOn:  []string{"lib#3.0.0"},
		})
		return 0
	})
	for _, want := range []string{
		"declares dependency on: tool#2.0.0\n", "depends on: lib#3.0.0\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("why output missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "\n  ") {
		t.Errorf("why output still indented:\n%s", stdout)
	}
}
