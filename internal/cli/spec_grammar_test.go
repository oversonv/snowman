package cli

import (
	"strings"
	"testing"
)

// Grammar matrix (CLI audit W1): every spec-taking command accepts
// both the qualified <channel>#<name>#<version> and legacy
// <name>#<version> spellings. "latest" is accepted only by the
// request-shaped commands (install/remove/update); freeze/files/why
// require a concrete version in both forms.
//
// Channel semantics by command kind:
//   - index-resolved (install/info/update): a qualified channel pins
//     resolution to that channel; a legacy spec searches configured
//     channels (update derives the channel from the installed record).
//   - installed-state (remove/freeze/files/why): a qualified channel
//     must match the installed record's Source; a mismatch is refused
//     as package_not_installed naming both channels (mirroring the
//     pre-existing exact-version-mismatch behaviour). An empty or
//     "legacy" Source cannot prove a mismatch and never refuses.
func TestSpecGrammarMatrix(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	fix := newQualifiedFixture(t)
	run := func(argv ...string) (int, string, string) {
		return runCaptureBoth(t, argv)
	}
	wantOK := func(argv ...string) {
		t.Helper()
		code, _, stderr := run(argv...)
		if code != 0 {
			t.Fatalf("%v exit=%d want 0 (stderr=%q)", argv, code, stderr)
		}
	}
	wantErrContains := func(substr string, argv ...string) {
		t.Helper()
		code, stdout, stderr := run(argv...)
		if code == 0 {
			t.Fatalf("%v exit=0 want error containing %q (stdout=%q)", argv, substr, stdout)
		}
		if !strings.Contains(stderr+stdout, substr) {
			t.Fatalf("%v error %q does not contain %q", argv, stderr+stdout, substr)
		}
	}

	// install: legacy + latest, qualified + latest.
	wantOK("env", "install", "pkgx#latest")

	// info: legacy, qualified-matching, qualified-other-channel
	// (index-resolved: pins to that channel, which also carries pkgx).
	wantOK("--json", "env", "info", "pkgx#1.0.0")
	wantOK("--json", "env", "info", "fixture#pkgx#1.0.0")
	wantOK("--json", "env", "info", "second#pkgx#1.0.0")
	wantErrContains("Channel was not found", "--json", "env", "info", "nope#pkgx#1.0.0")

	// files/why: legacy and qualified-matching succeed; qualified
	// wrong-channel is package_not_installed naming both channels.
	for _, cmd := range []string{"files", "why"} {
		wantOK("env", cmd, "pkgx#1.0.0")
		wantOK("env", cmd, "fixture#pkgx#1.0.0")
		wantErrContains(`installed from channel "fixture", not "second"`, "env", cmd, "second#pkgx#1.0.0")
		// latest stays rejected for concrete-version commands.
		wantErrContains("Package must be specified as [<repo>#]<package>#<concrete-version>.", "env", cmd, "pkgx#latest")
		wantErrContains("Package must be specified as [<repo>#]<package>#<concrete-version>.", "env", cmd, "fixture#pkgx#latest")
	}

	// freeze/unfreeze: legacy and qualified-matching succeed;
	// qualified wrong-channel refused; latest rejected in both forms.
	wantErrContains("Package must be specified as [<repo>#]<package>#<concrete-version>.", "env", "freeze", "pkgx#latest")
	wantErrContains("Package must be specified as [<repo>#]<package>#<concrete-version>.", "env", "freeze", "fixture#pkgx#latest")
	wantErrContains(`installed from channel "fixture", not "second"`, "env", "freeze", "second#pkgx#1.0.0")
	wantOK("env", "freeze", "fixture#pkgx#1.0.0")
	wantOK("env", "unfreeze", "pkgx#1.0.0")
	wantOK("env", "freeze", "pkgx#1.0.0")
	wantOK("env", "unfreeze", "fixture#pkgx#1.0.0")

	// update: legacy named form derives the channel from the installed
	// record (fixture); legacy "all" without a channel is refused.
	fix.repo.set(t, map[string][]byte{"a1": fix.spkgA1, "b": fix.spkgB, "x1a": fix.spkgX1A, "x2a": fix.spkgX2A})
	wantErrContains("update all requires a channel", "env", "update", "all#latest")
	wantOK("--refresh", "env", "update", "pkgx#latest")
	if got := fix.installed(t)["pkgx"]; got.Version != "2.0.0" || got.Source != "fixture" {
		t.Fatalf("after legacy update pkgx=%+v want fixture 2.0.0", got)
	}
	wantErrContains("Channel was not found", "env", "update", "nope#pkgx#latest")

	// remove: qualified wrong-channel refused (concrete and latest);
	// qualified matching latest succeeds — the headline bug.
	wantErrContains(`installed from channel "fixture", not "second"`, "env", "remove", "second#pkgx#2.0.0")
	wantErrContains(`installed from channel "fixture", not "second"`, "env", "remove", "second#pkgx#latest")
	if _, ok := fix.installed(t)["pkgx"]; !ok {
		t.Fatal("pkgx removed by refused qualified remove")
	}
	wantOK("env", "remove", "fixture#pkgx#latest")
	if _, ok := fix.installed(t)["pkgx"]; ok {
		t.Fatal("pkgx still installed after qualified-matching remove")
	}

	// Legacy remove still works after a legacy reinstall.
	wantOK("env", "install", "pkgx#2.0.0")
	wantOK("env", "remove", "pkgx#2.0.0")
	if _, ok := fix.installed(t)["pkgx"]; ok {
		t.Fatal("pkgx still installed after legacy remove")
	}
}
