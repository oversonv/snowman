package app

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// C-4: convertDebToZip must release the debConvertSem token on every
// path (deferred release immediately after acquire). A checksum-mismatch
// return — one of the former manual-release sites — must leave the
// semaphore empty, and a cancelled acquire must not consume a token.
func TestConvertDebToZipReleasesSemOnError(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "snowman-convert-c4-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()

	debPath := tmpFile.Name() + ".deb"
	if err := os.WriteFile(debPath, []byte("not a deb"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(debPath)

	sem := make(chan struct{}, 1)
	err = convertDebToZip(context.Background(), debPath, strings.Repeat("0", 64), "pkg", "1.0", tmpFile, sem)
	if err == nil {
		t.Fatal("convertDebToZip with wrong digest: want checksum error, got nil")
	}
	select {
	case <-sem:
		t.Fatal("semaphore token still held after convertDebToZip returned")
	default:
	}

	// Cancelled acquire on a full semaphore: returns ctx.Err() promptly
	// and leaves the holder's token untouched.
	sem <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() {
		done <- convertDebToZip(ctx, debPath, strings.Repeat("0", 64), "pkg", "1.0", tmpFile, sem)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled acquire: want ctx error, got nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled acquire did not return promptly")
	}
	if len(sem) != 1 {
		t.Fatalf("semaphore depth = %d after cancelled acquire, want 1 (holder token untouched)", len(sem))
	}
}
