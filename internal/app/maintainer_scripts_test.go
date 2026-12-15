package app

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/store"
)

// INT-01 (Nix-style declarative installs): maintainer scripts are recorded
// and extracted for transparency but NEVER executed. A postinst that would
// touch a sentinel file and exit 1 must have no effect: the package still
// installs, and the sentinel must not appear.
func TestMaintainerScriptsAreNotExecutedDuringInstall(t *testing.T) {
	for _, tc := range []struct {
		name       string
		fileBacked bool
	}{
		{"RawPath", true},
		{"Raw", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := rawPathTestPaths(t)
			sentinel := filepath.Join(t.TempDir(), "postinst-ran")
			script := "#!/bin/sh\necho hidden-stderr-output >&2\ntouch '" + sentinel + "'\nexit 1\n"

			manifestTOML := "[package]\nname = \"foo\"\nversion = \"1.0.0\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [\"payload/bin/foo\"]\nmaintainer_scripts = [\"postinst\"]\n"
			payload := []byte("#!/bin/sh\nexit 0\n")
			digest := sha256.Sum256(payload)
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			for _, e := range []struct {
				name string
				data []byte
				mode os.FileMode
			}{
				{"package.toml", []byte(manifestTOML), 0o644},
				{"checksums.sha256", []byte(hex.EncodeToString(digest[:]) + "  payload/bin/foo\n"), 0o644},
				{"payload/bin/foo", payload, 0o755},
				{"maintainer/postinst", []byte(script), 0o755},
			} {
				hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
				hdr.SetMode(e.mode)
				w, err := zw.CreateHeader(hdr)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.Write(e.data); err != nil {
					t.Fatal(err)
				}
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}

			artifact := domain.PackageArtifact{
				Manifest: domain.PackageManifest{Name: "foo", Version: "1.0.0", Dependencies: []string{}, Entrypoints: []string{"payload/bin/foo"}, MaintainerScripts: []string{"postinst"}},
				Hash:     rawPathTestHash,
				Files:    []string{"package.toml", "checksums.sha256", "payload/bin/foo", "maintainer/postinst"},
				Modes:    map[string]uint32{"package.toml": 0o644, "checksums.sha256": 0o644, "payload/bin/foo": 0o755, "maintainer/postinst": 0o755},
			}
			if tc.fileBacked {
				artifact.RawPath = rawPathTestTemp(t, buf.Bytes())
				rawSum := sha256.Sum256(buf.Bytes())
				artifact.RawFileHash = hex.EncodeToString(rawSum[:])
			} else {
				artifact.Raw = buf.Bytes()
			}

			plan := newPackagePlanWithOptions(ExecutionOptions{})
			plan.Artifacts["foo"] = artifact
			plan.Resolved["foo"] = installedPackageFromArtifact(artifact)

			settings := domain.Settings{}
			if err := commitPackagePlan(paths, store.EmptyDatabase(), plan, settings, settings, settings, settings, false); err != nil {
				t.Fatalf("commitPackagePlan: %v", err)
			}
			if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
				t.Fatalf("maintainer postinst was executed (sentinel stat err=%v)", err)
			}
			dir := store.PackageDirectory(rawPathTestHash, "foo", "1.0.0")
			if _, err := os.Stat(filepath.Join(paths.Store, dir, "payload", "bin", "foo")); err != nil {
				t.Fatalf("package not installed: %v", err)
			}
		})
	}
}
