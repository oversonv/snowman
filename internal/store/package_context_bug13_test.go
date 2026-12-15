package store

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

type cancelAfterReads struct {
	r         io.ReaderAt
	remaining int
	cancel    context.CancelFunc
}

func (c *cancelAfterReads) ReadAt(p []byte, off int64) (int, error) {
	if c.remaining == 0 {
		c.cancel()
	} else {
		c.remaining--
	}
	return c.r.ReadAt(p, off)
}

// BUG-13 sub-claim A: a cancelled context must stop extraction (and
// inspection) instead of running to completion and reporting success.
// Pre-fix these fail: ExtractPackageArchive/InspectPackageArchive accept
// ctx but never consult it in their zip loops.
func TestCancelledContextStopsExtractionBUG13(t *testing.T) {
	manifestTOML := "[package]\nname = \"tool\"\nversion = \"1.0.0\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = []\n"
	payload := make([]byte, 4<<20)
	// Incompressible-ish deterministic payload so the streaming copy
	// performs many reads (a repeated byte would deflate to ~nothing and
	// finish before the cancelling ReaderAt fires).
	rng := rand.New(rand.NewSource(1))
	_, _ = rng.Read(payload)
	sum := sha256.Sum256(payload)
	checksums := fmt.Sprintf("%x  payload/share/big\n", sum)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, content []byte) {
		t.Helper()
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	write("package.toml", []byte(manifestTOML))
	write("checksums.sha256", []byte(checksums))
	write("payload/share/big", payload)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	manifest := domain.PackageManifest{Name: "tool", Version: "1.0.0", Platform: "all", Architecture: "all"}

	// Cancelled before extraction starts: must stop immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dest := filepath.Join(t.TempDir(), "dest")
	if _, err := ExtractPackageArchive(ctx, raw, dest, manifest); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled extraction: err=%v, want context.Canceled", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "payload", "share", "big")); !os.IsNotExist(err) {
		t.Fatalf("pre-cancelled extraction left payload file (stat err=%v)", err)
	}
	// No partial/temp leftovers (.extract-*) anywhere under dest.
	entries, _ := filepath.Glob(filepath.Join(dest, "**", ".extract-*"))
	if len(entries) != 0 {
		t.Fatalf("pre-cancelled extraction left temp leftovers: %v", entries)
	}

	// DeadlineExceeded is preserved the same way.
	dctx, dcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
	defer dcancel()
	if _, err := ExtractPackageArchive(dctx, raw, dest, manifest); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline extraction: err=%v, want context.DeadlineExceeded", err)
	}

	// Inspection is on the same path (per-file hashing loop): a cancelled
	// context must stop it instead of succeeding.
	if _, _, err := InspectPackageArchive(ctx, raw); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled inspection: err=%v, want context.Canceled", err)
	}

	// Mid-entry cancellation: a ReaderAt that cancels ctx after some
	// reads must abort the streaming copy of the big entry and leave no
	// .extract-* temp or partial target behind.
	{
		ctx2, cancel2 := context.WithCancel(context.Background())
		cr := &cancelAfterReads{r: bytes.NewReader(raw), remaining: 25, cancel: cancel2}
		dest2 := filepath.Join(t.TempDir(), "dest")
		if _, err := ExtractPackageArchiveAt(ctx2, cr, int64(len(raw)), dest2, manifest); !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-entry cancel: err=%v, want context.Canceled", err)
		}
		if _, err := os.Stat(filepath.Join(dest2, "payload", "share", "big")); !os.IsNotExist(err) {
			t.Fatalf("mid-entry cancel left partial payload file (stat err=%v)", err)
		}
		leftovers, _ := filepath.Glob(filepath.Join(dest2, "payload", "share", ".extract-*"))
		if len(leftovers) != 0 {
			t.Fatalf("mid-entry cancel left .extract-* temp: %v", leftovers)
		}
	}

	// Sanity: with a live context extraction succeeds (guard against a
	// fix that always fails).
	liveDest := filepath.Join(t.TempDir(), "dest")
	if _, err := ExtractPackageArchive(context.Background(), raw, liveDest, manifest); err != nil {
		t.Fatalf("live extraction failed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(liveDest, "payload", "share", "big")); err != nil || info.Size() != int64(len(payload)) {
		t.Fatalf("live extraction payload wrong: info=%v err=%v", info, err)
	}
}
