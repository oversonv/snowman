package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/transaction"
)

// TestTransactionJournalRejectsNonEntrypointCommandTargets moved verbatim
// (assertions unchanged) from internal/transaction/transaction_security_test.go
// with ARCH-04: command-target format validation moved to config.

func TestTransactionJournalRejectsNonEntrypointCommandTargets(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	for _, dir := range []string{paths.Store, paths.Staging} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-target-validation-")
	if err != nil {
		t.Fatal(err)
	}
	packageDir := filepath.Join(paths.Store, "package-id")
	entrypointDirectory := filepath.Join(packageDir, "payload", "bin", "demo")
	if err := os.MkdirAll(entrypointDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		target string
	}{
		{name: "store root", target: paths.Store},
		{name: "package directory", target: packageDir},
		{name: "directory at entrypoint path", target: entrypointDirectory},
		{name: "different command name", target: filepath.Join(packageDir, "payload", "bin", "other")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			journal := transaction.Journal{
				State: "prepared", StageRoot: stageRoot,
				Links: []transaction.Link{{Name: "demo", NewTarget: tc.target}},
			}
			if err := transaction.ValidateJournal(paths, journal, JournalHooks()); err == nil {
				t.Fatalf("transaction accepted invalid command target %q", tc.target)
			}
		})
	}
}
