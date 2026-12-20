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

func TestParseStoredSpecQualifiedAndLegacy(t *testing.T) {
	ch, name, ver, qualified, err := ParseStoredSpec("termux#uv#0.5.0")
	if err != nil || ch != "termux" || name != "uv" || ver != "0.5.0" || !qualified {
		t.Fatalf("qualified = (%q,%q,%q,%t,%v)", ch, name, ver, qualified, err)
	}
	// Legacy grace form.
	ch, name, ver, qualified, err = ParseStoredSpec("uv#0.5.0")
	if err != nil || ch != "" || name != "uv" || ver != "0.5.0" || qualified {
		t.Fatalf("legacy = (%q,%q,%q,%t,%v)", ch, name, ver, qualified, err)
	}
	// ParseStoredPackageVersion accepts both, discarding qualification.
	if n, v, err := ParseStoredPackageVersion("termux#uv#0.5.0"); err != nil || n != "uv" || v != "0.5.0" {
		t.Fatalf("ParseStoredPackageVersion(qualified) = (%q,%q,%v)", n, v, err)
	}
	for _, spec := range []string{"#uv#0.5.0", "bad chan#uv#0.5.0", "termux##0.5.0", "termux#uv#", "a#b#c#d", "uv==0.5.0", "termux#uv#bad version"} {
		if _, _, _, _, err := ParseStoredSpec(spec); err == nil {
			t.Errorf("ParseStoredSpec(%q) unexpectedly succeeded", spec)
		}
	}
	if got := FormatQualifiedPackageVersion("termux", "uv", "0.5.0"); got != "termux#uv#0.5.0" {
		t.Fatalf("FormatQualifiedPackageVersion = %q", got)
	}
	// Canonicalize: qualified passes through unflagged; == grace unchanged.
	canonical, migrated, err := CanonicalizeStoredSpec("termux#uv#0.5.0")
	if err != nil || canonical != "termux#uv#0.5.0" || migrated {
		t.Fatalf("CanonicalizeStoredSpec(qualified) = (%q,%t,%v)", canonical, migrated, err)
	}
	canonical, migrated, err = CanonicalizeStoredSpec("uv==0.5.0")
	if err != nil || canonical != "uv#0.5.0" || !migrated {
		t.Fatalf("CanonicalizeStoredSpec(==) = (%q,%t,%v)", canonical, migrated, err)
	}
}
