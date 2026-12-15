package apt

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
)

func containsStringValue(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

var (
	aptTestKeyOnce sync.Once
	aptTestKeyGPG  string
	aptTestKeyHome string
	aptTestKeyring string
	aptTestKeyErr  error
	aptTestSignMu  sync.Mutex
	aptTestSignSeq int64
)

func signAPTTestRelease(t *testing.T, release []byte) []byte {
	t.Helper()
	gpg, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg is unavailable; signed APT fixture tests skipped")
	}
	gpgv, err := exec.LookPath("gpgv")
	if err != nil {
		t.Skip("gpgv is unavailable; signed APT fixture tests skipped")
	}
	_ = gpgv
	aptTestKeyOnce.Do(func() {
		aptTestKeyGPG = gpg
		home, mkErr := os.MkdirTemp("", "snowman-apt-test-key-")
		if mkErr != nil {
			aptTestKeyErr = mkErr
			return
		}
		aptTestKeyHome = home
		generate := exec.Command(gpg, "--batch", "--homedir", home, "--passphrase", "", "--quick-generate-key", "Snowman APT Test <snowman-test@example.invalid>", "ed25519", "sign", "0")
		if output, genErr := generate.CombinedOutput(); genErr != nil {
			aptTestKeyErr = fmt.Errorf("generate ephemeral APT signing key: %v: %s", genErr, output)
			return
		}
		publicKey, expErr := exec.Command(gpg, "--batch", "--homedir", home, "--export").Output()
		if expErr != nil {
			aptTestKeyErr = fmt.Errorf("export ephemeral APT test key: %v", expErr)
			return
		}
		keyring := filepath.Join(home, "test-keyring.gpg")
		if writeErr := os.WriteFile(keyring, publicKey, 0o600); writeErr != nil {
			aptTestKeyErr = writeErr
			return
		}
		aptTestKeyring = keyring
	})
	if aptTestKeyErr != nil {
		t.Fatal(aptTestKeyErr)
	}
	for _, channel := range []string{"TERMUX", "MAIN", "FIRST", "SECOND", "MODIFIED", "OFFLINE", "ROOT", "X11", "UNSIGNED", "XZ", "ZSTD", "BYHASH"} {
		t.Setenv("SNOWMAN_KEYRING_"+channel, aptTestKeyring)
	}
	aptTestSignMu.Lock()
	defer aptTestSignMu.Unlock()
	seq := atomic.AddInt64(&aptTestSignSeq, 1)
	releasePath := filepath.Join(aptTestKeyHome, fmt.Sprintf("Release-%d", seq))
	signaturePath := filepath.Join(aptTestKeyHome, fmt.Sprintf("Release-%d.gpg", seq))
	if err := os.WriteFile(releasePath, release, 0o600); err != nil {
		t.Fatal(err)
	}
	sign := exec.Command(aptTestKeyGPG, "--batch", "--yes", "--homedir", aptTestKeyHome, "--detach-sign", "--output", signaturePath, releasePath)
	if output, err := sign.CombinedOutput(); err != nil {
		t.Fatalf("sign APT Release fixture: %v: %s", err, output)
	}
	signature, err := os.ReadFile(signaturePath)
	if err != nil {
		t.Fatal(err)
	}
	return signature
}
func testAPTRepository(t *testing.T, architecture string, packages []string) *httptest.Server {
	t.Helper()
	packagesRaw := []byte(strings.Join(packages, "\n\n") + "\n")
	compressed := gzipBytes(t, packagesRaw)
	sum := sha256.Sum256(compressed)
	release := fmt.Sprintf("Origin: Termux\nLabel: Termux\nSuite: stable\nCodename: stable\nDate: %s\nArchitectures: aarch64 arm i686 x86_64 amd64 arm64 i386\nComponents: main\nSHA256:\n %s %d main/binary-%s/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), hex.EncodeToString(sum[:]), len(compressed), architecture)
	signature := signAPTTestRelease(t, []byte(release))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apt/termux-main/dists/stable/Release":
			_, _ = w.Write([]byte(release))
		case "/apt/termux-main/dists/stable/Release.gpg":
			_, _ = w.Write(signature)
		case "/apt/termux-main/dists/stable/main/binary-" + architecture + "/Packages.gz":
			_, _ = w.Write(compressed)
		default:
			http.NotFound(w, r)
		}
	}))
	return server
}
func TestParseAPTReleaseAndPackages(t *testing.T) {
	index := "Package: demo\nVersion: 1:2.0~rc1-3\nArchitecture: aarch64\nFilename: pool/main/d/demo/demo_2.0~rc1-3_aarch64.deb\nSize: 12345\nSHA256: " + strings.Repeat("a", 64) + "\nDepends: bash (>= 5.2), coreutils | busybox\nDescription: demo utility\n long description\n\nPackage: data-only\nVersion: 1.0-1\nArchitecture: all\nFilename: pool/main/d/data-only_1.0-1_all.deb\nSize: 2048\nSHA256: " + strings.Repeat("b", 64) + "\n"
	entries, err := ParseAPTPackages([]byte(index))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected two Packages entries, got %d", len(entries))
	}
	if entries[0].Package != "demo" || entries[0].Version != "1:2.0~rc1-3" || entries[0].Architecture != "aarch64" || entries[0].Size != 12345 {
		t.Fatalf("unexpected APT package entry: %#v", entries[0])
	}
	if got, want := entries[0].Dependencies, "bash (>= 5.2), coreutils | busybox"; got != want {
		t.Fatalf("Depends metadata = %q, want %q", got, want)
	}
	releaseRaw := fmt.Sprintf("Suite: stable\nArchitectures: aarch64 arm\nComponents: main\nSHA256:\n %s 999 main/binary-aarch64/Packages.gz\n", strings.Repeat("c", 64))
	release, err := ParseAPTRelease(releaseRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !containsStringValue(release.Architectures, "aarch64") || !containsStringValue(release.Components, "main") {
		t.Fatalf("Release metadata fields were not parsed: %#v", release)
	}
}
func TestParseAPTPackagesSkipsInvalidVersionStanza(t *testing.T) {
	stanza := func(pkg, ver, sha string) string {
		return "Package: " + pkg + "\nVersion: " + ver + "\nArchitecture: aarch64\nFilename: pool/" + pkg + ".deb\nSize: 100\nSHA256: " + sha + "\n"
	}
	index := stanza("good", "1.0-1", strings.Repeat("a", 64)) + "\n" +
		stanza("bad-version", "1.0-", strings.Repeat("b", 64)) + "\n" +
		stanza("lenient", "1.0_a-1", strings.Repeat("c", 64)) + "\n" +
		stanza("bad-epoch", "a:1.0", strings.Repeat("d", 64)) + "\n" +
		stanza("good-two", "1..0-1", strings.Repeat("e", 64)) + "\n"
	entries, skipped, err := ParseAPTPackagesWithSkipped([]byte(index))
	if err != nil {
		t.Fatalf("one bad-version stanza must not fail the index: %v", err)
	}
	if len(entries) != 3 || entries[0].Package != "good" || entries[1].Package != "lenient" || entries[1].Version != "1.0_a-1" || entries[2].Package != "good-two" {
		t.Fatalf("entries = %#v, want good/lenient/good-two", entries)
	}
	if len(skipped) != 2 || skipped[0] != `"bad-version" "1.0-"` || skipped[1] != `"bad-epoch" "a:1.0"` {
		t.Fatalf("skipped = %q, want bad-version and bad-epoch stanzas", skipped)
	}
	// Legacy signature keeps working and also skips (repository.go path).
	legacy, err := ParseAPTPackages([]byte(index))
	if err != nil || len(legacy) != 3 {
		t.Fatalf("ParseAPTPackages = %d entries, %v", len(legacy), err)
	}
}

func TestAPTRepositoryIndexUsesReleaseAndCompressedPackages(t *testing.T) {
	packages := []string{
		"Package: neofetch\nVersion: 7.1.0-1\nArchitecture: all\nFilename: pool/main/n/neofetch/neofetch_7.1.0-1_all.deb\nSize: 500\nSHA256: " + strings.Repeat("a", 64) + "\nDepends: bash",
		"Package: native-tool\nVersion: 2:1.2-4\nArchitecture: aarch64\nFilename: pool/main/n/native-tool/native-tool_1.2-4_aarch64.deb\nSize: 800\nSHA256: " + strings.Repeat("b", 64) + "\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	defer server.Close()
	index, err := LoadRepositoryIndex(context.Background(), domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}, CacheOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !index.Debian || len(index.Packages) != 2 {
		t.Fatalf("unexpected Debian repository index: %#v", index)
	}
	if entry, version, ok := LatestRepositoryVersion(index.Packages["native-tool"]); !ok || version != "2:1.2-4" || !entry.Debian {
		t.Fatalf("latest Debian version selection failed: %#v %q %v", entry, version, ok)
	}
	if entry, version, ok := LatestRepositoryVersion(index.Packages["neofetch"]); !ok || version != "7.1.0-1" || entry.Architecture != "all" {
		t.Fatalf("Architecture: all package was not indexed: %#v %q %v", entry, version, ok)
	}
}
func TestRepositorySelectionDistinguishesFailureFromAbsence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "repository unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	channel := domain.Channel{Name: "offline", URL: server.URL}
	settings := domain.Settings{Channels: []domain.Channel{channel}}
	_, _, _, _, err := SelectRepositoryVersionCached(context.Background(), settings, "missing", ">=1.0.0", "", CacheOptions{}, nil)
	if !isApplicationError(err, "http_error") {
		t.Fatalf("all-index failure should retain repository error, got %v", err)
	}
	cache := map[string]domain.RepositoryIndex{RepositoryIndexCacheKey(channel): {Packages: map[string]map[string]domain.RepositoryVersion{}}}
	_, _, _, _, err = SelectRepositoryVersionCached(context.Background(), settings, "missing", ">=1.0.0", "", CacheOptions{}, cache)
	if !isApplicationError(err, "dependency_not_found") {
		t.Fatalf("valid index without package should report absence, got %v", err)
	}
}
func TestAPTRepositoryRejectsCorruptedIndexChecksum(t *testing.T) {
	packagesRaw := []byte("Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/demo.deb\nSize: 100\nSHA256: " + strings.Repeat("a", 64) + "\n")
	compressed := gzipBytes(t, packagesRaw)
	actual := sha256.Sum256(compressed)
	bad := strings.Repeat("f", 64)
	if hex.EncodeToString(actual[:]) == bad {
		t.Fatal("test digest unexpectedly collides")
	}
	release := fmt.Sprintf("Date: %s\nArchitectures: aarch64\nComponents: main\nSHA256:\n %s %d main/binary-aarch64/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), bad, len(compressed))
	signature := signAPTTestRelease(t, []byte(release))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dists/stable/Release" {
			_, _ = w.Write([]byte(release))
			return
		}
		if r.URL.Path == "/dists/stable/Release.gpg" {
			_, _ = w.Write(signature)
			return
		}
		if r.URL.Path == "/dists/stable/main/binary-aarch64/Packages.gz" {
			_, _ = w.Write(compressed)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	_, err := LoadAPTIndex(context.Background(), domain.Channel{Name: "termux", URL: server.URL, Distribution: "stable", Component: "main", Architecture: "aarch64"})
	if !isApplicationError(err, "checksum_mismatch") {
		t.Fatalf("corrupted APT index was not rejected: %v", err)
	}
}
func TestAPTRepositoryRejectsUnsignedRelease(t *testing.T) {
	packages := []byte("Package: demo\\nVersion: 1.0-1\\nArchitecture: aarch64\\nFilename: pool/demo.deb\\nSize: 1\\nSHA256: " + strings.Repeat("a", 64) + "\\n")
	compressed := gzipBytes(t, packages)
	sum := sha256.Sum256(compressed)
	release := fmt.Sprintf("Architectures: aarch64\\nComponents: main\\nSHA256:\\n %s %d main/binary-aarch64/Packages.gz\\n", hex.EncodeToString(sum[:]), len(compressed))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dists/stable/Release" {
			_, _ = w.Write([]byte(release))
			return
		}
		if r.URL.Path == "/dists/stable/main/binary-aarch64/Packages.gz" {
			_, _ = w.Write(compressed)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	_, err := LoadRepositoryIndex(context.Background(), domain.Channel{Name: "unsigned", URL: server.URL, Distribution: "stable", Component: "main", Architecture: "aarch64"}, CacheOptions{})
	if !isApplicationError(err, "repository_signature") {
		t.Fatalf("unsigned APT Release was not rejected: %v", err)
	}
}
func TestAPTRepositoryRejectsModifiedReleaseSignature(t *testing.T) {
	packages := []byte("Package: demo\\nVersion: 1.0-1\\nArchitecture: aarch64\\nFilename: pool/demo.deb\\nSize: 1\\nSHA256: " + strings.Repeat("a", 64) + "\\n")
	compressed := gzipBytes(t, packages)
	sum := sha256.Sum256(compressed)
	release := fmt.Sprintf("Architectures: aarch64\\nComponents: main\\nSHA256:\\n %s %d main/binary-aarch64/Packages.gz\\n", hex.EncodeToString(sum[:]), len(compressed))
	signature := signAPTTestRelease(t, []byte(release))
	modified := []byte(release + "Description: changed after signing\\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/Release":
			_, _ = w.Write(modified)
		case "/dists/stable/Release.gpg":
			_, _ = w.Write(signature)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	_, err := LoadRepositoryIndex(context.Background(), domain.Channel{Name: "modified", URL: server.URL, Distribution: "stable", Component: "main", Architecture: "aarch64"}, CacheOptions{})
	if !isApplicationError(err, "repository_signature") {
		t.Fatalf("modified Release metadata passed signature verification: %v", err)
	}
}
func TestAPTChannelDoesNotFallbackToLegacyIndexJSON(t *testing.T) {
	indexRequested := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.json" {
			indexRequested = true
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	_, err := LoadRepositoryIndex(context.Background(), domain.Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}, CacheOptions{})
	if err == nil {
		t.Fatal("missing APT Release metadata must fail")
	}
	if indexRequested {
		t.Fatal("APT channel incorrectly requested the private index.json format")
	}
}
func TestRepositoryRelativePathRejectsEscapes(t *testing.T) {
	base := "https://packages-cf.termux.dev/apt/termux-main"
	for _, file := range []string{"../evil.deb", "/etc/passwd", "https://evil.example/a.deb", "file:///tmp/a.deb", "pool\\..\\evil.deb"} {
		if _, err := ResolveRepositoryFile(base, file); err == nil {
			t.Errorf("unsafe repository path accepted: %q", file)
		}
	}
	got, err := ResolveRepositoryFile(base, "pool/main/n/neofetch/neofetch.deb")
	if err != nil || got != base+"/pool/main/n/neofetch/neofetch.deb" {
		t.Fatalf("valid repository path did not resolve: %q %v", got, err)
	}
}
func TestAPTRepositoryRejectsCrossOriginRedirect(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("unexpected"))
	}))
	defer foreign.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL+"/Release", http.StatusFound)
	}))
	defer origin.Close()
	if _, err := FetchBytesLimited(context.Background(), origin.URL, 1024); err == nil || !strings.Contains(err.Error(), "cross-origin") {
		t.Fatalf("cross-origin redirect was not rejected: %v", err)
	}
}
func TestAPTRepositoryIndexSupportsXZPackages(t *testing.T) {
	xz, err := exec.LookPath("xz")
	if err != nil {
		t.Skip("xz is unavailable")
	}
	packagesRaw := []byte("Package: xz-demo\nVersion: 1.0-1\nArchitecture: " + platform.DebianArchitecture() + "\nFilename: pool/xz-demo.deb\nSize: 1\nSHA256: " + strings.Repeat("a", 64) + "\n")
	compress := exec.Command(xz, "-c")
	compress.Stdin = bytes.NewReader(packagesRaw)
	compressed, err := compress.Output()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(compressed)
	architecture := platform.DebianArchitecture()
	release := fmt.Sprintf("Date: %s\nArchitectures: %s\nComponents: main\nSHA256:\n %s %d main/binary-%s/Packages.xz\n", time.Now().UTC().Format(time.RFC1123), architecture, hex.EncodeToString(sum[:]), len(compressed), architecture)
	signature := signAPTTestRelease(t, []byte(release))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/Release":
			_, _ = w.Write([]byte(release))
		case "/dists/stable/Release.gpg":
			_, _ = w.Write(signature)
		case "/dists/stable/main/binary-" + architecture + "/Packages.xz":
			_, _ = w.Write(compressed)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	index, err := LoadRepositoryIndex(context.Background(), domain.Channel{Name: "xz", URL: server.URL, Distribution: "stable", Component: "main", Architecture: architecture}, CacheOptions{})
	if err != nil {
		t.Fatalf("xz APT index failed: %v", err)
	}
	if _, ok := index.Packages["xz-demo"]; !ok {
		t.Fatalf("xz APT index package not found: %#v", index.Packages)
	}
}
func zstdBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	tool, err := exec.LookPath("zstd")
	if err != nil {
		t.Skip("zstd is unavailable; zst fixture skipped")
	}
	cmd := exec.Command(tool, "-c", "-q")
	cmd.Stdin = bytes.NewReader(raw)
	compressed, err := cmd.Output()
	if err != nil {
		t.Fatalf("zstd fixture compression: %v", err)
	}
	return compressed
}
func TestAPTRepositoryIndexSupportsZstdPackages(t *testing.T) {
	packagesRaw := []byte("Package: zstd-demo\nVersion: 1.0-1\nArchitecture: " + platform.DebianArchitecture() + "\nFilename: pool/zstd-demo.deb\nSize: 1\nSHA256: " + strings.Repeat("a", 64) + "\n")
	compressed := zstdBytes(t, packagesRaw)
	sum := sha256.Sum256(compressed)
	architecture := platform.DebianArchitecture()
	release := fmt.Sprintf("Date: %s\nArchitectures: %s\nComponents: main\nSHA256:\n %s %d main/binary-%s/Packages.zst\n", time.Now().UTC().Format(time.RFC1123), architecture, hex.EncodeToString(sum[:]), len(compressed), architecture)
	signature := signAPTTestRelease(t, []byte(release))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/Release":
			_, _ = w.Write([]byte(release))
		case "/dists/stable/Release.gpg":
			_, _ = w.Write(signature)
		case "/dists/stable/main/binary-" + architecture + "/Packages.zst":
			_, _ = w.Write(compressed)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	channel := domain.Channel{Name: "zstd", URL: server.URL, Distribution: "stable", Component: "main", Architecture: architecture}
	cacheDir := t.TempDir()
	index, err := LoadRepositoryIndex(context.Background(), channel, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("zstd APT index failed: %v", err)
	}
	if _, ok := index.Packages["zstd-demo"]; !ok {
		t.Fatalf("zstd APT index package not found: %#v", index.Packages)
	}
	// The verified disk cache must round-trip a "zst"-kind index file.
	cached, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel)
	if !ok {
		t.Fatal("zstd APT index did not load from verified disk cache")
	}
	if _, ok := cached.Packages["zstd-demo"]; !ok {
		t.Fatalf("cached zstd APT index package not found: %#v", cached.Packages)
	}
}
func TestDecompressAPTIndexZstdMissingBinary(t *testing.T) {
	raw := []byte("Package: demo\n")
	t.Setenv("PATH", t.TempDir())
	if _, err := decompressAPTIndex(context.Background(), raw, "zst"); err == nil || !strings.Contains(err.Error(), "zstd is required") {
		t.Fatalf("missing zstd binary = %v, want clean 'zstd is required' error", err)
	}
}
func TestParseAPTReleaseAcquireByHash(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{{"yes", true}, {"no", false}, {"", false}} {
		raw := fmt.Sprintf("Architectures: aarch64\nComponents: main\nAcquire-By-Hash: %s\nSHA256:\n %s 999 main/binary-aarch64/Packages.gz\n", tc.value, strings.Repeat("c", 64))
		release, err := ParseAPTRelease(raw)
		if err != nil {
			t.Fatal(err)
		}
		if release.AcquireByHash != tc.want {
			t.Fatalf("Acquire-By-Hash %q parsed as %v, want %v", tc.value, release.AcquireByHash, tc.want)
		}
	}
}
func TestAPTRepositoryIndexByHashFallback(t *testing.T) {
	architecture := platform.DebianArchitecture()
	packagesRaw := []byte("Package: byhash-demo\nVersion: 1.0-1\nArchitecture: " + architecture + "\nFilename: pool/byhash-demo.deb\nSize: 1\nSHA256: " + strings.Repeat("a", 64) + "\n")
	compressed := gzipBytes(t, packagesRaw)
	sum := sha256.Sum256(compressed)
	hash := hex.EncodeToString(sum[:])
	for _, tc := range []struct {
		name       string
		byHashPath string
		acquire    string
	}{
		{name: "dir-local with Acquire-By-Hash yes", byHashPath: "/dists/stable/main/binary-" + architecture + "/by-hash/SHA256/" + hash, acquire: "yes\n"},
		{name: "dist-root with Acquire-By-Hash no", byHashPath: "/dists/stable/by-hash/SHA256/" + hash, acquire: "no\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := fmt.Sprintf("Date: %s\nArchitectures: %s\nComponents: main\nAcquire-By-Hash: %sSHA256:\n %s %d main/binary-%s/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), architecture, tc.acquire, hash, len(compressed), architecture)
			signature := signAPTTestRelease(t, []byte(release))
			byHashPath := tc.byHashPath
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/dists/stable/Release":
					_, _ = w.Write([]byte(release))
				case "/dists/stable/Release.gpg":
					_, _ = w.Write(signature)
				default:
					if r.URL.Path == byHashPath {
						_, _ = w.Write(compressed)
						return
					}
					// Plain Packages.gz path intentionally 404s.
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			index, err := LoadAPTIndex(context.Background(), domain.Channel{Name: "byhash", URL: server.URL, Distribution: "stable", Component: "main", Architecture: architecture})
			if err != nil {
				t.Fatalf("by-hash fallback failed: %v", err)
			}
			if _, ok := index.Packages["byhash-demo"]; !ok {
				t.Fatalf("by-hash APT index package not found: %#v", index.Packages)
			}
		})
	}
}
func TestAPTReleaseFreshnessValidation(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	valid := Release{
		Date:       now.Add(-time.Hour),
		ValidUntil: now.Add(time.Hour),
	}
	if err := ValidateReleaseFreshness(valid, now); err != nil {
		t.Fatalf("valid Release metadata was rejected: %v", err)
	}
	expired := valid
	expired.ValidUntil = now
	if err := ValidateReleaseFreshness(expired, now); err == nil {
		t.Fatal("expired Release metadata was accepted")
	}
	future := valid
	future.Date = now.Add(11 * time.Minute)
	if err := ValidateReleaseFreshness(future, now); err == nil {
		t.Fatal("far-future Release Date was accepted")
	}
	withoutValidity := Release{Date: now.Add(-24 * time.Hour)}
	if err := ValidateReleaseFreshness(withoutValidity, now); err != nil {
		t.Fatalf("Release without optional Valid-Until should remain compatible: %v", err)
	}
}
func TestParseAPTReleaseDateFields(t *testing.T) {
	releaseRaw := fmt.Sprintf("Date: Tue, 25 Nov 2026 11:00:00 UTC\nValid-Until: Tue, 25 Nov 2026 13:00:00 UTC\nArchitectures: aarch64\nComponents: main\nSHA256:\n %s 999 main/binary-aarch64/Packages.gz\n", strings.Repeat("c", 64))
	release, err := ParseAPTRelease(releaseRaw)
	if err != nil {
		t.Fatal(err)
	}
	if release.Date.IsZero() || release.ValidUntil.IsZero() {
		t.Fatalf("Release freshness timestamps were not retained: %#v", release)
	}
}
