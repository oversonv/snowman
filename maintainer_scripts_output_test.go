package snowman

import (
	"strings"
	"testing"
)

func TestMaintainerScriptWarningIsShownForInstallAndNotRemoval(t *testing.T) {
	item := PackageTransactionItem{
		Action: "Install",
		Package: InstalledPackage{
			Name:              "uv",
			Version:           "0.13.14",
			MaintainerScripts: []string{"postinst"},
		},
	}
	var output strings.Builder
	renderMaintainerScriptWarningTo(&output, item)
	if !strings.Contains(output.String(), "skipped Debian maintainer scripts (postinst)") {
		t.Fatalf("missing skipped-script warning: %q", output.String())
	}

	output.Reset()
	item.Action = "Remove"
	renderMaintainerScriptWarningTo(&output, item)
	if output.Len() != 0 {
		t.Fatalf("removal unexpectedly showed an install-hook warning: %q", output.String())
	}
}
