package version

import (
	"os/exec"
	"testing"
)

func TestDebianVersionComparatorMatchesDpkg(t *testing.T) {
	dpkg, err := exec.LookPath("dpkg")
	if err != nil {
		t.Skip("dpkg is unavailable; Debian comparator oracle test skipped")
	}
	pairs := []struct {
		a, b string
	}{
		{"1.0~rc1-1", "1.0-1"},
		{"1:1.0-1", "2.0-1"},
		{"1.0-1", "1.0-2"},
		{"1.0", "1.0-0"},
		{"1.01", "1.1"},
		{"1.0+dfsg1-1", "1.0-1"},
		{"1.0-1+b1", "1.0-1"},
		{"1.0-1~deb12u1", "1.0-1"},
		{"2:0.1-1", "1:99.0-1"},
		// Lenient forms dpkg accepts with at most a warning (INT-11).
		{"1.0_a-1", "1.0a-1"},
		{"1..0-1", "1.0-1"},
		{"1.0.-1", "1.0-1"},
		{"v1.2", "1.2"},
		{"1.0é-1", "1.0-1"},
		{"1:2:3", "1:2.4"},
		{"01:1.0", "1:1.0"},
		{"1.0-1_2", "1.0-2"},
		{"~1.0", "1.0"},
		{"1.0-1-2", "1.0-1"},
		{"1.0%1", "1.0"},
		{"2:1.0-1:2", "2:1.0-1"},
		{".1.0", "0.9"},
		{"1.0_2", "1.0"},
		{"é1.0", "0.9"},
	}
	for _, pair := range pairs {
		got, compareErr := CompareDebian(pair.a, pair.b)
		if compareErr != nil {
			t.Fatalf("CompareDebian(%q, %q): %v", pair.a, pair.b, compareErr)
		}
		want := 0
		if err := exec.Command(dpkg, "--compare-versions", pair.a, "lt", pair.b).Run(); err == nil {
			want = -1
		} else if err := exec.Command(dpkg, "--compare-versions", pair.a, "gt", pair.b).Run(); err == nil {
			want = 1
		}
		if got != want {
			t.Errorf("Debian version order differs from dpkg: %q vs %q: got %d, want %d", pair.a, pair.b, got, want)
		}
	}
}

// TestEpochVersionsEndToEnd pins DEP-EPOCH downstream support: epoch
// parsing, epoch-dominant ordering, constraint satisfaction, the strict
// user-spec gate, and exact install-spec lookup for versions such as
// Termux openssl 1:4.1.1.
func TestEpochVersionsEndToEnd(t *testing.T) {
	if got := ParseDebian("1:4.1.1"); !got.Valid || got.Epoch != "1" || got.Upstream != "4.1.1" {
		t.Errorf("ParseDebian(1:4.1.1) = %#v, want valid epoch 1 upstream 4.1.1", got)
	}
	for _, v := range []string{"a:1.0", ":1.0", "1:", "1.0:2"} {
		if got := ParseDebian(v); got.Valid {
			t.Errorf("ParseDebian(%q) valid, want invalid epoch", v)
		}
		if IsValid(v) {
			t.Errorf("IsValid(%q) true, want false for invalid epoch", v)
		}
	}
	if !IsValid("1:4.1.1") {
		t.Error("IsValid(1:4.1.1) = false, want true (strict user-spec gate accepts epoch)")
	}
	order := []struct {
		a, b string
		want int
	}{
		{"1:1.0", "2.0", 1},
		{"2:0.1", "1:9.9", 1},
		{"1:4.1.1", "1:4.1.1", 0},
		{"1:5.0", "1:4.1.1", 1},
		{"4.1.1", "1:4.1.1", -1},
		{"0:4.1.1", "1:4.1.1", -1},
		{"1:4.1.1", "5.0", 1},
	}
	for _, tc := range order {
		if got, err := CompareDebian(tc.a, tc.b); err != nil || got != tc.want {
			t.Errorf("CompareDebian(%q,%q) = %d, %v; want %d", tc.a, tc.b, got, err, tc.want)
		}
		if got, err := Compare(tc.a, tc.b); err != nil || got != tc.want {
			t.Errorf("Compare(%q,%q) = %d, %v; want %d", tc.a, tc.b, got, err, tc.want)
		}
	}
	satisfies := []struct {
		version, constraints string
		want                 bool
	}{
		{"1:4.1.1", ">=1:4.1.1", true},
		{"1:5.0", ">=1:4.1.1", true},
		{"1:4.1.0", ">=1:4.1.1", false},
		{"4.1.1", ">=1:4.1.1", false},
		{"2:0.1", ">=1:4.1.1", true},
		{"1:4.1.1", "==1:4.1.1", true},
		{"1:4.1.1", "<1:5.0", true},
		{"1:5.0", "<1:5.0", false},
	}
	for _, tc := range satisfies {
		got, err := Satisfies(tc.version, tc.constraints)
		if err != nil || got != tc.want {
			t.Errorf("Satisfies(%q,%q) = %v, %v; want %v", tc.version, tc.constraints, got, err, tc.want)
		}
	}
	// Exact install-spec parsing keeps the epoch version verbatim as the
	// index-map key.
	repo, name, ver, err := ParseRepoPackageSpec("termux#openssl#1:4.1.1")
	if err != nil || repo != "termux" || name != "openssl" || ver != "1:4.1.1" {
		t.Errorf("ParseRepoPackageSpec(termux#openssl#1:4.1.1) = %q,%q,%q,%v", repo, name, ver, err)
	}
	index := map[string]string{"1:4.1.1": "pool/openssl.deb"}
	if index[ver] == "" {
		t.Errorf("exact index lookup for epoch version %q missed", ver)
	}
	if _, _, _, err := ParseRepoPackageSpec("termux#openssl#a:4.1.1"); err == nil {
		t.Error("ParseRepoPackageSpec with non-digit epoch accepted, want error")
	}
}

// TestParseDebianDpkgAcceptance pins ParseDebian.Valid to dpkg's hard-error
// boundary (dpkg 1.22 oracle, INT-11): forms dpkg only warns about must be
// accepted for ordering; forms dpkg hard-errors on must stay invalid.
func TestParseDebianDpkgAcceptance(t *testing.T) {
	accepted := []string{
		"1.0-1", "1.0-1-2", "1.0~beta1-1", "1..0", "1..0-1", "1.0.-1", "1.0.",
		"01:1.0", "1:01.0", "00:1", "1:2:3", "1:0:0", "1.0--1", "1.0-+1",
		"1.0-~1", "1~-1", "1.0-1.0-1", "1.0~", "1.0+", "1.0++", "1.-1",
		"v1.2", ".1.0", "~1.0", "_1.0", "é1.0", "1.0é-1", "1.0é", "1.0_a-1",
		"1.0_2", "1.0/1", "1.0%1", "1.0,1", "1.0(1)", "1.0-1_2", "1:2-3:4",
		"2:1.0-1:2", "1::2", "1:2:", "2147483647:1.0",
	}
	for _, v := range accepted {
		if got := ParseDebian(v); !got.Valid {
			t.Errorf("ParseDebian(%q) invalid, dpkg accepts (warning at most)", v)
		}
	}
	rejected := []string{
		"", " 1.0", "1.0 ", "1.0 1", "1 .0", "1.0\t1",
		":1.0", "::", "a:1.0", "1.0:a", "1.0-1:2", // epoch empty / non-numeric
		"1:", "0:", "2147483648:1", "4294967295:1", "99999999999999999999999999:1",
		"1.0-", "1-", "1.0--", "1.0-1-", // revision empty
		"-1.0", "-1", "-", "1:-1", // upstream empty
	}
	for _, v := range rejected {
		if got := ParseDebian(v); got.Valid {
			t.Errorf("ParseDebian(%q) valid (%#v), dpkg hard-errors", v, got)
		}
	}
	// Spot-check split fields for lenient forms.
	if got := ParseDebian("1:2:3"); !got.Valid || got.Epoch != "1" || got.Upstream != "2:3" || got.Revision != "0" {
		t.Errorf("ParseDebian(1:2:3) = %#v", got)
	}
	if got := ParseDebian("2:1.0-1:2"); !got.Valid || got.Upstream != "1.0" || got.Revision != "1:2" {
		t.Errorf("ParseDebian(2:1.0-1:2) = %#v", got)
	}
	if got := ParseDebian("1.0-1-2"); !got.Valid || got.Upstream != "1.0-1" || got.Revision != "2" {
		t.Errorf("ParseDebian(1.0-1-2) = %#v", got)
	}
	// Lenient comparisons are deterministic and antisymmetric (no panic).
	for _, v := range accepted {
		if c, err := CompareDebian(v, v); err != nil || c != 0 {
			t.Errorf("CompareDebian(%q, itself) = %d, %v; want 0, nil", v, c, err)
		}
	}
}
