package cli

import (
	"strings"
	"testing"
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
