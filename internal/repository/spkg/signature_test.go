package spkg

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	spkgTestKeyOnce sync.Once
	spkgTestKeyGPG  string
	spkgTestKeyHome string
	spkgTestKeyring string
	spkgTestKeyErr  error
	spkgTestSignMu  sync.Mutex
	spkgTestSignSeq int
)

func signSPKGTestIndex(t *testing.T, index []byte) []byte {
	t.Helper()
	gpg, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg is unavailable; signed SPKG fixture tests skipped")
	}
	if _, err := exec.LookPath("gpgv"); err != nil {
		t.Skip("gpgv is unavailable; signed SPKG fixture tests skipped")
	}
	spkgTestKeyOnce.Do(func() {
		spkgTestKeyGPG = gpg
		home, err := os.MkdirTemp("", "snowman-spkg-test-key-")
		if err != nil {
			spkgTestKeyErr = err
			return
		}
		spkgTestKeyHome = home
		generate := exec.Command(gpg, "--batch", "--homedir", home, "--passphrase", "", "--quick-generate-key", "Snowman SPKG Test <snowman-spkg@example.invalid>", "ed25519", "sign", "0")
		if output, err := generate.CombinedOutput(); err != nil {
			spkgTestKeyErr = fmt.Errorf("generate ephemeral SPKG signing key: %v: %s", err, output)
			return
		}
		publicKey, err := exec.Command(gpg, "--batch", "--homedir", home, "--export").Output()
		if err != nil {
			spkgTestKeyErr = fmt.Errorf("export ephemeral SPKG test key: %w", err)
			return
		}
		keyring := filepath.Join(home, "test-keyring.gpg")
		if err := os.WriteFile(keyring, publicKey, 0o600); err != nil {
			spkgTestKeyErr = err
			return
		}
		spkgTestKeyring = keyring
	})
	if spkgTestKeyErr != nil {
		t.Fatal(spkgTestKeyErr)
	}
	t.Setenv("SNOWMAN_KEYRING_SPKG", spkgTestKeyring)
	spkgTestSignMu.Lock()
	defer spkgTestSignMu.Unlock()
	spkgTestSignSeq++
	indexPath := filepath.Join(spkgTestKeyHome, fmt.Sprintf("index-%d.json", spkgTestSignSeq))
	signaturePath := indexPath + ".sig"
	if err := os.WriteFile(indexPath, index, 0o600); err != nil {
		t.Fatal(err)
	}
	sign := exec.Command(spkgTestKeyGPG, "--batch", "--yes", "--homedir", spkgTestKeyHome, "--detach-sign", "--output", signaturePath, indexPath)
	if output, err := sign.CombinedOutput(); err != nil {
		t.Fatalf("sign SPKG index fixture: %v: %s", err, output)
	}
	signature, err := os.ReadFile(signaturePath)
	if err != nil {
		t.Fatal(err)
	}
	return signature
}
