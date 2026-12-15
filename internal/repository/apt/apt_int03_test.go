package apt

import (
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
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

// INT-03: the clearsigned payload that snowman parses must be the payload
// gpgv verified, under gpg's own canonicalisation. The fixtures below were
// probed against gpg/gpgv 2.5: several mutations (whitespace-only header
// separator, trailing whitespace, leading garbage, trailing garbage after
// the END line, a missing END line) keep VALIDSIG valid, so any difference
// between gpg's canonical payload and extractClearsignedPayload's output
// is a real parse-vs-verify divergence reachable by a hostile mirror.

const int03SigBlock = "-----BEGIN PGP SIGNATURE-----\n\n" +
	"iJEEARYKADkWIQS+junkjunkjunkjunkjunkjunkjunkjunkjunkjunkjunk\n" +
	"=abcd\n" +
	"-----END PGP SIGNATURE-----\n"

func TestExtractClearsignedPayloadINT03(t *testing.T) {
	payloadHead := "Architectures: aarch64\nComponents: main\n"
	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr string
	}{
		{
			name: "canonical: dash-unescape and trailing-whitespace strip",
			raw: "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" +
				payloadHead +
				"- -dashline   \t\n" +
				"- From foo\n" +
				"- -----BEGIN PGP SIGNATURE-----\n" +
				"SHA256:\n " + strings.Repeat("c", 64) + " 999 main/binary-aarch64/Packages.gz   \n" +
				int03SigBlock,
			want: payloadHead +
				"-dashline\n" +
				"From foo\n" +
				"-----BEGIN PGP SIGNATURE-----\n" +
				"SHA256:\n " + strings.Repeat("c", 64) + " 999 main/binary-aarch64/Packages.gz\n",
		},
		{
			name: "header separator is a space-only line",
			raw: "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n \n" +
				payloadHead + "\n" + "SHA256:\n x 1 y\n" + int03SigBlock,
			want: payloadHead + "\n" + "SHA256:\n x 1 y\n",
		},
		{
			name: "header separator is a tab-only line",
			raw: "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\t\n" +
				payloadHead + int03SigBlock,
			want: payloadHead,
		},
		{
			name: "CRLF document",
			raw: "-----BEGIN PGP SIGNED MESSAGE-----\r\nHash: SHA512\r\n\r\n" +
				"Architectures: aarch64\r\nComponents: main\r\n" +
				strings.ReplaceAll(int03SigBlock, "\n", "\r\n"),
			want: payloadHead,
		},
		{
			name: "armor lines with trailing whitespace",
			raw: "-----BEGIN PGP SIGNED MESSAGE----- \t\nHash: SHA512\n\n" +
				payloadHead +
				"-----BEGIN PGP SIGNATURE-----  \n\nabcd\n-----END PGP SIGNATURE-----\t\n",
			want: payloadHead,
		},
		{
			name:    "leading garbage before header",
			raw:     "garbage\n-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" + payloadHead + int03SigBlock,
			wantErr: "offset 0",
		},
		{
			name:    "leading blank lines before header",
			raw:     "\n\n-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" + payloadHead + int03SigBlock,
			wantErr: "offset 0",
		},
		{
			name:    "duplicate BEGIN PGP SIGNED MESSAGE header",
			raw:     "-----BEGIN PGP SIGNED MESSAGE-----\n-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" + payloadHead + int03SigBlock,
			wantErr: "malformed",
		},
		{
			name:    "duplicate Hash header",
			raw:     "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\nHash: SHA256\n\n" + payloadHead + int03SigBlock,
			wantErr: "duplicate Hash",
		},
		{
			name:    "header continuation line",
			raw:     "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n continued\n\n" + payloadHead + int03SigBlock,
			wantErr: "malformed",
		},
		{
			name:    "missing END line",
			raw:     "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" + payloadHead + "-----BEGIN PGP SIGNATURE-----\n\nabcd\n",
			wantErr: "missing PGP signature end line",
		},
		{
			name:    "trailing garbage after END line",
			raw:     "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" + payloadHead + int03SigBlock + "evil\n",
			wantErr: "trailing data",
		},
		{
			name:    "second signature block after END line",
			raw:     "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" + payloadHead + int03SigBlock + int03SigBlock,
			wantErr: "trailing data",
		},
		{
			name: "only whitespace after END line",
			raw: "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" +
				payloadHead + int03SigBlock + " \t\n\n",
			want: payloadHead,
		},
		{
			name:    "missing signature separator",
			raw:     "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n" + payloadHead + "-----BEGIN PGP SIGNATURE-----\nabcd\n-----END PGP SIGNATURE-----\n",
			wantErr: "missing PGP signature separator",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := extractClearsignedPayload([]byte(tc.raw))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("extractClearsignedPayload err = %v, want substring %q (got %q)", err, tc.wantErr, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("extractClearsignedPayload: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("extractClearsignedPayload = %q, want %q", got, tc.want)
			}
		})
	}
}

// clearsignAPTTestRelease clearsigns payload with the shared ephemeral APT
// test key (initialised via signAPTTestRelease) and returns the InRelease
// document. It skips the test when gpg/gpgv are unavailable.
func clearsignAPTTestRelease(t *testing.T, payload []byte) []byte {
	t.Helper()
	_ = signAPTTestRelease(t, []byte("Architectures: aarch64\n")) // init key + keyring env
	aptTestSignMu.Lock()
	defer aptTestSignMu.Unlock()
	dir := t.TempDir()
	releasePath := filepath.Join(dir, "Release")
	if err := os.WriteFile(releasePath, payload, 0o600); err != nil {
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
	return inRelease
}

// INT-03 proven vector: replacing the blank header-separator line with a
// space-only line keeps the gpgv signature valid (gpg strips trailing
// whitespace, so the separator is still blank), but the old extractor
// searched for a literal "\n\n" and therefore started the payload at the
// next blank line inside the signed payload, silently dropping the signed
// fields before it. The mirrored InRelease must load with the full signed
// Release fields intact.
func TestINT03WhitespaceHeaderSeparatorParsesFullSignedPayload(t *testing.T) {
	packagesRaw := []byte("Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/demo.deb\nSize: 100\nSHA256: " + strings.Repeat("a", 64) + "\n")
	compressed := gzipBytes(t, packagesRaw)
	sum := sha256.Sum256(compressed)
	payload := fmt.Sprintf("Date: %s\nArchitectures: aarch64\nComponents: main\n\nSHA256:\n %s %d main/binary-aarch64/Packages.gz\n",
		time.Now().UTC().Format(time.RFC1123), hex.EncodeToString(sum[:]), len(compressed))
	inRelease := clearsignAPTTestRelease(t, []byte(payload))
	mutated := strings.Replace(string(inRelease), "\n\nDate:", "\n \nDate:", 1)
	if mutated == string(inRelease) {
		t.Fatalf("fixture mutation did not apply:\n%s", inRelease)
	}
	channel := domain.Channel{Name: "termux", Distribution: "stable", Component: "main", Architecture: "aarch64", Keyring: aptTestKeyring}
	// Precondition: gpgv still reports a valid signature over the mutated
	// document, so the divergence is reachable from a hostile mirror.
	if err := VerifyAPTInReleaseSignature(context.Background(), []byte(mutated), channel); err != nil {
		t.Fatalf("mutated InRelease should still verify (VALIDSIG): %v", err)
	}
	extracted, err := extractClearsignedPayload([]byte(mutated))
	if err != nil {
		t.Fatalf("extract mutated InRelease: %v", err)
	}
	if string(extracted) != payload {
		t.Fatalf("extracted payload = %q, want full signed payload %q", extracted, payload)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/InRelease":
			_, _ = w.Write([]byte(mutated))
		case "/dists/stable/main/binary-aarch64/Packages.gz":
			_, _ = w.Write(compressed)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	channel.URL = server.URL
	index, err := LoadAPTIndex(context.Background(), channel)
	if err != nil {
		t.Fatalf("load mutated InRelease: %v", err)
	}
	if _, ok := index.Packages["demo"]; !ok {
		t.Fatalf("package from signed index not loaded: %#v", index.Packages)
	}
}

// INT-03 proven vectors at the gpgv boundary: trailing whitespace added to
// a payload line, leading garbage, trailing garbage after END, and a
// missing END line all keep VALIDSIG valid. Extraction must either return
// gpg's canonical payload (trailing-whitespace case) or reject the
// structurally inexact document (garbage/END cases).
func TestINT03GPGVValidMutations(t *testing.T) {
	payload := []byte("Architectures: aarch64\nComponents: main\nDate: Tue, 15 Dec 2026 00:00:00 UTC\nSHA256:\n " +
		strings.Repeat("c", 64) + " 999 main/binary-aarch64/Packages.gz\n")
	inRelease := clearsignAPTTestRelease(t, payload)
	channel := domain.Channel{Name: "termux", Keyring: aptTestKeyring}
	verify := func(name string, doc []byte) {
		t.Helper()
		if err := VerifyAPTInReleaseSignature(context.Background(), doc, channel); err != nil {
			t.Fatalf("%s: expected VALIDSIG to remain valid, got %v", name, err)
		}
	}

	t.Run("trailing whitespace parses to canonical payload", func(t *testing.T) {
		mutated := strings.Replace(string(inRelease), "Architectures: aarch64\n", "Architectures: aarch64   \t \n", 1)
		if mutated == string(inRelease) {
			t.Fatal("mutation did not apply")
		}
		verify("trailing whitespace", []byte(mutated))
		extracted, err := extractClearsignedPayload([]byte(mutated))
		if err != nil {
			t.Fatal(err)
		}
		if string(extracted) != string(payload) {
			t.Fatalf("extracted = %q, want canonical signed payload %q", extracted, payload)
		}
	})

	for _, tc := range []struct {
		name   string
		mutate func(doc []byte) []byte
	}{
		{"leading garbage", func(doc []byte) []byte { return append([]byte("garbage\n"), doc...) }},
		{"trailing garbage after END", func(doc []byte) []byte { return append(doc, []byte("evil\n")...) }},
		{"missing END line", func(doc []byte) []byte {
			return []byte(strings.Replace(string(doc), "-----END PGP SIGNATURE-----", "", 1))
		}},
	} {
		t.Run(tc.name+" rejected by extractor", func(t *testing.T) {
			mutated := tc.mutate(inRelease)
			verify(tc.name, mutated)
			if _, err := extractClearsignedPayload(mutated); err == nil {
				t.Fatalf("%s: extractor accepted inexact clearsign structure despite VALIDSIG", tc.name)
			}
		})
	}
}
