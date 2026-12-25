package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/klauspost/compress/zstd"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/store"
)

func currentProfileDatabase(t *testing.T, paths AppPaths, db Database) Database {
	t.Helper()
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatalf("load current profile: %v", err)
	}
	return store.DatabaseForProfile(db, settings)
}

func makeTestPackage(t *testing.T, name, version string, dependencies []string, payload []byte) []byte {
	return makeTestPackageWithDetails(t, name, version, dependencies, name, payload, nil, "")
}

func makeTestPackageWithDetails(t *testing.T, name, version string, dependencies []string, command string, payload []byte, maintainer map[string][]byte, license string) []byte {
	t.Helper()
	digest := sha256.Sum256(payload)
	entrypoint := "payload/bin/" + command
	var manifest strings.Builder
	fmt.Fprintf(&manifest, "[package]\nname = %s\nversion = %s\nplatform = \"all\"\narchitecture = \"all\"\n", strconv.Quote(name), strconv.Quote(version))
	if license != "" {
		fmt.Fprintf(&manifest, "license = %s\n", strconv.Quote(license))
	}
	manifest.WriteString("dependencies = [")
	for i, dep := range dependencies {
		if i > 0 {
			manifest.WriteString(", ")
		}
		manifest.WriteString(strconv.Quote(dep))
	}
	manifest.WriteString("]\nentrypoints = [" + strconv.Quote(entrypoint) + "]\nmaintainer_scripts = [")
	scriptNames := make([]string, 0, len(maintainer))
	for script := range maintainer {
		scriptNames = append(scriptNames, script)
	}
	sort.Strings(scriptNames)
	for i, script := range scriptNames {
		if i > 0 {
			manifest.WriteString(", ")
		}
		manifest.WriteString(strconv.Quote(script))
	}
	manifest.WriteString("]\n")
	entries := []struct {
		name string
		data []byte
		mode int64
	}{
		{"checksums.sha256", []byte(hex.EncodeToString(digest[:]) + "  " + entrypoint + "\n"), 0o644},
		{"format-version", []byte("SPKG/2"), 0o644},
		{"package.toml", []byte(manifest.String()), 0o644},
		{entrypoint, payload, 0o755},
	}
	for _, script := range scriptNames {
		entries = append(entries, struct {
			name string
			data []byte
			mode int64
		}{"maintainer/" + script, maintainer[script], 0o755})
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.data)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatPAX}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	zw, err := zstd.NewWriter(&compressed)
	if err != nil {
		t.Fatalf("create SPKG compressor: %v", err)
	}
	if _, err := zw.Write(archive.Bytes()); err != nil {
		t.Fatalf("compress SPKG fixture: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("compress SPKG fixture: %v", err)
	}
	return compressed.Bytes()
}

type spkgFixtureEntry struct {
	Name              string   `json:"name"`
	Version           string   `json:"version"`
	Architecture      string   `json:"architecture"`
	Platform          string   `json:"platform,omitempty"`
	Filename          string   `json:"filename"`
	SHA256            string   `json:"sha256"`
	Size              int64    `json:"size"`
	Dependencies      []string `json:"dependencies"`
	Entrypoints       []string `json:"entrypoints"`
	MaintainerScripts []string `json:"maintainer_scripts"`
}

type spkgFixtureIndex struct {
	Format   int                `json:"format"`
	Channel  string             `json:"channel"`
	Packages []spkgFixtureEntry `json:"packages"`
}

func newTestRepository(t *testing.T, artifacts map[string][]byte) *httptest.Server {
	return newTestRepositoryWithRequestHook(t, artifacts, nil)
}

func newTestRepositoryWithRequestHook(t *testing.T, artifacts map[string][]byte, requestHook func(http.ResponseWriter, *http.Request) bool) *httptest.Server {
	t.Helper()
	keys := make([]string, 0, len(artifacts))
	for key := range artifacts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	index := spkgFixtureIndex{Format: 2, Channel: "snowpkg", Packages: []spkgFixtureEntry{}}
	packageFiles := map[string][]byte{}
	for _, key := range keys {
		raw := artifacts[key]
		manifest, _, err := store.InspectPackageArchive(context.Background(), raw)
		if err != nil {
			t.Fatalf("test fixture is not a valid SPKG/2 archive: %v", err)
		}
		sum := sha256.Sum256(raw)
		architecture := manifest.Architecture
		if architecture == "" {
			architecture = "all"
		}
		filename := fmt.Sprintf("packages/%s_%s_%s.spkg", manifest.Name, manifest.Version, architecture)
		index.Packages = append(index.Packages, spkgFixtureEntry{
			Name: manifest.Name, Version: manifest.Version, Architecture: architecture, Platform: runtime.GOOS,
			Filename: filename, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(raw)),
			Dependencies: manifest.Dependencies, Entrypoints: manifest.Entrypoints, MaintainerScripts: manifest.MaintainerScripts,
		})
		packageFiles["/"+filename] = raw
	}
	indexRaw, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	signature := signSPKGTestIndex(t, indexRaw)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestHook != nil && requestHook(w, r) {
			return
		}
		switch r.URL.Path {
		case "/index.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(indexRaw)
		case "/index.json.sig":
			_, _ = w.Write(signature)
		default:
			if content, ok := packageFiles[r.URL.Path]; ok {
				_, _ = w.Write(content)
				return
			}
			http.NotFound(w, r)
		}
	}))
	return server
}
