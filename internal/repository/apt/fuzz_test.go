package apt

import "testing"

func FuzzParseAPTReleaseNoPanic(f *testing.F) {
	f.Add("Architectures: aarch64\nComponents: main\nSHA256:\n")
	f.Add("garbage")
	f.Fuzz(func(t *testing.T, raw string) {
		_, _ = ParseAPTRelease(raw)
	})
}

func FuzzParseAPTPackagesNoPanic(f *testing.F) {
	f.Add([]byte("Package: neofetch\nVersion: 7.1.0-1\nArchitecture: all\nFilename: pool/neofetch.deb\nSize: 1\nSHA256: 0000000000000000000000000000000000000000000000000000000000000000\n"))
	f.Add([]byte("garbage"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		_, _ = ParseAPTPackages(raw)
	})
}
