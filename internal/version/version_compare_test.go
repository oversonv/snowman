package version

import "testing"

// BUG-01: PEP 440 hyphen-post versions must compare equal to the explicit
// post spelling when the pair is PEP 440 (one side spells post explicitly).
func TestComparePEP440HyphenPostEquality(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0-1", "1.0.post1", 0},
		{"1.0.post1", "1.0-1", 0},
		{"1.0-1", "1.0_post1", 0},
		{"1.0-1", "1.0-post1", 0},
		{"1.0-1", "1.0post1", 0},
		{"1.0-0", "1.0.post0", 0},
		{"1.0-1", "1.0.post2", -1},
		{"1.0-2", "1.0.post1", 1},
		{"1.0-2", "1.0.post2", 0},
	}
	for _, tc := range cases {
		got, err := Compare(tc.a, tc.b)
		if err != nil {
			t.Fatalf("Compare(%q, %q): %v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
		if eq := Equal(tc.a, tc.b); eq != (tc.want == 0) {
			t.Errorf("Equal(%q, %q) = %v, want %v", tc.a, tc.b, eq, tc.want == 0)
		}
	}
}

func TestSatisfiesPEP440HyphenPost(t *testing.T) {
	cases := []struct {
		version, constraints string
		want                 bool
	}{
		{"1.0-1", "==1.0.post1", true},
		{"1.0.post1", "==1.0-1", true},
		{"1.0-1", "==1.0.post2", false},
		{"1.0-1", "!=1.0.post1", false},
		{"1.0-2", ">1.0.post1", true},
		{"1.0-1", ">=1.0.post1", true},
		{"1.0-1", "<=1.0.post1", true},
		{"1.0-1", "<1.0.post1", false},
		{"1.0-2", "==1.0.post2", true},
	}
	for _, tc := range cases {
		got, err := Satisfies(tc.version, tc.constraints)
		if err != nil {
			t.Fatalf("Satisfies(%q, %q): %v", tc.version, tc.constraints, err)
		}
		if got != tc.want {
			t.Errorf("Satisfies(%q, %q) = %v, want %v", tc.version, tc.constraints, got, tc.want)
		}
	}
}

// Pairs with no explicit PEP 440 post marker keep Debian dispatch: the bare
// hyphen form is ambiguous with a Debian revision (see Compare).
func TestCompareDebianDispatchPreservedWithoutExplicitPost(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0-1", "1.0-2", -1},
		{"1.0-2", "1.0-1", 1},
		{"1.0", "1.0-0", 0},
		{"1.0-0", "1.0", 0},
		{"1.0-1", "1.0-0", 1},
		{"1:1.0-1", "2.0-1", 1},
		{"1.0~rc1-1", "1.0-1", -1},
		{"1.0-rc1", "1.0", 1},
		{"1.0+dfsg1-1", "1.0-1", 1},
		{"1.0-1", "1.0-1", 0},
	}
	for _, tc := range cases {
		got, err := Compare(tc.a, tc.b)
		if err != nil {
			t.Fatalf("Compare(%q, %q): %v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Errorf("Compare(%q, %q) = %d, want %d (Debian dispatch)", tc.a, tc.b, got, tc.want)
		}
		// Direct Debian comparison must agree for these pure-Debian pairs.
		deb, err := CompareDebian(tc.a, tc.b)
		if err != nil {
			t.Fatalf("CompareDebian(%q, %q): %v", tc.a, tc.b, err)
		}
		if deb != tc.want {
			t.Errorf("CompareDebian(%q, %q) = %d, want %d", tc.a, tc.b, deb, tc.want)
		}
	}

	// A double post spelling is not valid PEP 440 and stays on Debian.
	if parsePEP440("1.0-1.post1").Valid {
		t.Errorf("parsePEP440(%q) unexpectedly valid", "1.0-1.post1")
	}
	got, err := Compare("1.0-1.post1", "1.0-1")
	if err != nil || got != 1 {
		t.Errorf("Compare(%q, %q) = %d, %v; want 1, nil (Debian fallback)", "1.0-1.post1", "1.0-1", got, err)
	}
	// ">" against a plain release (no explicit post) keeps Debian semantics.
	sat, err := Satisfies("1.0-1", ">1.0")
	if err != nil || !sat {
		t.Errorf("Satisfies(%q, %q) = %v, %v; want true, nil", "1.0-1", ">1.0", sat, err)
	}
}
