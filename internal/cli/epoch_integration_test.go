package cli

import (
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/store"
)

// TestEpochDependencyChainInstalls is the DEP-EPOCH integration fixture:
// eza -> libgit2 -> libssh2 -> openssl (>= 1:4.1.1), mirroring the real
// Termux metadata where the epoch colon inside the constraint broke
// dependency parsing ("empty Debian architecture qualifier").
func TestEpochDependencyChainInstalls(t *testing.T) {
	payload := []byte("#!/bin/sh\nexit 0\n")
	artifacts := map[string][]byte{
		"openssl": makeTestPackage(t, "openssl", "1:4.1.1", nil, payload),
		"zlib":    makeTestPackage(t, "zlib", "1.3-1", nil, payload),
		"libssh2": makeTestPackage(t, "libssh2", "1.11.1-1", []string{"openssl>=1:4.1.1", "zlib"}, payload),
		"libgit2": makeTestPackage(t, "libgit2", "1.9.2-1", []string{"libssh2"}, payload),
		"eza":     makeTestPackage(t, "eza", "0.21.4-1", []string{"libgit2"}, payload),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	settings := Settings{Channels: []Channel{{Name: "fixture", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"fixture#eza#latest"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("epoch chain install failed: %v", err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	pkgs := currentProfileDatabase(t, paths, db).Packages
	for _, name := range []string{"eza", "libgit2", "libssh2", "openssl", "zlib"} {
		if _, ok := pkgs[name]; !ok {
			t.Fatalf("chain package %q not installed: %#v", name, pkgs)
		}
	}
	if pkgs["openssl"].Version != "1:4.1.1" {
		t.Fatalf("openssl version = %q, want 1:4.1.1", pkgs["openssl"].Version)
	}
	// Exact epoch-version install spec resolves to the same index key.
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"fixture#openssl#1:4.1.1"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("exact epoch version install failed: %v", err)
	}
}
