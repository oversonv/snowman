package deb

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"os"
	"testing"
)

// SEC-08 (converter side): tar modes 04777/02777/01777/0777 must not reach
// the generated zip as setuid/setgid/sticky/other-writable. Setuid-family
// bits are stripped by the &0o777 mask today; other-write is not.
func TestDebConversionStripsDangerousModeBitsSEC08(t *testing.T) {
	control := "Package: sample\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	deb := makeDebFixture(t, control, []debFixtureEntry{
		{Name: "./usr/share/", Mode: 0o2777, Type: tar.TypeDir},
		{Name: "./usr/share/suid", Data: []byte("x"), Mode: 0o4777},
		{Name: "./usr/share/gid", Data: []byte("x"), Mode: 0o2666},
		{Name: "./usr/share/sticky", Data: []byte("x"), Mode: 0o1777},
		{Name: "./usr/share/normal", Data: []byte("x"), Mode: 0o755},
		{Name: "./usr/bin/tool", Data: []byte("x"), Mode: 0o777},
	}, "")
	converted, err := ToZip(context.Background(), deb)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(converted), int64(len(converted)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]os.FileMode{
		"payload/usr/share/":       0o775, // dir: setgid+other-write stripped
		"payload/usr/share/suid":   0o775,
		"payload/usr/share/gid":    0o664,
		"payload/usr/share/sticky": 0o775,
		"payload/usr/share/normal": 0o755, // preserved
		"payload/bin/tool":         0o775, // exec preserved, other-write stripped
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		w, ok := want[f.Name]
		if !ok {
			continue
		}
		seen[f.Name] = true
		mode := f.Mode()
		if mode.Perm() != w {
			t.Errorf("%s: zip perm = %#o (full mode %#o), want %#o", f.Name, mode.Perm(), mode, w)
		}
		if mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			t.Errorf("%s: dangerous bits in zip mode %#o", f.Name, mode)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("converted zip missing %q (files: %v)", name, zr.File)
		}
	}
}
