package spkg

import (
	"context"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

// Phase 7 (B8): SelectRepositoryVersionCached must implement the
// documented total order — channel rank (preferred first, then
// configured order), then highest satisfying version, then provider,
// then channel name — independent of map iteration. SPKG/2 carries
// no Provides list; entry.Package is the provider signal for
// virtual index keys.
func solverSelectCache(channels []domain.Channel, indexes map[string]map[string]map[string]domain.RepositoryVersion) map[string]domain.RepositoryIndex {
	cache := map[string]domain.RepositoryIndex{}
	for _, ch := range channels {
		cache[RepositoryIndexCacheKey(ch)] = domain.RepositoryIndex{Packages: indexes[ch.Name]}
	}
	return cache
}

func TestSelectDeterministicChannelOrderThenVersion(t *testing.T) {
	chZ := domain.Channel{Name: "zeta", URL: "https://example.invalid/z"}
	chA := domain.Channel{Name: "alpha", URL: "https://example.invalid/a"}
	indexes := map[string]map[string]map[string]domain.RepositoryVersion{
		"zeta": {
			"pkg": {
				"1.0.0": {Package: "pkg", Version: "1.0.0", File: "zeta-pkg-1.spkg"},
				"2.0.0": {Package: "pkg", Version: "2.0.0", File: "zeta-pkg-2.spkg"},
			},
			"virt": {
				"1.0.0": {Package: "real-provider", Version: "1.0.0", File: "virt-1.spkg"},
			},
		},
		"alpha": {
			"pkg": {
				"1.0.0": {Package: "pkg", Version: "1.0.0", File: "alpha-pkg-1.spkg"},
				"3.0.0": {Package: "pkg", Version: "3.0.0", File: "alpha-pkg-3.spkg"},
			},
		},
	}

	// Repeat: selection must be identical every run (map iteration
	// in the caller/fixtures must not leak into the choice).
	for run := 0; run < 10; run++ {
		// Configured order [zeta, alpha]: first channel wins, and
		// within it the highest satisfying version (2.0.0) — even
		// though alpha has a higher 3.0.0 and an alphabetically
		// earlier name.
		settings := domain.Settings{Channels: []domain.Channel{chZ, chA}}
		repo, _, ver, entry, err := SelectRepositoryVersionCached(context.Background(), settings, "pkg", ">=1.0.0", "", CacheOptions{}, solverSelectCache(settings.Channels, indexes))
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if repo != "zeta" || ver != "2.0.0" || entry.File != "zeta-pkg-2.spkg" {
			t.Fatalf("run %d: got (%s,%s,%s), want (zeta,2.0.0,zeta-pkg-2.spkg) — channel order primary, then highest version", run, repo, ver, entry.File)
		}

		// Permuted configured order flips the documented winner:
		// first channel (now alpha) wins with its highest, 3.0.0.
		settings.Channels = []domain.Channel{chA, chZ}
		repo, _, ver, _, err = SelectRepositoryVersionCached(context.Background(), settings, "pkg", ">=1.0.0", "", CacheOptions{}, solverSelectCache(settings.Channels, indexes))
		if err != nil || repo != "alpha" || ver != "3.0.0" {
			t.Fatalf("run %d permuted: got (%s,%s,%v), want (alpha,3.0.0,nil)", run, repo, ver, err)
		}

		// Explicit preferred channel outranks configured order.
		settings.Channels = []domain.Channel{chZ, chA}
		repo, _, ver, _, err = SelectRepositoryVersionCached(context.Background(), settings, "pkg", ">=1.0.0", "alpha", CacheOptions{}, solverSelectCache(settings.Channels, indexes))
		if err != nil || repo != "alpha" || ver != "3.0.0" {
			t.Fatalf("run %d preferred: got (%s,%s,%v), want (alpha,3.0.0,nil)", run, repo, ver, err)
		}

		// Virtual index key: provider is entry.Package, returned
		// for the caller to resolve by its real name.
		_, _, ver, entry, err = SelectRepositoryVersionCached(context.Background(), settings, "virt", "", "zeta", CacheOptions{}, solverSelectCache(settings.Channels, indexes))
		if err != nil || ver != "1.0.0" || entry.Package != "real-provider" {
			t.Fatalf("run %d virtual: got (ver=%q pkg=%q err=%v), want (1.0.0, real-provider, nil)", run, ver, entry.Package, err)
		}
	}
}
