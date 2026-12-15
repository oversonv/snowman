package version

import (
	"strings"
	"testing"
)

// LEG-03: ParseStoredPackageVersion is strict #-only; the legacy
// name==version form is accepted solely by CanonicalizeStoredSpec at
// ingest-migration boundaries.
func TestParseStoredPackageVersionStrictForm(t *testing.T) {
	name, ver, err := ParseStoredPackageVersion("neofetch#7.1.0")
	if err != nil || name != "neofetch" || ver != "7.1.0" {
		t.Fatalf("ParseStoredPackageVersion(neofetch#7.1.0) = (%q,%q,%v)", name, ver, err)
	}
	for _, spec := range []string{"neofetch==7.1.0", "neofetch==7.1.0==x", "neofetch7.1.0", "neofetch#", "#7.1.0", "neofetch#7.1.0#x", ""} {
		if _, _, err := ParseStoredPackageVersion(spec); err == nil {
			t.Errorf("ParseStoredPackageVersion(%q) unexpectedly succeeded", spec)
		}
	}
}

// PERF-10: the NormalizePackageName fast path must be observationally
// identical to the regexp slow path for canonical and non-canonical
// names, including separator runs and non-ASCII input.
func TestNormalizePackageNameEquivalence(t *testing.T) {
	cases := map[string]string{
		"":                 "",
		"foo":              "foo",
		"foo-bar":          "foo-bar",
		"foo+bar-1":        "foo+bar-1",
		"-":                "-",
		"FooBar":           "foobar",
		"FOO_BAR":          "foo-bar",
		"foo.bar":          "foo-bar",
		"foo..bar":         "foo-bar",
		"foo--bar":         "foo-bar",
		"foo-_._-bar":      "foo-bar",
		"Foo.Bar_Baz--Qux": "foo-bar-baz-qux",
		"ÄBC":              "äbc",
		"fooé":             "fooé",
		"İ":                strings.ToLower("İ"),
	}
	for in, want := range cases {
		if got := NormalizePackageName(in); got != want {
			t.Errorf("NormalizePackageName(%q) = %q, want %q", in, got, want)
		}
	}
	// Consistency: normalising is idempotent.
	for in := range cases {
		once := NormalizePackageName(in)
		if twice := NormalizePackageName(once); twice != once {
			t.Errorf("NormalizePackageName not idempotent for %q: %q -> %q", in, once, twice)
		}
	}
}

func TestCanonicalizeStoredSpecMigratesLegacyForm(t *testing.T) {
	canonical, migrated, err := CanonicalizeStoredSpec("neofetch==7.1.0-1")
	if err != nil || canonical != "neofetch#7.1.0-1" || !migrated {
		t.Fatalf("CanonicalizeStoredSpec(legacy) = (%q,%t,%v)", canonical, migrated, err)
	}
	canonical, migrated, err = CanonicalizeStoredSpec("neofetch#7.1.0-1")
	if err != nil || canonical != "neofetch#7.1.0-1" || migrated {
		t.Fatalf("CanonicalizeStoredSpec(canonical) = (%q,%t,%v)", canonical, migrated, err)
	}
	for _, spec := range []string{"neofetch==7.1.0==x", "neofetch7.1.0", "neofetch#bad version", ""} {
		if _, _, err := CanonicalizeStoredSpec(spec); err == nil {
			t.Errorf("CanonicalizeStoredSpec(%q) unexpectedly succeeded", spec)
		}
	}
}
