package apt

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

// sec04WrongKeyring generates a fresh ephemeral key B and returns a
// keyring file containing only B's public key.
func sec04WrongKeyring(t *testing.T) string {
	t.Helper()
	gpg, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg is unavailable; SEC-04 tests skipped")
	}
	if _, err := exec.LookPath("gpgv"); err != nil {
		t.Skip("gpgv is unavailable; SEC-04 tests skipped")
	}
	// Short path: gpg-agent socket paths must fit sun_path limits
	// (t.TempDir() embeds the long test name and breaks agent startup).
	home, err := os.MkdirTemp("", "sec04-key-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	gen := exec.Command(gpg, "--batch", "--homedir", home, "--passphrase", "", "--quick-generate-key", "Wrong Key <wrong@example.invalid>", "ed25519", "sign", "0")
	if output, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate wrong ephemeral key: %v: %s", err, output)
	}
	pub, err := exec.Command(gpg, "--batch", "--homedir", home, "--export").Output()
	if err != nil {
		t.Fatalf("export wrong ephemeral key: %v", err)
	}
	if len(pub) == 0 {
		t.Fatal("exported wrong key is empty")
	}
	keyring := filepath.Join(t.TempDir(), "wrong-keyring.gpg")
	if err := os.WriteFile(keyring, pub, 0o600); err != nil {
		t.Fatal(err)
	}
	return keyring
}

// SEC-04: a signature from key A must not validate against a channel
// keyring containing only key B, even when A is present in the default
// homedir (GNUPGHOME) pubring. gpgv runs with an explicit --keyring and
// an isolated --homedir, so homedir state must not supply attacker keys.
func TestSEC04WrongKeyRejectedDespiteHomedirKey(t *testing.T) {
	release := []byte("Architectures: aarch64\nComponents: main\nDate: Tue, 15 Dec 2026 00:00:00 UTC\nSHA256:\n")
	signature := signAPTTestRelease(t, release) // signed by key A; also sets aptTestKeyring/aptTestKeyHome
	wrongKeyring := sec04WrongKeyring(t)

	// Attacker key A lives in this homedir's pubring.
	t.Setenv("GNUPGHOME", aptTestKeyHome)
	t.Setenv("SNOWMAN_KEYRING_SEC04WRONG", "")

	wrong := domain.Channel{Name: "sec04wrong", Keyring: wrongKeyring}
	if err := VerifyAPTReleaseSignature(context.Background(), release, signature, wrong); err == nil {
		t.Fatal("signature from key A validated against keyring containing only key B")
	}

	// Positive control: correct keyring still verifies under the same env.
	right := domain.Channel{Name: "sec04wrong", Keyring: aptTestKeyring}
	if err := VerifyAPTReleaseSignature(context.Background(), release, signature, right); err != nil {
		t.Fatalf("signature from key A rejected against its own keyring: %v", err)
	}
}

// SEC-04 (InRelease variant): clearsigned doc from key A must not
// validate against a keyring containing only key B, with A in GNUPGHOME.
// Note: this does not address INT-03's hand-rolled clearsign re-parse;
// it only proves keyring/homedir isolation on the clearsigned path.
func TestSEC04InReleaseWrongKeyRejectedDespiteHomedirKey(t *testing.T) {
	release := []byte("Architectures: aarch64\nComponents: main\nDate: Tue, 15 Dec 2026 00:00:00 UTC\nSHA256:\n")
	_ = signAPTTestRelease(t, release) // initialize ephemeral key A fixture
	wrongKeyring := sec04WrongKeyring(t)

	dir := t.TempDir()
	releasePath := filepath.Join(dir, "Release")
	if err := os.WriteFile(releasePath, release, 0o600); err != nil {
		t.Fatal(err)
	}
	inReleasePath := filepath.Join(dir, "InRelease")
	sign := exec.Command(aptTestKeyGPG, "--batch", "--yes", "--homedir", aptTestKeyHome, "--clearsign", "--output", inReleasePath, releasePath)
	if output, err := sign.CombinedOutput(); err != nil {
		t.Fatalf("clearsign fixture: %v: %s", err, output)
	}
	inRelease, err := os.ReadFile(inReleasePath)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("GNUPGHOME", aptTestKeyHome)
	t.Setenv("SNOWMAN_KEYRING_SEC04WRONG", "")

	wrong := domain.Channel{Name: "sec04wrong", Keyring: wrongKeyring}
	if err := VerifyAPTInReleaseSignature(context.Background(), inRelease, wrong); err == nil {
		t.Fatal("InRelease signature from key A validated against keyring containing only key B")
	}
	right := domain.Channel{Name: "sec04wrong", Keyring: aptTestKeyring}
	if err := VerifyAPTInReleaseSignature(context.Background(), inRelease, right); err != nil {
		t.Fatalf("InRelease signature from key A rejected against its own keyring: %v", err)
	}
}

// SEC-04: with no configured keyring, verification must fail closed
// ("no keyring is configured") rather than falling back to keys in the
// inherited GNUPGHOME/~/.gnupg default homedir.
func TestSEC04MissingKeyringFailsClosedDespiteHomedirKey(t *testing.T) {
	release := []byte("Architectures: aarch64\nComponents: main\n")
	signature := signAPTTestRelease(t, release)
	t.Setenv("GNUPGHOME", aptTestKeyHome)
	t.Setenv("SNOWMAN_KEYRING_SEC04NONE", "")

	channel := domain.Channel{Name: "sec04none"}
	err := VerifyAPTReleaseSignature(context.Background(), release, signature, channel)
	if err == nil || !strings.Contains(err.Error(), "no keyring is configured") {
		t.Fatalf("missing keyring must fail closed, got %v", err)
	}
	err = VerifyAPTInReleaseSignature(context.Background(), []byte("-----BEGIN PGP SIGNED MESSAGE-----\n\nx\n-----BEGIN PGP SIGNATURE-----\ny\n-----END PGP SIGNATURE-----\n"), channel)
	if err == nil || !strings.Contains(err.Error(), "no keyring is configured") {
		t.Fatalf("missing keyring (InRelease) must fail closed, got %v", err)
	}
}

func TestSEC04GPGVHasValidSignature(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   bool
	}{
		{"validsig", "[GNUPG:] VALIDSIG ABCDEF0123456789ABCDEF0123456789ABCDEF01 2026-12-15 1 0 4 0 22 10 00 ABCDEF\n", true},
		{"empty exit-0 shim", "", false},
		{"goodsig only", "[GNUPG:] GOODSIG ABCDEF Key\n", false},
		{"expired key", "[GNUPG:] EXPKEYSIG ABCDEF Key\n[GNUPG:] VALIDSIG ABCDEF 2026-12-15 1\n", false},
		{"revoked key", "[GNUPG:] REVKEYSIG ABCDEF Key\n[GNUPG:] VALIDSIG ABCDEF 2026-12-15 1\n", false},
		{"errsig", "[GNUPG:] ERRSIG ABCDEF 22 10 00 1 9 ABCDEF\n", false},
	}
	for _, tc := range cases {
		if got := gpgvHasValidSignature([]byte(tc.output)); got != tc.want {
			t.Errorf("%s: gpgvHasValidSignature = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSEC04GPGVEnvPinsIsolatedHomedir(t *testing.T) {
	t.Setenv("GNUPGHOME", "/evil/home")
	t.Setenv("LD_PRELOAD", "/evil/preload.so")
	t.Setenv("LD_LIBRARY_PATH", "/keep/lib")
	env := gpgvEnv("/isolated/home")
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "GNUPGHOME=/isolated/home") {
		t.Fatalf("GNUPGHOME not pinned to isolated homedir: %q", joined)
	}
	if strings.Contains(joined, "/evil/home") || strings.Contains(joined, "/evil/preload.so") {
		t.Fatalf("inherited GNUPGHOME/LD_PRELOAD leaked into gpgv env: %q", joined)
	}
	if !strings.Contains(joined, "LD_LIBRARY_PATH=/keep/lib") {
		t.Fatalf("legitimate LD_LIBRARY_PATH dropped: %q", joined)
	}
}
