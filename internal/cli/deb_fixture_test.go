package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os/exec"
	"testing"
)

// NOTE: duplicated from internal/archive/deb test fixtures; package deb
// white-box test helpers are not visible to CLI integration tests.

func containsStringValue(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

type debFixtureEntry struct {
	Name     string
	Data     []byte
	Linkname string
	Mode     int64
	Type     byte
}

func makeTarFixture(t *testing.T, entries []debFixtureEntry, compressed string) []byte {
	t.Helper()
	var tarBuffer bytes.Buffer
	tw := tar.NewWriter(&tarBuffer)
	for _, entry := range entries {
		typeFlag := entry.Type
		if typeFlag == 0 {
			typeFlag = tar.TypeReg
		}
		mode := entry.Mode
		if mode == 0 {
			mode = 0o644
		}
		header := &tar.Header{Name: entry.Name, Mode: mode, Size: int64(len(entry.Data)), Typeflag: typeFlag, Linkname: entry.Linkname, Format: tar.FormatPAX}
		if typeFlag == tar.TypeSymlink || typeFlag == tar.TypeDir {
			header.Size = 0
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		//lint:ignore SA1019 this fixture intentionally writes TypeRegA entries to verify pre-POSIX ('\0') archives are accepted
		if typeFlag == tar.TypeReg || typeFlag == tar.TypeRegA {
			if _, err := tw.Write(entry.Data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	plain := tarBuffer.Bytes()
	if compressed == "" {
		return append([]byte(nil), plain...)
	}
	if compressed == "gz" {
		var out bytes.Buffer
		gz := gzip.NewWriter(&out)
		if _, err := gz.Write(plain); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	if compressed == "xz" {
		tool, err := exec.LookPath("xz")
		if err != nil {
			t.Skip("xz is unavailable; xz fixture skipped")
		}
		cmd := exec.Command(tool, "-c")
		cmd.Stdin = bytes.NewReader(plain)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("xz fixture compression: %v", err)
		}
		return out
	}
	t.Fatalf("unsupported test compression %q", compressed)
	return nil
}
func makeDebFixture(t *testing.T, control string, data []debFixtureEntry, compression string) []byte {
	return makeDebFixtureWithControlEntries(t, control, nil, data, compression)
}
func makeDebFixtureWithControlEntries(t *testing.T, control string, extraControl []debFixtureEntry, data []debFixtureEntry, compression string) []byte {
	t.Helper()
	controlEntries := []debFixtureEntry{{Name: "./control", Data: []byte(control), Mode: 0o644}}
	controlEntries = append(controlEntries, extraControl...)
	controlArchive := makeTarFixture(t, controlEntries, compression)
	dataArchive := makeTarFixture(t, data, compression)
	controlSuffix := ".tar"
	dataSuffix := ".tar"
	if compression == "gz" {
		controlSuffix += ".gz"
		dataSuffix += ".gz"
	} else if compression == "xz" {
		controlSuffix += ".xz"
		dataSuffix += ".xz"
	}
	members := []struct {
		name string
		data []byte
	}{
		{name: "debian-binary", data: []byte("2.0\n")},
		{name: "control" + controlSuffix, data: controlArchive},
		{name: "data" + dataSuffix, data: dataArchive},
	}
	var out bytes.Buffer
	out.WriteString("!<arch>\n")
	for _, member := range members {
		name := member.name + "/"
		if len(name) > 16 {
			t.Fatalf("test ar member name too long: %s", name)
		}
		header := fmt.Sprintf("%-16s%-12s%-6s%-6s%-8s%-10s%s", name, "0", "0", "0", "100644", fmt.Sprint(len(member.data)), "`\n")
		if len(header) != 60 {
			t.Fatalf("invalid ar fixture header length %d", len(header))
		}
		out.WriteString(header)
		out.Write(member.data)
		if len(member.data)%2 != 0 {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}
