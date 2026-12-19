package cli

import (
	"strings"
	"testing"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

// PROFILE-P3 integration: pkgb ships the same usr/bin/pkga binary as
// pkga. Adding pkgb manually to enabled passes the P1 syntax gate,
// but profiles update must refuse at commit validation with
// binary_conflict naming bin/pkga and both packages, atomically.
func TestProfilesUpdateRefusesBinCollisionAtomically(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga: %v", err)
	}
	collidingPkgB := makeDebFixture(t,
		"Package: pkgb\nVersion: 1.0.0\nArchitecture: all\nDescription: collides with pkga bin\n",
		[]debFixtureEntry{{Name: "./usr/bin/pkga", Data: []byte("#!/bin/sh\necho pkgb-as-pkga\n"), Mode: 0o755}}, "")
	fix.repo.set(t, map[string][]byte{"a1": fix.debA1, "b": collidingPkgB})

	writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0", "pkgb#1.0.0"})
	before := profileGateHashTree(t, fix.paths.Root)

	err := updateProfile(t, fix)
	if err == nil {
		t.Fatal("profiles update with bin collision succeeded, want refusal")
	}
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "binary_conflict" {
		t.Fatalf("error = %v, want code binary_conflict", err)
	}
	for _, want := range []string{"bin/pkga", "pkga#1.0.0", "pkgb#1.0.0"} {
		if !strings.Contains(appErr.Detail, want) {
			t.Fatalf("detail %q does not contain %q", appErr.Detail, want)
		}
	}
	if after := profileGateHashTree(t, fix.paths.Root); after != before {
		t.Fatal("store/profile tree changed on collision refusal (profiles update)")
	}
	if _, present := fix.installed(t)["pkgb"]; present {
		t.Fatal("colliding pkgb installed despite refusal")
	}
}
