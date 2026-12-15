package cli

import (
	"bytes"
	"compress/gzip"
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
)

// NOTE: duplicated from internal/repository/apt test fixtures; package apt
// white-box test helpers are not visible to CLI integration tests.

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
	for _, channel := range []string{"TERMUX", "MAIN", "FIXTURE", "FIRST", "SECOND", "MODIFIED", "OFFLINE", "ROOT", "X11", "UNSIGNED", "XZ"} {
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
