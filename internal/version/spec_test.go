package version

import "testing"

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
