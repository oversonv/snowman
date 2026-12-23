package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/app"
)

func TestNewInstallPackageChangeUsesHelpColors(t *testing.T) {
	pkg := InstalledPackage{Name: "uv", Version: "0.13.14"}
	got := formatPackageChange("Install", pkg, true)
	want := " \033[1;" + colorUsageHeading + "m+\033[0m \033[" + colorUsageHeading + "muv\033[0m\033[" + colorUsageBright + "m#0.13.14\033[0m"
	if got != want {
		t.Fatalf("colored install change = %q, want %q", got, want)
	}
	if got := formatPackageChange("Install", pkg, false); got != " + uv#0.13.14" {
		t.Fatalf("plain install change = %q, want plain package change", got)
	}
}

func TestMaintainerScriptNoticeIsShownForInstallAndNotRemoval(t *testing.T) {
	item := PackageTransactionItem{
		Action: "Install",
		Package: InstalledPackage{
			Name:              "uv",
			Version:           "0.13.14",
			MaintainerScripts: []string{"postinst"},
		},
	}
	var output strings.Builder
	renderMaintainerScriptNoticeTo(&output, item)
	if !strings.Contains(output.String(), "maintainer scripts (postinst) are not executed") {
		t.Fatalf("missing maintainer-script notice: %q", output.String())
	}
	if strings.Contains(output.String(), "run in the package prefix") {
		t.Fatalf("notice still claims maintainer scripts are executed: %q", output.String())
	}

	output.Reset()
	item.Action = "Remove"
	renderMaintainerScriptNoticeTo(&output, item)
	if output.Len() != 0 {
		t.Fatalf("removal unexpectedly showed an install-hook notice: %q", output.String())
	}
}

// Residuals Item 4 gaps: the no-download install summary previously
// skipped the notice entirely, and --quiet must keep it visible
// (decision: scripts-never-execute is result-relevant safety info,
// not progress narration — only Resolved/progress are suppressed).
func TestMaintainerScriptNoticeInInstallNoopAndUnderQuiet(t *testing.T) {
	pkg := InstalledPackage{Name: "uv", Version: "0.13.14", Dir: "uv-dir", MaintainerScripts: []string{"postinst"}}
	plan := app.PackageInstallPlan{Root: pkg, Previous: pkg, HadPrevious: true, ExplicitlyAdded: true}

	var output strings.Builder
	renderInstallNoopTo(&output, plan)
	if !strings.Contains(output.String(), "maintainer scripts (postinst) are not executed") {
		t.Fatalf("install-noop summary missing maintainer-script notice: %q", output.String())
	}

	// Multi-root no-download installs notice every root.
	output.Reset()
	renderInstallNoopTo(&output, app.PackageInstallPlan{Roots: []app.PackageInstallRoot{
		{Root: pkg, HadPrevious: true, ExplicitlyAdded: true},
		{Root: InstalledPackage{Name: "plain", Version: "1.0.0", Dir: "p"}},
	}})
	if !strings.Contains(output.String(), "maintainer scripts (postinst) are not executed") {
		t.Fatalf("multi-root install-noop summary missing notice: %q", output.String())
	}
	if strings.Count(output.String(), "maintainer scripts") != 1 {
		t.Fatalf("scriptless root produced a notice: %q", output.String())
	}

	// --quiet: summaries + notice stay; Resolved narration goes.
	outputQuiet = true
	t.Cleanup(func() { outputQuiet = false })

	output.Reset()
	renderResolvedTo(&output, 3, time.Second)
	if output.Len() != 0 {
		t.Fatalf("quiet must suppress Resolved narration, got %q", output.String())
	}

	output.Reset()
	renderPackageChangesTo(&output, []PackageTransactionItem{{Action: "Install", Package: pkg}}, time.Second)
	if !strings.Contains(output.String(), "maintainer scripts (postinst) are not executed") {
		t.Fatalf("quiet suppressed the maintainer-script notice in changes summary: %q", output.String())
	}

	output.Reset()
	renderDryRunChangesTo(&output, []PackageTransactionItem{{Action: "Install", Package: pkg}})
	if !strings.Contains(output.String(), "maintainer scripts (postinst) are not executed") {
		t.Fatalf("quiet suppressed the maintainer-script notice in dry-run summary: %q", output.String())
	}

	output.Reset()
	renderInstallNoopTo(&output, plan)
	if !strings.Contains(output.String(), "maintainer scripts (postinst) are not executed") {
		t.Fatalf("quiet suppressed the maintainer-script notice in install-noop summary: %q", output.String())
	}
}

// env info surfaces maintainer scripts (text line + additive JSON
// field) once the package is installed at the inspected version;
// before install the index carries no scripts and none are shown.
func TestEnvInfoShowsMaintainerScripts(t *testing.T) {
	fix := newLockFixture(t)
	scripty := makeTestPackageWithDetails(t, "scripty", "1.0.0", nil, "scripty", []byte("#!/bin/sh\necho scripty\n"), map[string][]byte{
		"postinst": []byte("#!/bin/sh\necho must-never-run\n"),
	}, "MIT")
	fix.repo.set(t, map[string][]byte{"s1": scripty})

	code, stdout, stderr := runCaptureBoth(t, []string{"--json", "env", "info", "fixture#scripty#1.0.0"})
	if code != 0 {
		t.Fatalf("env info (uninstalled) exit=%d stderr=%q", code, stderr)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		t.Fatalf("env info json: %v\n%s", err, stdout)
	}
	if _, present := raw["maintainer_scripts"]; present {
		t.Fatalf("uninstalled env info must not invent maintainer scripts: %s", stdout)
	}

	fix.install(t, "fixture#scripty#1.0.0")

	code, stdout, stderr = runCaptureBoth(t, []string{"env", "info", "fixture#scripty#1.0.0"})
	if code != 0 {
		t.Fatalf("env info exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Maintainer scripts: postinst") || !strings.Contains(stdout, "(never executed)") {
		t.Fatalf("env info text missing maintainer-scripts line:\n%s", stdout)
	}

	code, stdout, stderr = runCaptureBoth(t, []string{"--json", "env", "info", "fixture#scripty#1.0.0"})
	if code != 0 {
		t.Fatalf("env info --json exit=%d stderr=%q", code, stderr)
	}
	var info struct {
		MaintainerScripts []string `json:"maintainer_scripts"`
	}
	if err := json.Unmarshal([]byte(stdout), &info); err != nil {
		t.Fatalf("env info --json parse: %v\n%s", err, stdout)
	}
	if len(info.MaintainerScripts) != 1 || info.MaintainerScripts[0] != "postinst" {
		t.Fatalf("env info maintainer_scripts = %v, want [postinst]", info.MaintainerScripts)
	}
}
