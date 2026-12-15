package apt

import (
	"context"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func versionedProvidesIndex() (domain.Settings, domain.Channel, map[string]domain.RepositoryIndex) {
	channel := domain.Channel{Name: "main", URL: "https://example.invalid/repo"}
	index := domain.RepositoryIndex{
		Debian: true,
		Packages: map[string]map[string]domain.RepositoryVersion{
			"bar": {
				"3.0-1": {Package: "bar", Version: "3.0-1", File: "pool/bar.deb", SHA256: strings.Repeat("a", 64), Provides: "foo (= 1.0)", Debian: true},
			},
			"baz": {
				"1.5-1": {Package: "baz", Version: "1.5-1", File: "pool/baz.deb", SHA256: strings.Repeat("b", 64), Provides: "qux", Debian: true},
			},
		},
	}
	BuildProvidesIndex(&index)
	settings := domain.Settings{Channels: []domain.Channel{channel}}
	cache := map[string]domain.RepositoryIndex{RepositoryIndexCacheKey(channel): index}
	return settings, channel, cache
}

// INT-06: bar's real version is 3.0-1 but it Provides foo (= 1.0).
// Satisfaction of a constraint on the virtual name foo must use the
// provided version (1.0), not bar's own version.
func TestVersionedProvidesSatisfactionUsesProvidedVersion(t *testing.T) {
	cases := []struct {
		name       string
		virtual    string
		constraint string
		wantOK     bool
		wantPkg    string // provider package name when wantOK
	}{
		{"provided 1.0 fails >=2.0 despite provider 3.0", "foo", ">=2.0", false, ""},
		{"provided 1.0 passes <=2.0 despite provider 3.0", "foo", "<=2.0", true, "bar"},
		{"provided 1.0 passes unversioned dep", "foo", "", true, "bar"},
		{"provided 1.0 passes ==1.0", "foo", "==1.0", true, "bar"},
		{"unversioned provides passes unversioned dep", "qux", "", true, "baz"},
		{"unversioned provides does not satisfy versioned dep", "qux", ">=1.0", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, _, cache := versionedProvidesIndex()
			_, _, ver, entry, err := SelectRepositoryVersionCached(context.Background(), settings, tc.virtual, tc.constraint, "", CacheOptions{}, cache)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("Select(%s %q) error: %v, want provider %s", tc.virtual, tc.constraint, err, tc.wantPkg)
				}
				if entry.Package != tc.wantPkg {
					t.Errorf("Select(%s %q) provider = %q (version %q), want %q", tc.virtual, tc.constraint, entry.Package, ver, tc.wantPkg)
				}
			} else if err == nil {
				t.Errorf("Select(%s %q) succeeded with provider version %q entry %#v, want failure", tc.virtual, tc.constraint, ver, entry)
			}
		})
	}
}

// All providers are considered, not just providers[0]: aaa sorts first
// and its real version (9.0) would pass >=2.0, but its provided foo=0.5
// does not; bar provides foo=1.0. Neither satisfies >=2.0, both satisfy
// <=2.0.
func TestVersionedProvidesMultipleProviders(t *testing.T) {
	channel := domain.Channel{Name: "main", URL: "https://example.invalid/repo"}
	index := domain.RepositoryIndex{Debian: true, Packages: map[string]map[string]domain.RepositoryVersion{
		"aaa": {"9.0-1": {Package: "aaa", Version: "9.0-1", SHA256: strings.Repeat("a", 64), Provides: "foo (= 0.5)", Debian: true}},
		"bar": {"3.0-1": {Package: "bar", Version: "3.0-1", SHA256: strings.Repeat("b", 64), Provides: "foo (1.0)", Debian: true}},
	}}
	BuildProvidesIndex(&index)
	settings := domain.Settings{Channels: []domain.Channel{channel}}
	cache := func() map[string]domain.RepositoryIndex {
		return map[string]domain.RepositoryIndex{RepositoryIndexCacheKey(channel): index}
	}
	if _, _, _, _, err := SelectRepositoryVersionCached(context.Background(), settings, "foo", ">=2.0", "", CacheOptions{}, cache()); err == nil {
		t.Fatal("foo >=2.0 unexpectedly satisfied (aaa provides 0.5, bar provides 1.0)")
	}
	_, _, _, entry, err := SelectRepositoryVersionCached(context.Background(), settings, "foo", "<=2.0", "", CacheOptions{}, cache())
	if err != nil {
		t.Fatalf("foo <=2.0 not satisfied by any provider: %v", err)
	}
	if entry.Package != "aaa" && entry.Package != "bar" {
		t.Fatalf("foo <=2.0 selected unexpected provider %q", entry.Package)
	}
}

func TestBuildProvidesIndexRetainsProvidedVersion(t *testing.T) {
	_, _, cache := versionedProvidesIndex()
	var idx domain.RepositoryIndex
	for _, v := range cache {
		idx = v
	}
	if got := idx.ProvidesVersions["foo"]; len(got) != 1 || got[0].Package != "bar" || got[0].Version != "1.0" {
		t.Fatalf("ProvidesVersions[foo] = %#v, want [{bar 1.0}]", got)
	}
	if got := idx.ProvidesVersions["qux"]; len(got) != 1 || got[0].Package != "baz" || got[0].Version != "" {
		t.Fatalf("ProvidesVersions[qux] = %#v, want [{baz \"\"}] (unversioned)", got)
	}
	// Legacy name-only index must remain populated for existing callers.
	if got := idx.Provides["foo"]; len(got) != 1 || got[0] != "bar" {
		t.Fatalf("Provides[foo] = %#v, want [bar]", got)
	}
}
