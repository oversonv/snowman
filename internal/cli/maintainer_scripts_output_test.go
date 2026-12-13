package cli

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
	if !strings.Contains(output.String(), "maintainer scripts (postinst) run in the package prefix") {
		t.Fatalf("missing maintainer-script notice: %q", output.String())
	}

	output.Reset()
	item.Action = "Remove"
	renderMaintainerScriptWarningTo(&output, item)
	if output.Len() != 0 {
		t.Fatalf("removal unexpectedly showed an install-hook warning: %q", output.String())
	}
}
