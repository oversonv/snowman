package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/store"
)

// env remove is store-wide, but retained generations keep their
// artifacts available for rollback.
func TestEnvRemoveLatestRetainsHistoryArtifacts(t *testing.T) {
	artifact := makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho demo\n"))
	server := newTestRepository(t, map[string][]byte{"demo": artifact})
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	dir := db.ProfileClosures[profile.ProfileName]["demo"]
	if dir == "" {
		t.Fatalf("installed closure missing demo: %#v", db.ProfileClosures)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, dir)); err != nil {
		t.Fatalf("installed artifact missing before remove: %v", err)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "demo#latest"}); code != 0 {
		t.Fatalf("env remove demo#latest exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, dir)); err != nil {
		t.Fatalf("history-referenced store dir must survive env remove: %v", err)
	}
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"env", "list-store"})
	})
	if code != 0 {
		t.Fatalf("env list-store exit %d", code)
	}
	if !strings.Contains(stdout, "demo#1.0.0") {
		t.Fatalf("store-wide env list-store must retain the history-referenced artifact, got %q", stdout)
	}
	reloaded, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Artifacts[dir]; !ok {
		t.Fatal("history-referenced artifact record must survive env remove")
	}
}
