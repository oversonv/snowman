package deb

import "testing"

func FuzzReadDebArNoPanic(f *testing.F) {
	f.Add([]byte("!<arch>\n"))
	f.Add([]byte("invalid"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		_, _ = ReadDebAr(raw)
	})
}
