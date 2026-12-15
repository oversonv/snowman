package version

import "testing"

func FuzzCompareDebianVersionsNoPanic(f *testing.F) {
	f.Add("1.0~rc1-1", "1.0-1")
	f.Add("1:1.0-1", "2.0-1")
	f.Add("", "invalid")
	f.Add("1.0_a-1", "1..0-1")
	f.Add("v1.2", "1:2:3")
	f.Add("1.0é-1", "2:1.0-1:2")
	f.Fuzz(func(t *testing.T, a, b string) {
		_, _ = CompareDebian(a, b)
	})
}
