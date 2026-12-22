package apt

import (
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

func TestParseAPTReleaseAllowsZeroSizeIndexEntries(t *testing.T) {
	// Debian Release/InRelease files legitimately list 0-byte empty index
	// files (e.g. main/i18n/Translation-ml, contrib/Contents-udeb-all).
	const raw = `Origin: Debian
Suite: stable
Codename: trixie
Architectures: all amd64 arm64
Components: main contrib
SHA256:
 e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855        0 main/i18n/Translation-ml
 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef      123 main/binary-arm64/Packages.xz
`
	rel, err := ParseAPTRelease(raw)
	if err != nil {
		t.Fatalf("ParseAPTRelease rejected zero-size index entry: %v", err)
	}
	entry, ok := rel.SHA256["main/i18n/Translation-ml"]
	if !ok {
		t.Fatalf("expected zero-size entry in rel.SHA256")
	}
	if entry.Size != 0 {
		t.Fatalf("expected size 0, got %d", entry.Size)
	}
}

func TestParseAPTReleaseRejectsNegativeSizeIndexEntry(t *testing.T) {
	const raw = `Origin: Debian
Suite: stable
Codename: trixie
Architectures: all arm64
Components: main
SHA256:
 e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855       -1 main/i18n/Translation-ml
`
	if _, err := ParseAPTRelease(raw); err == nil {
		t.Fatal("expected ParseAPTRelease to reject negative-size entry")
	}
}

func TestValidateReleaseFreshnessAllowsDebianStableAgeWithoutValidUntil(t *testing.T) {
	now := time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC)
	rel := Release{
		Date: now.Add(-31 * 24 * time.Hour),
	}
	if err := ValidateReleaseFreshness(rel, now); err != nil {
		t.Fatalf("expected 31-day-old Release without Valid-Until to be accepted: %v", err)
	}
	tooOld := Release{
		Date: now.Add(-181 * 24 * time.Hour),
	}
	if err := ValidateReleaseFreshness(tooOld, now); err == nil {
		t.Fatal("expected Release older than maxAPTReleaseAge to be rejected")
	}
}

func TestMergeAPTEntriesDistinguishesDotAndHyphenPackages(t *testing.T) {
	index := domain.RepositoryIndex{
		Packages: map[string]map[string]domain.RepositoryVersion{},
	}
	entries := []domain.RepositoryVersion{
		{
			Package:      "libjs-leaflet-markercluster",
			Version:      "1.5.3~dfsg-4",
			Architecture: "all",
			File:         "pool/main/l/leaflet-markercluster/libjs-leaflet-markercluster_1.5.3~dfsg-4_all.deb",
			SHA256:       "e896c36213bdc221524e2f961a8ffcc463c834387682690f1ff550a8dc9191c3",
		},
		{
			Package:      "libjs-leaflet.markercluster",
			Version:      "1.5.3~dfsg-4",
			Architecture: "all",
			File:         "pool/main/l/leaflet-markercluster/libjs-leaflet.markercluster_1.5.3~dfsg-4_all.deb",
			SHA256:       "c78fd95a3021ec75a6ee54efdba9585079e01abe82cbaff3fcc82d80682de725",
		},
	}
	if err := mergeAPTEntries(&index, entries, "arm64"); err != nil {
		t.Fatalf("mergeAPTEntries rejected distinct dot/hyphen packages: %v", err)
	}
	if len(index.Packages) != 2 {
		t.Fatalf("expected 2 distinct package keys, got %d: %v", len(index.Packages), index.Packages)
	}
}
