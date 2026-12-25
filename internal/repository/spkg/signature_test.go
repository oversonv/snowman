package spkg

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
)

var (
	spkgTestKeyOnce sync.Once
	spkgTestEntity  *openpgp.Entity
	spkgTestKeyring string
	spkgTestKeyErr  error
	spkgTestSignMu  sync.Mutex
	spkgTestSignSeq int
)

// signSPKGTestIndex signs a fixture index in-process with an ephemeral
// go-crypto OpenPGP key (no external gpg binary), and points
// SNOWMAN_KEYRING_SPKG at the exported public keyring.
func signSPKGTestIndex(t *testing.T, index []byte) []byte {
	t.Helper()
	spkgTestKeyOnce.Do(func() {
		entity, err := openpgp.NewEntity("Snowman SPKG Test", "", "snowman-spkg@example.invalid", nil)
		if err != nil {
			spkgTestKeyErr = err
			return
		}
		var publicKey bytes.Buffer
		if err := entity.Serialize(&publicKey); err != nil {
			spkgTestKeyErr = err
			return
		}
		home, err := os.MkdirTemp("", "snowman-spkg-test-key-")
		if err != nil {
			spkgTestKeyErr = err
			return
		}
		keyring := filepath.Join(home, "test-keyring.gpg")
		if err := os.WriteFile(keyring, publicKey.Bytes(), 0o600); err != nil {
			spkgTestKeyErr = err
			return
		}
		spkgTestEntity = entity
		spkgTestKeyring = keyring
	})
	if spkgTestKeyErr != nil {
		t.Fatal(spkgTestKeyErr)
	}
	t.Setenv("SNOWMAN_KEYRING_SPKG", spkgTestKeyring)
	spkgTestSignMu.Lock()
	defer spkgTestSignMu.Unlock()
	spkgTestSignSeq++
	var signature bytes.Buffer
	if err := openpgp.DetachSign(&signature, spkgTestEntity, bytes.NewReader(index), nil); err != nil {
		t.Fatalf("sign SPKG index fixture: %v", err)
	}
	return signature.Bytes()
}
