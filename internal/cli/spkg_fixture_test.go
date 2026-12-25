package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
)

var (
	spkgFixtureKeyOnce sync.Once
	spkgFixtureEntity  *openpgp.Entity
	spkgFixtureKeyring string
	spkgFixtureErr     error
	spkgFixtureSignMu  sync.Mutex
	spkgFixtureSignSeq int
)

// signSPKGTestIndex signs a fixture index in-process with an ephemeral
// go-crypto OpenPGP key (no external gpg binary), and points the
// SNOWMAN_KEYRING_<CHANNEL> env vars used by fixtures at the exported
// public keyring.
func signSPKGTestIndex(t *testing.T, index []byte) []byte {
	t.Helper()
	spkgFixtureKeyOnce.Do(func() {
		entity, err := openpgp.NewEntity("Snowman SPKG CLI Test", "", "snowman-spkg-cli@example.invalid", nil)
		if err != nil {
			spkgFixtureErr = err
			return
		}
		var publicKey bytes.Buffer
		if err := entity.Serialize(&publicKey); err != nil {
			spkgFixtureErr = err
			return
		}
		home, err := os.MkdirTemp("", "snowman-spkg-cli-test-key-")
		if err != nil {
			spkgFixtureErr = err
			return
		}
		spkgFixtureKeyring = filepath.Join(home, "test-keyring.gpg")
		if err := os.WriteFile(spkgFixtureKeyring, publicKey.Bytes(), 0o600); err != nil {
			spkgFixtureErr = err
			return
		}
		spkgFixtureEntity = entity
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
	var signature bytes.Buffer
	if err := openpgp.DetachSign(&signature, spkgFixtureEntity, bytes.NewReader(index), nil); err != nil {
		t.Fatalf("sign SPKG index fixture: %v", err)
	}
	return signature.Bytes()
}
