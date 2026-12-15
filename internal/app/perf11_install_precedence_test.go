package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

// PERF-11 police must-fix: at base 785a72e the install entrypoint did
// parse → target-settings load → channel_not_found check → active
// settings load → DB load. The Loaded refactor moved the channel
// check after the active/DB loads in the wrapper, changing error
// precedence (and writable-migration side effects) for direct app
// callers. These tests pin the base precedence: with an unknown
// channel AND broken active state, channel_not_found must win and the
// DB load/migration must never run (corrupt DB bytes untouched).
func TestPerf11InstallChannelCheckPrecedesActiveAndDBLoads(t *testing.T) {
	corruptDB := []byte(`{"schema_version":5,"unknown_field":true}`)

	setup := func(t *testing.T) platform.AppPaths {
		t.Helper()
		paths := bootstrapTestPaths(t)
		result, err := Bootstrap(context.Background(), paths, BootstrapOptions{})
		if err != nil {
			t.Fatalf("setup Bootstrap: %v", err)
		}
		result.Unlock()
		if err := os.MkdirAll(filepath.Dir(paths.Database), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.Database, corruptDB, 0o644); err != nil {
			t.Fatal(err)
		}
		return paths
	}

	assertChannelNotFound := func(t *testing.T, err error, dbPath string) {
		t.Helper()
		typed, ok := apperrors.As(err)
		if !ok || typed.Code != "channel_not_found" || typed.Detail != "missing" {
			t.Fatalf("install error = %v, want channel_not_found/missing (base precedence)", err)
		}
		after, readErr := os.ReadFile(dbPath)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(after) != string(corruptDB) {
			t.Fatalf("DB changed on channel-error path (%q): DB load/migration ran before channel check", after)
		}
	}

	t.Run("named target with corrupt active profile and corrupt DB", func(t *testing.T) {
		paths := setup(t)
		if err := config.WriteProfile(paths, "target.toml", nil); err != nil {
			t.Fatalf("write target profile: %v", err)
		}
		// Break the ACTIVE profile (current = default.toml): its load
		// would fail with invalid_config if it ran before the check.
		activePath := filepath.Join(paths.Profiles, "default.toml")
		if err := os.WriteFile(activePath, []byte("not = [valid"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"missing#pkg#latest"}, "target", ExecutionOptions{}, nil, nil)
		assertChannelNotFound(t, err, paths.Database)
	})

	t.Run("unnamed profile with corrupt DB", func(t *testing.T) {
		paths := setup(t)
		err := EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"missing#pkg#latest"}, "", ExecutionOptions{}, nil, nil)
		assertChannelNotFound(t, err, paths.Database)
	})
}
