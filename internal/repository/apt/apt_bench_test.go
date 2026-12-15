package apt

import (
	"fmt"
	"strings"
	"testing"
)

// benchParseSink prevents the compiler from discarding parse results.
var benchParseSink any

// BenchmarkParseAPTPackages measures the single-pass Packages parser
// (PERF Lane A / P1-2) on a synthetic multi-MB index of ~20k stanzas.
func BenchmarkParseAPTPackages(b *testing.B) {
	sha := strings.Repeat("a", 64)
	var sb strings.Builder
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&sb, "Package: pkg-%05d\nVersion: 1.2.3-%d\nArchitecture: aarch64\n", i, i%7)
		fmt.Fprintf(&sb, "Filename: pool/main/p/pkg/pkg-%05d_1.2.3_aarch64.deb\nSize: %d\nSHA256: %s\n", i, 1000+i, sha)
		sb.WriteString("Depends: libc, libfoo (>= 1.0), bar\n")
		sb.WriteString("Provides: virt-pkg = 1.2.3\n")
		sb.WriteString("Description: synthetic package number five digits\n extended description line for continuation parsing\n")
		sb.WriteString("Maintainer: bench <bench@example.invalid>\n\n")
	}
	raw := []byte(sb.String())
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		entries, err := ParseAPTPackages(raw)
		if err != nil {
			b.Fatal(err)
		}
		benchParseSink = entries
	}
}
