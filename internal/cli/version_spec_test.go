package cli

import (
	"testing"

	versionpkg "github.com/oversonv/snowman/internal/version"
)

func TestPEP440Ordering(t *testing.T) {
	pairs := [][2]string{
		{"1.9.0", "1.10.0"},
		{"2.0.0.dev1", "2.0.0a1"},
		{"2.0.0a1", "2.0.0b1"},
		{"2.0.0b1", "2.0.0rc1"},
		{"2.0.0rc1", "2.0.0"},
		{"2.0.0", "2.0.1"},
		{"2.0", "1!1.0"},
	}
	for _, pair := range pairs {
		cmp, err := versionpkg.ComparePEP440(pair[0], pair[1])
		if err != nil || cmp >= 0 {
			t.Fatalf("expected %s < %s, cmp=%d err=%v", pair[0], pair[1], cmp, err)
		}
	}
	if cmp, _ := versionpkg.ComparePEP440("1.0", "1.0.0"); cmp != 0 {
		t.Fatalf("release padding should compare equal: %d", cmp)
	}
	for _, invalid := range []string{"", "latest", "1..0", "1.0+K"} {
		if versionpkg.IsValid(invalid) {
			t.Errorf("expected invalid PEP 440 version %q", invalid)
		}
	}
}

func TestPackageSpecValidation(t *testing.T) {
	for _, name := range []string{"demo", "Demo", "my_package", "my.package", "a1"} {
		if !versionpkg.IsValidPackageName(name) {
			t.Errorf("expected valid package name %q", name)
		}
	}
	for _, name := range []string{"", "-demo", "demo-", "demo/name", "démо"} {
		if versionpkg.IsValidPackageName(name) {
			t.Errorf("expected invalid package name %q", name)
		}
	}
	if _, _, _, err := versionpkg.ParseRepoPackageSpec("main#demo"); err == nil {
		t.Fatal("repository install must require an explicit version")
	}
	repo, name, version, err := versionpkg.ParseRepoPackageSpec("main#Demo_Pkg#1.2.3")
	if err != nil || repo != "main" || name != "Demo_Pkg" || version != "1.2.3" {
		t.Fatalf("unexpected parsed spec: %q %q %q err=%v", repo, name, version, err)
	}
}

func TestCompatibleReleaseSpecifier(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"1.4.0", true},
		{"1.9.9", true},
		{"2.0.0", false},
	}
	for _, tc := range cases {
		got, err := versionpkg.Satisfies(tc.version, "~=1.4")
		if err != nil || got != tc.want {
			t.Errorf("versionpkg.Satisfies(%q, ~=1.4) = %v, %v; want %v", tc.version, got, err, tc.want)
		}
	}
	got, err := versionpkg.Satisfies("1.4.5", "~=1.4.5")
	if err != nil || !got {
		t.Fatalf("compatible release with patch component failed: %v %v", got, err)
	}
	got, err = versionpkg.Satisfies("1.5.0", "~=1.4.5")
	if err != nil || got {
		t.Fatalf("compatible release upper bound failed: %v %v", got, err)
	}
}

func TestPEP440WildcardSpecifiers(t *testing.T) {
	cases := []struct {
		version string
		spec    string
		want    bool
	}{
		{"1.2.0", "==1.2.*", true},
		{"1.2.9rc1", "==1.2.*", true},
		{"1.3.0", "==1.2.*", false},
		{"1.3.0", "!=1.2.*", true},
		{"1.2.4", "!=1.2.*", false},
	}
	for _, tc := range cases {
		got, err := versionpkg.Satisfies(tc.version, tc.spec)
		if err != nil || got != tc.want {
			t.Errorf("versionpkg.Satisfies(%q, %q) = %v, %v; want %v", tc.version, tc.spec, got, err, tc.want)
		}
	}
}

func TestPEP440SpecifierEdgeCases(t *testing.T) {
	cases := []struct {
		version string
		spec    string
		want    bool
	}{
		{"1.0+local1", "==1.0", true},
		{"1.0+local1", "==1.0+local1", true},
		{"1.0+local1", "==1.0+local2", false},
		{"1.7.0.post1", ">1.7", false},
		{"1.7.1", ">1.7", true},
		{"1.0rc1", "<1.0", false},
		{"1.0rc1", "<1.0rc2", true},
		{"1.0RC1", "===1.0rc1", true},
		{"1.4.5+build1", "~=1.4.5", true},
	}
	for _, tc := range cases {
		got, err := versionpkg.Satisfies(tc.version, tc.spec)
		if err != nil || got != tc.want {
			t.Errorf("versionpkg.Satisfies(%q, %q) = %v, %v; want %v", tc.version, tc.spec, got, err, tc.want)
		}
	}
	for _, invalid := range []string{" 1.0", "1.0 ", "1.0+local.*"} {
		if versionpkg.IsValid(invalid) {
			t.Errorf("invalid public PEP 440 version accepted: %q", invalid)
		}
	}
}
