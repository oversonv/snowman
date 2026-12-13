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
