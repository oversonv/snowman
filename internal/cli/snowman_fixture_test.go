package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/archive/deb"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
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
	t.Helper()
	depends := make([]string, 0, len(dependencies))
	for _, dependency := range dependencies {
		alternatives, err := store.ParseDependencyGroup(dependency)
		if err != nil {
			t.Fatal(err)
		}
		parts := make([]string, 0, len(alternatives))
		for _, alternative := range alternatives {
			item := alternative[0]
			constraint := alternative[1]
			if constraint != "" {
				op := ""
				for _, candidate := range []string{">=", "<=", "==", "!=", ">", "<"} {
					if strings.HasPrefix(constraint, candidate) {
						op = candidate
						break
					}
				}
				if op == "" {
					t.Fatalf("unsupported fixture dependency constraint %q", constraint)
				}
				constraintVersion := strings.TrimPrefix(constraint, op)
				if op == "==" {
					op = "="
				}
				item += " (" + op + " " + constraintVersion + ")"
			}
			parts = append(parts, item)
		}
		depends = append(depends, strings.Join(parts, " | "))
	}
	control := "Package: " + name + "\nVersion: " + version + "\nArchitecture: all\nDescription: Snowman integration fixture\n"
	if len(depends) > 0 {
		control += "Depends: " + strings.Join(depends, ", ") + "\n"
	}
	return makeDebFixture(t, control, []debFixtureEntry{{Name: "./usr/bin/" + name, Data: payload, Mode: 0o755}}, "")
}

func newTestRepository(t *testing.T, artifacts map[string][]byte) *httptest.Server {
	return newTestRepositoryWithRequestHook(t, artifacts, nil)
}

func newTestRepositoryWithRequestHook(t *testing.T, artifacts map[string][]byte, requestHook func(http.ResponseWriter, *http.Request) bool) *httptest.Server {
	t.Helper()
	type artifactEntry struct {
		filename string
		content  []byte
	}
	artifactFiles := map[string]artifactEntry{}
	paragraphs := []string{}
	for key, raw := range artifacts {
		manifest, _, err := store.InspectPackageArchive(context.Background(), raw)
		if err != nil {
			t.Fatalf("test fixture is not a valid .deb: %v", err)
		}
		name := manifest.Name
		version := manifest.Version
		arch := manifest.Architecture
		if arch == "" {
			arch = "all"
		}
		filename := fmt.Sprintf("pool/main/%s/%s/%s_%s_%s.deb", name[:1], name, name, version, arch)
		controlRaw := testDebControl(t, raw)
		fields, err := deb.ParseControlFieldsStrict(string(controlRaw))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		paragraph := fmt.Sprintf("Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nSHA256: %s\n", name, version, arch, filename, len(raw), hex.EncodeToString(sum[:]))
		if fields["pre-depends"] != "" {
			paragraph += "Pre-Depends: " + strings.ReplaceAll(fields["pre-depends"], "\n", "\n ") + "\n"
		}
		if fields["depends"] != "" {
			paragraph += "Depends: " + strings.ReplaceAll(fields["depends"], "\n", "\n ") + "\n"
		}
		paragraphs = append(paragraphs, paragraph)
		artifactFiles[filename] = artifactEntry{filename: filename, content: raw}
		_ = key
	}
	packagesRaw := []byte(strings.Join(paragraphs, "\n"))
	compressed := gzipBytes(t, packagesRaw)
	sum := sha256.Sum256(compressed)
	architecture := platform.DebianArchitecture()
	release := fmt.Sprintf("Origin: Snowman test repository\nSuite: stable\nCodename: stable\nDate: %s\nArchitectures: %s\nComponents: main\nSHA256:\n %s %d main/binary-%s/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), architecture, hex.EncodeToString(sum[:]), len(compressed), architecture)
	signature := signAPTTestRelease(t, []byte(release))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestHook != nil && requestHook(w, r) {
			return
		}
		switch r.URL.Path {
		case "/dists/stable/Release":
			_, _ = w.Write([]byte(release))
		case "/dists/stable/Release.gpg":
			_, _ = w.Write(signature)
		case "/dists/stable/main/binary-" + architecture + "/Packages.gz":
			_, _ = w.Write(compressed)
		default:
			if artifact, ok := artifactFiles[strings.TrimPrefix(r.URL.Path, "/")]; ok {
				_, _ = w.Write(artifact.content)
				return
			}
			http.NotFound(w, r)
		}
	}))
	return server
}

func testDebControl(t *testing.T, raw []byte) []byte {
	t.Helper()
	members, err := deb.ReadDebAr(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range members {
		if strings.HasPrefix(member.Name, "control.tar") {
			decoded, err := deb.DecompressDebTar(context.Background(), member.Data, member.Name, deb.MaxDebControlSize)
			if err != nil {
				t.Fatal(err)
			}
			control, maintainerContents, maintainerScripts, err := deb.ReadDebControlTarMetadata(decoded)
			if err != nil {
				t.Fatal(err)
			}
			if len(maintainerContents) != len(maintainerScripts) {
				t.Fatalf("maintainer contents = %v, want keys matching scripts %v", maintainerContents, maintainerScripts)
			}
			for _, script := range maintainerScripts {
				if _, ok := maintainerContents[script]; !ok {
					t.Fatalf("maintainer script %q missing from contents %v", script, maintainerContents)
				}
			}
			return control
		}
	}
	t.Fatal("fixture .deb has no control archive")
	return nil
}
