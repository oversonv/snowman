package apt

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

// signArmoredAPTTestRelease produces an armored detached signature
// (Release.asc style) using the shared ephemeral test key.
func signArmoredAPTTestRelease(t *testing.T, release []byte) []byte {
	t.Helper()
	// Warm up shared key generation (also skips when gpg/gpgv unavailable).
	_ = signAPTTestRelease(t, []byte("warmup"))
	aptTestSignMu.Lock()
	defer aptTestSignMu.Unlock()
	seq := atomic.AddInt64(&aptTestSignSeq, 1)
	releasePath := filepath.Join(aptTestKeyHome, fmt.Sprintf("ReleaseAsc-%d", seq))
	sigPath := filepath.Join(aptTestKeyHome, fmt.Sprintf("ReleaseAsc-%d.asc", seq))
	if err := os.WriteFile(releasePath, release, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(aptTestKeyGPG, "--batch", "--yes", "--homedir", aptTestKeyHome, "--armor", "--detach-sign", "--output", sigPath, releasePath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("armored sign: %v: %s", err, out)
	}
	sig, err := os.ReadFile(sigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sig), "BEGIN PGP SIGNATURE") {
		t.Fatalf("expected armored signature, got %q", sig)
	}
	return sig
}

func int09PackagesRaw(arch string) []byte {
	return []byte(fmt.Sprintf("Package: demo\nVersion: 1.0-1\nArchitecture: %s\nFilename: pool/demo.deb\nSize: 10\nSHA256: %s\n", arch, strings.Repeat("a", 64)))
}

// SHA512-only Release must verify (stronger than SHA256); MD5/SHA1-only must not.
func TestINT09SHA512OnlyReleaseAccepted(t *testing.T) {
	arch := "aarch64"
	compressed := gzipBytes(t, int09PackagesRaw(arch))
	sum512 := sha512.Sum512(compressed)
	release := fmt.Sprintf("Suite: stable\nCodename: stable\nDate: %s\nArchitectures: %s\nComponents: main\nSHA512:\n %s %d main/binary-%s/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), arch, hex.EncodeToString(sum512[:]), len(compressed), arch)
	sig := signAPTTestRelease(t, []byte(release))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/Release":
			_, _ = w.Write([]byte(release))
		case "/dists/stable/Release.gpg":
			_, _ = w.Write(sig)
		case "/dists/stable/main/binary-" + arch + "/Packages.gz":
			_, _ = w.Write(compressed)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ch := domain.Channel{Name: "termux", URL: server.URL, Distribution: "stable", Component: "main", Architecture: arch}
	cacheDir := t.TempDir()
	index, err := LoadRepositoryIndex(context.Background(), ch, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("SHA512-only Release rejected: %v", err)
	}
	if _, ok := index.Packages["demo"]; !ok {
		t.Fatalf("demo not in SHA512-verified index: %#v", index.Packages)
	}
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, ch); !ok {
		t.Fatal("SHA512-only index did not round-trip through verified disk cache")
	}
}

func TestINT09WeakHashOnlyReleaseRejected(t *testing.T) {
	for _, tc := range []struct{ field, digest string }{
		{"MD5Sum", strings.Repeat("a", 32)},
		{"SHA1", strings.Repeat("a", 40)},
	} {
		release := fmt.Sprintf("Date: %s\nArchitectures: aarch64\nComponents: main\n%s:\n %s 999 main/binary-aarch64/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), tc.field, tc.digest)
		if _, err := ParseAPTRelease(release); err == nil {
			t.Errorf("%s-only Release accepted; weak hash must never be sole integrity", tc.field)
		}
	}
}

func TestINT09SuiteCodenameCheck(t *testing.T) {
	// Parse exposes Suite/Codename.
	rel, err := ParseAPTRelease(fmt.Sprintf("Suite: stable\nCodename: bookworm\nDate: %s\nArchitectures: aarch64\nComponents: main\nSHA256:\n %s 999 main/binary-aarch64/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), strings.Repeat("c", 64)))
	if err != nil {
		t.Fatal(err)
	}
	if rel.Suite != "stable" || rel.Codename != "bookworm" {
		t.Fatalf("Suite/Codename not parsed: %#v", rel)
	}
	if err := validateReleaseSuite(rel, "stable"); err != nil {
		t.Fatalf("Suite match rejected: %v", err)
	}
	if err := validateReleaseSuite(rel, "bookworm"); err != nil {
		t.Fatalf("Codename match rejected: %v", err)
	}
	if err := validateReleaseSuite(rel, "sid"); err == nil {
		t.Fatal("cross-suite Release accepted (neither Suite nor Codename matches distribution)")
	}
	// Absent fields: accept for back-compat.
	absent := rel
	absent.Suite, absent.Codename = "", ""
	if err := validateReleaseSuite(absent, "anything"); err != nil {
		t.Fatalf("Release without Suite/Codename rejected: %v", err)
	}
	// End-to-end: signed Release for another suite served at requested path rejected.
	arch := "aarch64"
	compressed := gzipBytes(t, int09PackagesRaw(arch))
	sum := sha256Of(compressed)
	release := fmt.Sprintf("Suite: sid\nCodename: sid\nDate: %s\nArchitectures: %s\nComponents: main\nSHA256:\n %s %d main/binary-%s/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), arch, sum, len(compressed), arch)
	sig := signAPTTestRelease(t, []byte(release))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/Release":
			_, _ = w.Write([]byte(release))
		case "/dists/stable/Release.gpg":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	_, err = LoadAPTIndex(context.Background(), domain.Channel{Name: "termux", URL: server.URL, Distribution: "stable", Component: "main", Architecture: arch})
	if err == nil || !strings.Contains(err.Error(), "suite") && !strings.Contains(err.Error(), "Suite") {
		t.Fatalf("cross-suite signed Release accepted, err=%v", err)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sha256Of(b []byte) string { return sha256Hex(b) }

func TestINT09ReleaseAscOnly(t *testing.T) {
	arch := "aarch64"
	compressed := gzipBytes(t, int09PackagesRaw(arch))
	sum := sha256Hex(compressed)
	release := fmt.Sprintf("Suite: stable\nDate: %s\nArchitectures: %s\nComponents: main\nSHA256:\n %s %d main/binary-%s/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), arch, sum, len(compressed), arch)
	asc := signArmoredAPTTestRelease(t, []byte(release))
	// Direct: gpgv verify path works for armored detached sig (VALIDSIG).
	ch := domain.Channel{Name: "termux", Distribution: "stable", Component: "main", Architecture: arch}
	if err := VerifyAPTReleaseSignature(context.Background(), []byte(release), asc, ch); err != nil {
		t.Fatalf("armored detached signature not verified by gpgv path: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/Release":
			_, _ = w.Write([]byte(release))
		case "/dists/stable/Release.asc":
			_, _ = w.Write(asc)
		case "/dists/stable/main/binary-" + arch + "/Packages.gz":
			_, _ = w.Write(compressed)
		default:
			http.NotFound(w, r) // Release.gpg intentionally absent
		}
	}))
	defer server.Close()
	ch.URL = server.URL
	cacheDir := t.TempDir()
	index, err := LoadRepositoryIndex(context.Background(), ch, CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("Release.asc-only repo rejected: %v", err)
	}
	if _, ok := index.Packages["demo"]; !ok {
		t.Fatal("demo missing from .asc-verified index")
	}
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, ch); !ok {
		t.Fatal(".asc-verified index did not round-trip through disk cache")
	}
}

func TestINT09EncodedFilenames(t *testing.T) {
	base := "https://example.test/apt/repo"
	got, err := ResolveRepositoryFile(base, "pool/main/d/demo/my%20pkg_1.0_amd64.deb")
	if err != nil {
		t.Fatalf("%%20 filename rejected: %v", err)
	}
	if got != base+"/pool/main/d/demo/my%20pkg_1.0_amd64.deb" {
		t.Fatalf("resolved = %q", got)
	}
	// '+' in a path segment is literal plus, not space.
	got, err = ResolveRepositoryFile(base, "pool/a+b.deb")
	if err != nil || got != base+"/pool/a+b.deb" {
		t.Fatalf("+ filename: %q %v", got, err)
	}
	// Non-ASCII raw filename resolves to percent-encoded URL.
	got, err = ResolveRepositoryFile(base, "pool/café.deb")
	if err != nil || got != base+"/pool/caf%C3%A9.deb" {
		t.Fatalf("non-ASCII filename: %q %v", got, err)
	}
	for _, bad := range []string{
		"pool/a%2Fb.deb",           // encoded separator must not become '/'
		"pool/%2e%2e/evil.deb",     // encoded dotdot
		"pool/%2E%2E%2Fevil.deb",   // encoded ../
		"pool/%00.deb",             // control
		"pool/%zz.deb",             // invalid escape
		"pool/%5cevil.deb",         // encoded backslash
		"../evil.deb",              // plain traversal
		"pool/main/../../evil.deb", // plain traversal mid-path
		"pool//double.deb",         // empty segment
		"pool/./x.deb",             // dot segment
		"https://evil.test/x.deb",  // absolute
		"pool/a.deb?query=1",       // query smuggling
		"pool/a.deb#frag",          // fragment
	} {
		if _, err := ResolveRepositoryFile(base, bad); err == nil {
			t.Errorf("unsafe/encoded filename accepted: %q", bad)
		}
	}
	// End-to-end fetch of the resolved URL from a server serving decoded path.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pool/main/d/demo/my pkg_1.0_amd64.deb" {
			_, _ = w.Write([]byte("payload"))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	resolved, err := ResolveRepositoryFile(server.URL, "pool/main/d/demo/my%20pkg_1.0_amd64.deb")
	if err != nil {
		t.Fatal(err)
	}
	data, err := FetchBytesLimited(context.Background(), resolved, 1024)
	if err != nil || string(data) != "payload" {
		t.Fatalf("fetch resolved %%20 URL: %q %v", data, err)
	}
	// Packages parsing: encoded filename kept raw; separator-smuggling stanza skipped.
	index := "Package: enc\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/main/d/demo/my%20pkg_1.0_amd64.deb\nSize: 10\nSHA256: " + strings.Repeat("a", 64) + "\n\n" +
		"Package: smuggle\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/a%2Fb.deb\nSize: 10\nSHA256: " + strings.Repeat("b", 64) + "\n"
	entries, skipped, err := ParseAPTPackagesWithSkipped([]byte(index))
	if err != nil {
		t.Fatalf("encoded Filename index parse: %v", err)
	}
	if len(entries) != 1 || entries[0].File != "pool/main/d/demo/my%20pkg_1.0_amd64.deb" {
		t.Fatalf("entries=%#v skipped=%v", entries, skipped)
	}
}

func TestINT09BadStanzasSkippedNotFatal(t *testing.T) {
	good := "Package: good\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/good.deb\nSize: 10\nSHA256: " + strings.Repeat("a", 64) + "\n"
	bads := []string{
		"Package: badsize\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/bad.deb\nSize: 0\nSHA256: " + strings.Repeat("b", 64) + "\n",
		"Package: badsha\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/bad.deb\nSize: 10\nSHA256: xyz\n",
		"Package: badarch\nVersion: 1.0-1\nArchitecture: BAD ARCH\nFilename: pool/bad.deb\nSize: 10\nSHA256: " + strings.Repeat("c", 64) + "\n",
		"Package: badfile\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: ../evil.deb\nSize: 10\nSHA256: " + strings.Repeat("d", 64) + "\n",
	}
	index := good + "\n" + strings.Join(bads, "\n")
	entries, skipped, err := ParseAPTPackagesWithSkipped([]byte(index))
	if err != nil {
		t.Fatalf("one bad stanza DoSed whole index: %v", err)
	}
	if len(entries) != 1 || entries[0].Package != "good" {
		t.Fatalf("entries=%#v skipped=%v", entries, skipped)
	}
	if len(skipped) != 4 {
		t.Fatalf("skipped=%v want 4", skipped)
	}
}

func TestINT09DotDistributionRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()
	for _, dist := range []string{".", ".."} {
		_, err := LoadAPTIndex(context.Background(), domain.Channel{Name: "termux", URL: server.URL, Distribution: dist, Component: "main", Architecture: "aarch64"})
		if !isApplicationError(err, "invalid_repository") {
			t.Errorf("Distribution %q: err=%v want invalid_repository", dist, err)
		}
	}
}
