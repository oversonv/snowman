package spkg

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
)

func snowpkgTestServer(t *testing.T, entries []snowpkgEntry, corruptSig bool) *httptest.Server {
	t.Helper()
	raw, err := json.Marshal(snowpkgIndex{Format: 2, Channel: "snowpkg", Packages: entries})
	if err != nil {
		t.Fatal(err)
	}
	sig := signSPKGTestIndex(t, raw)
	if corruptSig {
		sig = []byte("not a valid signature")
	}
	t.Setenv("SNOWMAN_KEYRING_SNOWPKG", spkgTestKeyring)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write(raw)
		case "/index.json.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func snowpkgEntryFor(arch string) snowpkgEntry {
	return snowpkgEntry{
		Name: "foo", Version: "1.0.0", Architecture: arch,
		Filename: "pool/foo_1.0.0.spkg", SHA256: strings.Repeat("a", 64), Size: 123,
		Dependencies: []string{"bar", "baz"},
	}
}

func TestLoadSPKGIndexFiltersArchitecture(t *testing.T) {
	other := "amd64"
	if platform.GOARCH == "amd64" {
		other = "arm64"
	}
	server := snowpkgTestServer(t, []snowpkgEntry{
		snowpkgEntryFor(platform.GOARCH),
		{Name: "other", Version: "2.0.0", Architecture: other, Filename: "pool/other.spkg", SHA256: strings.Repeat("b", 64), Size: 1},
		{Name: "anyarch", Version: "3.0.0", Architecture: "all", Filename: "pool/any.spkg", SHA256: strings.Repeat("c", 64), Size: 1},
	}, false)
	channel := domain.Channel{Name: "snowpkg", URL: server.URL}
	index, err := LoadSnowpkgIndex(context.Background(), channel)
	if err != nil {
		t.Fatalf("load snowpkg index: %v", err)
	}
	foo := index.Packages["foo"]["1.0.0"]
	if foo.Dependencies != "bar, baz" {
		t.Fatalf("dependencies = %q, want joined", foo.Dependencies)
	}
	if _, ok := index.Packages["other"]; ok {
		t.Fatal("foreign-arch package was not filtered out")
	}
	if _, ok := index.Packages["anyarch"]; !ok {
		t.Fatal("'all' architecture package missing")
	}
	// Dispatch: LoadRepositoryIndex must reach the snowpkg loader.
	viaDispatch, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{})
	if err != nil {
		t.Fatalf("LoadRepositoryIndex snowpkg dispatch: %v", err)
	}
	if _, ok := viaDispatch.Packages["foo"]; !ok {
		t.Fatal("dispatch load missing foo")
	}
}

// The default channel "spkg" dispatches directly to the SPKG loader.
// Its keyring resolution also accepts the previous SPKG channel env name.
func TestSpkgChannelDispatchAndLegacyKeyringEnvFallback(t *testing.T) {
	// snowpkgTestServer sets SNOWMAN_KEYRING_SNOWPKG=spkgTestKeyring.
	server := snowpkgTestServer(t, []snowpkgEntry{snowpkgEntryFor(platform.GOARCH)}, false)
	t.Setenv("SNOWMAN_KEYRING_SPKG", "")
	channel := domain.Channel{Name: "spkg", URL: server.URL}
	if got := ChannelKeyringPath(channel); got != spkgTestKeyring {
		t.Fatalf("ChannelKeyringPath(spkg) with only legacy env = %q, want %q", got, spkgTestKeyring)
	}
	if _, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{}); err != nil {
		t.Fatalf("LoadRepositoryIndex spkg dispatch: %v", err)
	}
	// The new env name wins when both are set.
	t.Setenv("SNOWMAN_KEYRING_SPKG", "/new/spkg.gpg")
	if got := ChannelKeyringPath(channel); got != "/new/spkg.gpg" {
		t.Fatalf("ChannelKeyringPath(spkg) with both env names = %q, want SNOWMAN_KEYRING_SPKG", got)
	}
}

func TestLoadSnowpkgIndexRejectsBadSignature(t *testing.T) {
	server := snowpkgTestServer(t, []snowpkgEntry{snowpkgEntryFor(platform.GOARCH)}, true)
	_, err := LoadSnowpkgIndex(context.Background(), domain.Channel{Name: "snowpkg", URL: server.URL})
	if err == nil || !strings.Contains(err.Error(), "repository_signature") && !strings.Contains(fmt.Sprint(err), "signature") {
		t.Fatalf("bad-signature load error = %v, want repository_signature", err)
	}
}

func TestLoadSnowpkgIndexDuplicateConflictAndUnsupportedArch(t *testing.T) {
	conflicting := snowpkgEntryFor(platform.GOARCH)
	conflicting.SHA256 = strings.Repeat("d", 64)
	server := snowpkgTestServer(t, []snowpkgEntry{snowpkgEntryFor(platform.GOARCH), conflicting}, false)
	_, err := LoadSnowpkgIndex(context.Background(), domain.Channel{Name: "snowpkg", URL: server.URL})
	if err == nil || !strings.Contains(err.Error(), "conflicting duplicate") {
		t.Fatalf("conflicting duplicate error = %v", err)
	}

	// Identical duplicates dedupe silently.
	server2 := snowpkgTestServer(t, []snowpkgEntry{snowpkgEntryFor(platform.GOARCH), snowpkgEntryFor(platform.GOARCH)}, false)
	if _, err := LoadSnowpkgIndex(context.Background(), domain.Channel{Name: "snowpkg", URL: server2.URL}); err != nil {
		t.Fatalf("identical duplicate load: %v", err)
	}

	other := "amd64"
	if platform.GOARCH == "amd64" {
		other = "arm64"
	}
	server3 := snowpkgTestServer(t, []snowpkgEntry{snowpkgEntryFor(other)}, false)
	_, err = LoadSnowpkgIndex(context.Background(), domain.Channel{Name: "snowpkg", URL: server3.URL})
	if err == nil || !strings.Contains(err.Error(), "unsupported_architecture") && !strings.Contains(err.Error(), "no "+platform.GOARCH) {
		t.Fatalf("unsupported-arch error = %v", err)
	}
}
