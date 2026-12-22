package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	spkgFixtureKeyOnce sync.Once
	spkgFixtureGPG     string
	spkgFixtureHome    string
	spkgFixtureKeyring string
	spkgFixtureErr     error
	spkgFixtureSignMu  sync.Mutex
	spkgFixtureSignSeq int
)

func signSPKGTestIndex(t *testing.T, index []byte) []byte {
	t.Helper()
	gpg, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg is unavailable; signed SPKG integration fixtures skipped")
	}
	if _, err := exec.LookPath("gpgv"); err != nil {
		t.Skip("gpgv is unavailable; signed SPKG integration fixtures skipped")
	}
	spkgFixtureKeyOnce.Do(func() {
		spkgFixtureGPG = gpg
		home, err := os.MkdirTemp("", "snowman-spkg-cli-test-key-")
		if err != nil {
			spkgFixtureErr = err
			return
		}
		spkgFixtureHome = home
		generate := exec.Command(gpg, "--batch", "--homedir", home, "--passphrase", "", "--quick-generate-key", "Snowman SPKG CLI Test <snowman-spkg-cli@example.invalid>", "ed25519", "sign", "0")
		if output, err := generate.CombinedOutput(); err != nil {
			spkgFixtureErr = fmt.Errorf("generate SPKG test key: %v: %s", err, output)
			return
		}
		publicKey, err := exec.Command(gpg, "--batch", "--homedir", home, "--export").Output()
		if err != nil {
			spkgFixtureErr = fmt.Errorf("export SPKG test key: %w", err)
			return
		}
		spkgFixtureKeyring = filepath.Join(home, "test-keyring.gpg")
		if err := os.WriteFile(spkgFixtureKeyring, publicKey, 0o600); err != nil {
			spkgFixtureErr = err
			return
		}
	})
	if spkgFixtureErr != nil {
		t.Fatal(spkgFixtureErr)
	}
	for _, channel := range []string{"TERMUX", "MAIN", "FIXTURE", "FIRST", "SECOND", "MODIFIED", "OFFLINE", "ROOT", "X11", "UNSIGNED", "XZ", "MINE", "ALT", "SPKG"} {
		t.Setenv("SNOWMAN_KEYRING_"+channel, spkgFixtureKeyring)
	}
	spkgFixtureSignMu.Lock()
	defer spkgFixtureSignMu.Unlock()
	spkgFixtureSignSeq++
	indexPath := filepath.Join(spkgFixtureHome, fmt.Sprintf("index-%d.json", spkgFixtureSignSeq))
	signaturePath := indexPath + ".sig"
	if err := os.WriteFile(indexPath, index, 0o600); err != nil {
		t.Fatal(err)
	}
	sign := exec.Command(spkgFixtureGPG, "--batch", "--yes", "--homedir", spkgFixtureHome, "--detach-sign", "--output", signaturePath, indexPath)
	if output, err := sign.CombinedOutput(); err != nil {
		t.Fatalf("sign SPKG index fixture: %v: %s", err, output)
	}
	signature, err := os.ReadFile(signaturePath)
	if err != nil {
		t.Fatal(err)
	}
	return signature
}
