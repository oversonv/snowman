package store

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

// env list is a store inventory: every physically installed artifact
// shows up, including ones no profile closure references.
func TestAllInstalledPackagesStoreWide(t *testing.T) {
	db := domain.Database{
		Artifacts: map[string]domain.InstalledPackage{
			"id-a": {Name: "foo", Version: "1.0"},
			"id-b": {Name: "bar", Version: "2.0"},
			"id-c": {Name: "foo", Version: "1.0"}, // same name#version, other artifact id
		},
		ProfileClosures: map[string]map[string]string{
			"default": {"foo": "id-a"},
		},
	}
	pkgs := AllInstalledPackages(db)
	if len(pkgs) != 2 {
		t.Fatalf("AllInstalledPackages = %d packages, want 2 unique name#version", len(pkgs))
	}
	lines := ListAllInstalled(db, "default")
	want := []string{"bar#2.0", "foo#1.0"}
	if len(lines) != len(want) {
		t.Fatalf("ListAllInstalled = %v, want %v", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("ListAllInstalled[%d] = %q, want %q (all: %v)", i, lines[i], want[i], lines)
		}
	}
	// Profile view stays closure-scoped (unchanged semantics elsewhere).
	if got := ListInstalled(db, "default"); len(got) != 1 || got[0] != "foo#1.0" {
		t.Fatalf("ListInstalled(profile) = %v, want only foo#1.0", got)
	}
}
