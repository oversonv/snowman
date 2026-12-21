package cli

import (
	"strings"
	"testing"
)

func TestHasPinnedPrimaryFingerprint(t *testing.T) {
	valid := []byte("pub:-:255:22:76A4DEFDF813BE35::::::scSC:::::ed25519:::0:\nfpr:::::::::" + spkgKeyFingerprint + ":\n")
	if !hasPinnedPrimaryFingerprint(valid) {
		t.Fatal("expected pinned Snowpkg primary fingerprint to be accepted")
	}
	wrong := []byte("pub:-:255:22:76A4DEFDF813BE35::::::scSC:::::ed25519:::0:\nfpr:::::::::0000000000000000000000000000000000000000:\n")
	if hasPinnedPrimaryFingerprint(wrong) {
		t.Fatal("unexpected fingerprint was accepted")
	}
	multiple := append(append([]byte(nil), valid...), valid...)
	if hasPinnedPrimaryFingerprint(multiple) {
		t.Fatal("keyring with multiple primary keys was accepted")
	}
}

func TestSpkgKeyringPath(t *testing.T) {
	linux, err := spkgKeyringPath("/home/user", "", "linux")
	if err != nil || linux != "/home/user/.local/share/snowman/snowpkg.gpg" {
		t.Fatalf("linux keyring path = %q, %v", linux, err)
	}
	android, err := spkgKeyringPath("/home/user", "/data/data/com.termux/files/usr", "android")
	if err != nil || android != "/data/data/com.termux/files/usr/share/snowman/snowpkg.gpg" {
		t.Fatalf("Android keyring path = %q, %v", android, err)
	}
	if _, err := spkgKeyringPath("/home/user", "", "android"); err == nil || !strings.Contains(err.Error(), "PREFIX") {
		t.Fatalf("Android path without PREFIX error = %v", err)
	}
}

func TestSpkgKeyHelpAndCompletion(t *testing.T) {
	definition, ok := resolveHelpCommand([]string{"spkg-key"})
	if !ok || definition.Name != "system spkg-key" {
		t.Fatalf("help definition = %#v, %t", definition, ok)
	}
	found := false
	for _, command := range cliTopLevelCompletionWords() {
		if command == "spkg-key" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("spkg-key is missing from top-level completion")
	}
}
