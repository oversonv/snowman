package deb

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/platform"
)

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
	if compressed == "zst" {
		tool, err := exec.LookPath("zstd")
		if err != nil {
			t.Skip("zstd is unavailable; zst fixture skipped")
		}
		cmd := exec.Command(tool, "-c", "-q")
		cmd.Stdin = bytes.NewReader(plain)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("zstd fixture compression: %v", err)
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
	} else if compression == "zst" {
		controlSuffix += ".zst"
		dataSuffix += ".zst"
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
func TestDebPackageConversionGzipAndXz(t *testing.T) {
	control := "Package: sample\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	for _, compression := range []string{"gz", "xz", "zst"} {
		t.Run(compression, func(t *testing.T) {
			deb := makeDebFixture(t, control, []debFixtureEntry{{Name: "./usr/bin/sample", Data: []byte("#!/bin/sh\nexit 0\n"), Mode: 0o755}}, compression)
			if _, err := ToZip(context.Background(), deb); err != nil {
				t.Fatalf("failed to parse %s-compressed Debian archives: %v", compression, err)
			}
		})
	}
}
func TestDebParserRejectsMalformedArchivesAndTraversal(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte("bad"), []byte("!<arch>\nshort")} {
		if _, err := ToZip(context.Background(), raw); err == nil {
			t.Errorf("malformed ar archive accepted: %q", raw)
		}
	}
	control := "Package: bad\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	deb := makeDebFixture(t, control, []debFixtureEntry{{Name: "./../../outside", Data: []byte("escape")}}, "")
	if _, err := ToZip(context.Background(), deb); err == nil {
		t.Fatal("path traversal in data.tar was accepted")
	}
}
func TestDebParserRejectsDuplicateControlFields(t *testing.T) {
	control := "Package: safe\nPackage: shadow\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	deb := makeDebFixture(t, control, []debFixtureEntry{{Name: "./usr/bin/demo", Data: []byte("x"), Mode: 0o755}}, "")
	if _, err := ToZip(context.Background(), deb); err == nil {
		t.Fatal("duplicate Debian control fields were accepted")
	}
}
func TestDebArRejectsInvalidMemberBounds(t *testing.T) {
	var raw bytes.Buffer
	raw.WriteString("!<arch>\n")
	header := fmt.Sprintf("%-16s%-12s%-6s%-6s%-8s%-10s%s", "debian-binary/", "0", "0", "0", "100644", "999", "`\n")
	raw.WriteString(header)
	raw.WriteString("2.0")
	if _, err := ReadDebAr(raw.Bytes()); err == nil {
		t.Fatal("ar member larger than archive was accepted")
	}
}
func TestDebHardlinkPayloadExceedsSizeLimit(t *testing.T) {
	control := "Package: hardlinker\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	// One 8 MiB regular file plus 65 hardlinks to it: regular bytes alone
	// are far under the 512 MiB cap, but materializing every hardlink as a
	// full copy produces 66*8 MiB = 528 MiB of payload, over the cap.
	const fileSize = 8 << 20
	const numLinks = 65
	entries := []debFixtureEntry{{Name: "./usr/bin/big", Data: bytes.Repeat([]byte{0}, fileSize), Mode: 0o755}}
	for i := 0; i < numLinks; i++ {
		entries = append(entries, debFixtureEntry{
			Name:     fmt.Sprintf("./usr/bin/link%d", i),
			Linkname: "./usr/bin/big",
			Mode:     0o755,
			Type:     tar.TypeLink,
		})
	}
	deb := makeDebFixture(t, control, entries, "")
	var out bytes.Buffer
	err := ToZipToWriter(context.Background(), deb, &out)
	if err == nil {
		// Reproduction evidence: report the inflated logical payload size.
		var logical int64
		if zr, zerr := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len())); zerr == nil {
			for _, f := range zr.File {
				if strings.HasPrefix(f.Name, "payload/") {
					logical += int64(f.UncompressedSize64)
				}
			}
		}
		t.Fatalf("hardlink-inflated payload of %d bytes (regular file only %d) accepted over %d byte limit; logical payload=%d output=%d", int64(numLinks+1)*fileSize, int64(fileSize), int64(maxDebPayloadSize), logical, out.Len())
	}
	if !strings.Contains(err.Error(), "Debian payload exceeds size limit") {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("conversion wrote %d bytes before rejecting over-limit hardlink payload", out.Len())
	}

	// Hardlinks within the budget still materialize as full copies.
	small := []debFixtureEntry{
		{Name: "./usr/bin/small", Data: []byte("hello-hardlink"), Mode: 0o755},
		{Name: "./usr/bin/small-link", Linkname: "./usr/bin/small", Mode: 0o755, Type: tar.TypeLink},
	}
	smallDeb := makeDebFixture(t, control, small, "")
	got, err := ToZip(context.Background(), smallDeb)
	if err != nil {
		t.Fatalf("in-budget hardlink rejected: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(got), int64(len(got)))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "payload/") {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(rc); err != nil {
				t.Fatal(err)
			}
			rc.Close()
			found[f.Name] = buf.String()
		}
	}
	if found["payload/bin/small"] != "hello-hardlink" || found["payload/bin/small-link"] != "hello-hardlink" {
		t.Fatalf("unexpected materialized contents: %v", found)
	}
}
func TestDebManyHardlinksMaterializeFromSingleDecompression(t *testing.T) {
	control := "Package: manylinks\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	targetA := []byte("target-a-contents")
	targetB := []byte("target-b-contents-late")
	// 50 hardlinks to 2 distinct targets, interleaved so some links
	// precede their (late) target in tar order. Conversion previously
	// re-decompressed the data tar once per hardlink; it must now
	// succeed from the single decompression spool, with every link
	// materialized as a full copy of its target.
	entries := []debFixtureEntry{{Name: "./usr/bin/target-a", Data: targetA, Mode: 0o755}}
	for i := 0; i < 25; i++ {
		entries = append(entries, debFixtureEntry{
			Name:     fmt.Sprintf("./usr/bin/link-a-%02d", i),
			Linkname: "./usr/bin/target-a",
			Mode:     0o755,
			Type:     tar.TypeLink,
		})
	}
	for i := 0; i < 25; i++ {
		entries = append(entries, debFixtureEntry{
			Name:     fmt.Sprintf("./usr/bin/link-b-%02d", i),
			Linkname: "./usr/bin/target-b",
			Mode:     0o644,
			Type:     tar.TypeLink,
		})
	}
	entries = append(entries, debFixtureEntry{Name: "./usr/bin/target-b", Data: targetB, Mode: 0o755})
	entries = append(entries, debFixtureEntry{Name: "./usr/share/doc/readme", Data: []byte("readme"), Mode: 0o644})
	for _, compression := range []string{"", "gz", "xz"} {
		t.Run("compression="+compression, func(t *testing.T) {
			deb := makeDebFixture(t, control, entries, compression)
			got, err := ToZip(context.Background(), deb)
			if err != nil {
				t.Fatalf("hardlink-heavy conversion failed: %v", err)
			}
			zr, err := zip.NewReader(bytes.NewReader(got), int64(len(got)))
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]string{}
			for _, f := range zr.File {
				if !strings.HasPrefix(f.Name, "payload/") {
					continue
				}
				rc, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				var buf bytes.Buffer
				if _, err := buf.ReadFrom(rc); err != nil {
					t.Fatal(err)
				}
				rc.Close()
				found[f.Name] = buf.String()
			}
			if found["payload/bin/target-a"] != string(targetA) || found["payload/bin/target-b"] != string(targetB) {
				t.Fatalf("target contents wrong: %q %q", found["payload/bin/target-a"], found["payload/bin/target-b"])
			}
			for i := 0; i < 25; i++ {
				aName := fmt.Sprintf("payload/bin/link-a-%02d", i)
				bName := fmt.Sprintf("payload/bin/link-b-%02d", i)
				if found[aName] != string(targetA) {
					t.Fatalf("%s = %q, want target-a contents", aName, found[aName])
				}
				if found[bName] != string(targetB) {
					t.Fatalf("%s = %q, want target-b contents", bName, found[bName])
				}
			}
			if len(found) != 53 {
				t.Fatalf("payload entries = %d, want 53 (2 targets + 50 links + readme): %v", len(found), found)
			}
		})
	}
}

// BUG-06 helpers + tests: duplicate hardlink entries, chained/self/cyclic
// hardlinks, and hardlinks to non-regular targets.
func bug06Payloads(t *testing.T, zipBytes []byte) (map[string]string, []string, string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	var names []string
	var checksums string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		if f.Name == "checksums.sha256" {
			checksums = buf.String()
		}
		if strings.HasPrefix(f.Name, "payload/") && !strings.HasSuffix(f.Name, "/") {
			names = append(names, f.Name)
			found[f.Name] = buf.String()
		}
	}
	return found, names, checksums
}

func TestDebHardlinkDuplicateEntriesRejectedBUG06(t *testing.T) {
	control := "Package: duphardlink\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	a := debFixtureEntry{Name: "./usr/bin/anchor-a", Data: []byte("anchor-a"), Mode: 0o755}
	b := debFixtureEntry{Name: "./usr/bin/anchor-b", Data: []byte("anchor-b"), Mode: 0o755}
	link := func(name, target string) debFixtureEntry {
		return debFixtureEntry{Name: name, Linkname: target, Mode: 0o755, Type: tar.TypeLink}
	}
	reg := func(name, data string) debFixtureEntry {
		return debFixtureEntry{Name: name, Data: []byte(data), Mode: 0o755}
	}
	cases := []struct {
		name    string
		entries []debFixtureEntry
	}{
		{"link twice same target", []debFixtureEntry{a, link("./usr/bin/dup", "./usr/bin/anchor-a"), link("./usr/bin/dup", "./usr/bin/anchor-a")}},
		{"link twice different target", []debFixtureEntry{a, b, link("./usr/bin/dup", "./usr/bin/anchor-a"), link("./usr/bin/dup", "./usr/bin/anchor-b")}},
		{"regular then link same path", []debFixtureEntry{a, reg("./usr/bin/dup", "regular"), link("./usr/bin/dup", "./usr/bin/anchor-a")}},
		{"link then regular same path", []debFixtureEntry{a, link("./usr/bin/dup", "./usr/bin/anchor-a"), reg("./usr/bin/dup", "regular")}},
		{"symlink then link same path", []debFixtureEntry{a, {Name: "./usr/bin/dup", Linkname: "anchor-a", Mode: 0o777, Type: tar.TypeSymlink}, link("./usr/bin/dup", "./usr/bin/anchor-a")}},
		{"dir then link same path", []debFixtureEntry{a, {Name: "./usr/share/dup", Mode: 0o755, Type: tar.TypeDir}, link("./usr/share/dup", "./usr/bin/anchor-a")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deb := makeDebFixture(t, control, tc.entries, "")
			_, err := ToZip(context.Background(), deb)
			if err == nil {
				t.Fatal("duplicate stored payload path accepted, want duplicate normalized payload path error")
			}
			if !strings.Contains(err.Error(), "duplicate normalized payload path") {
				t.Fatalf("err = %v, want duplicate normalized payload path", err)
			}
		})
	}
}

func TestDebChainedHardlinksResolveBUG06(t *testing.T) {
	control := "Package: chainhardlink\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	reg := debFixtureEntry{Name: "./usr/bin/anchor", Data: []byte("chain-content"), Mode: 0o755}
	b := debFixtureEntry{Name: "./usr/bin/link-b", Linkname: "./usr/bin/anchor", Mode: 0o755, Type: tar.TypeLink}
	c := debFixtureEntry{Name: "./usr/bin/link-c", Linkname: "./usr/bin/link-b", Mode: 0o755, Type: tar.TypeLink}
	d := debFixtureEntry{Name: "./usr/bin/link-d", Linkname: "./usr/bin/link-c", Mode: 0o755, Type: tar.TypeLink}
	wantSha := sha256.Sum256([]byte("chain-content"))
	wantLine := hex.EncodeToString(wantSha[:]) + "  "
	cases := []struct {
		name    string
		entries []debFixtureEntry
	}{
		{"in tar order", []debFixtureEntry{reg, b, c, d}},
		{"reverse tar order", []debFixtureEntry{d, c, b, reg}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deb := makeDebFixture(t, control, tc.entries, "")
			got, err := ToZip(context.Background(), deb)
			if err != nil {
				t.Fatalf("chained hardlinks rejected: %v", err)
			}
			found, names, checksums := bug06Payloads(t, got)
			for _, n := range []string{"payload/bin/anchor", "payload/bin/link-b", "payload/bin/link-c", "payload/bin/link-d"} {
				if found[n] != "chain-content" {
					t.Fatalf("%s = %q, want chain-content (names=%v)", n, found[n], names)
				}
				if !strings.Contains(checksums, wantLine+n+"\n") {
					t.Fatalf("checksums missing %q for %s:\n%s", wantLine, n, checksums)
				}
			}
			if len(names) != 4 {
				t.Fatalf("payload file entries = %v, want exactly 4 unique entries", names)
			}
		})
	}
}

func TestDebSelfCycleAndBadHardlinkTargetsRejectedBUG06(t *testing.T) {
	control := "Package: badhardlink\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	link := func(name, target string) debFixtureEntry {
		return debFixtureEntry{Name: name, Linkname: target, Mode: 0o755, Type: tar.TypeLink}
	}
	reg := debFixtureEntry{Name: "./usr/bin/anchor", Data: []byte("anchor"), Mode: 0o755}
	cases := []struct {
		name    string
		entries []debFixtureEntry
	}{
		{"self hardlink", []debFixtureEntry{reg, link("./usr/bin/self", "./usr/bin/self")}},
		{"self via alias spelling", []debFixtureEntry{reg, {Name: "./usr/bin/self", Linkname: "./bin/self", Mode: 0o755, Type: tar.TypeLink}}},
		{"cycle no anchor", []debFixtureEntry{link("./usr/bin/x", "./usr/bin/y"), link("./usr/bin/y", "./usr/bin/x")}},
		{"chain into cycle", []debFixtureEntry{reg, link("./usr/bin/x", "./usr/bin/y"), link("./usr/bin/y", "./usr/bin/x"), link("./usr/bin/z", "./usr/bin/x")}},
		{"missing target", []debFixtureEntry{reg, link("./usr/bin/l", "./usr/bin/nope")}},
		{"dir target", []debFixtureEntry{reg, {Name: "./usr/share", Mode: 0o755, Type: tar.TypeDir}, link("./usr/bin/l", "./usr/share")}},
		{"symlink target", []debFixtureEntry{reg, {Name: "./usr/bin/sym", Linkname: "anchor", Mode: 0o777, Type: tar.TypeSymlink}, link("./usr/bin/l", "./usr/bin/sym")}},
		{"chain to missing", []debFixtureEntry{reg, link("./usr/bin/l1", "./usr/bin/nope"), link("./usr/bin/l2", "./usr/bin/l1")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deb := makeDebFixture(t, control, tc.entries, "")
			_, err := ToZip(context.Background(), deb)
			if err == nil {
				t.Fatal("bad hardlink accepted, want hardlink target error")
			}
			if !strings.Contains(err.Error(), "Debian hardlink target") || !strings.Contains(err.Error(), "is missing or is not a regular file") {
				t.Fatalf("err = %v, want explicit Debian hardlink target missing/not-regular error", err)
			}
		})
	}
}

func TestDebChainedHardlinkBudgetBUG06(t *testing.T) {
	control := "Package: chainbudget\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	// Same inflation shape as TestDebHardlinkPayloadExceedsSizeLimit but
	// chained: each link points at the previous link. Resolution must
	// charge the terminal size once per link (66*8MiB > 512MiB cap), not
	// 0 for links whose direct target was an unresolved placeholder.
	const fileSize = 8 << 20
	entries := []debFixtureEntry{{Name: "./usr/bin/anchor", Data: bytes.Repeat([]byte{0}, fileSize), Mode: 0o755}}
	prev := "./usr/bin/anchor"
	for i := 0; i < 65; i++ {
		name := fmt.Sprintf("./usr/bin/link%d", i)
		entries = append(entries, debFixtureEntry{Name: name, Linkname: prev, Mode: 0o755, Type: tar.TypeLink})
		prev = name
	}
	deb := makeDebFixture(t, control, entries, "")
	var out bytes.Buffer
	err := ToZipToWriter(context.Background(), deb, &out)
	if err == nil {
		t.Fatal("chained hardlink-inflated payload accepted over size limit")
	}
	if !strings.Contains(err.Error(), "Debian payload exceeds size limit") {
		t.Fatalf("err = %v, want Debian payload exceeds size limit", err)
	}
	if out.Len() != 0 {
		t.Fatalf("conversion wrote %d bytes before rejecting over-limit chained payload", out.Len())
	}
}

func TestDebCompressionReaderLimit(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 1024)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write(data)
	_ = gz.Close()
	if _, err := DecompressDebTar(context.Background(), buf.Bytes(), "control.tar.gz", 100); err == nil {
		t.Fatal("decompressed archive over configured limit was accepted")
	}
	if xz, err := exec.LookPath("xz"); err == nil {
		cmd := exec.Command(xz, "-c")
		cmd.Stdin = bytes.NewReader(data)
		compressed, compressErr := cmd.Output()
		if compressErr != nil {
			t.Fatal(compressErr)
		}
		if _, decompressErr := RunXZDecompress(context.Background(), compressed, 100); decompressErr == nil {
			t.Fatal("XZ decompression exceeded its output limit without an error")
		}
	}
	if zstd, err := exec.LookPath("zstd"); err == nil {
		cmd := exec.Command(zstd, "-c", "-q")
		cmd.Stdin = bytes.NewReader(data)
		compressed, compressErr := cmd.Output()
		if compressErr != nil {
			t.Fatal(compressErr)
		}
		if _, decompressErr := RunZstdDecompress(context.Background(), compressed, 100); decompressErr == nil {
			t.Fatal("zstd decompression exceeded its output limit without an error")
		}
		if _, decompressErr := DecompressDebTar(context.Background(), compressed, "control.tar.zst", 100); decompressErr == nil {
			t.Fatal("zstd control.tar decompression exceeded its output limit without an error")
		}
	} else {
		t.Log("zstd unavailable; zstd limit check skipped")
	}
}
func TestDebZstdMissingBinaryCleanError(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := DecompressDebTar(context.Background(), []byte("not-zstd"), "control.tar.zst", 100); err == nil || !strings.Contains(err.Error(), "zstd is required") {
		t.Fatalf("missing zstd binary (bounded path) = %v, want clean 'zstd is required' error", err)
	}
	if _, err := RunZstdDecompress(context.Background(), []byte("not-zstd"), 100); err == nil || !strings.Contains(err.Error(), "zstd is required") {
		t.Fatalf("missing zstd binary (RunZstdDecompress) = %v, want clean 'zstd is required' error", err)
	}
	stream, err := decompressStream(context.Background(), []byte("not-zstd"), "data.tar.zst")
	if err == nil {
		stream.Close()
		t.Fatal("missing zstd binary (streaming path) accepted raw bytes instead of a clean error")
	}
	if !strings.Contains(err.Error(), "zstd is required") {
		t.Fatalf("missing zstd binary (streaming path) = %v, want clean 'zstd is required' error", err)
	}
}
func TestDebianArchitectureRestrictionsAreApplied(t *testing.T) {
	cases := []struct {
		name     string
		arch     string
		os       string
		want     bool
		wantText string
	}{
		{name: "positive exact match", arch: "aarch64", os: "android", want: true, wantText: "bash [aarch64]"},
		{name: "positive mismatch", arch: "aarch64", os: "android", want: false, wantText: "bash [amd64]"},
		{name: "negative mismatch", arch: "aarch64", os: "android", want: false, wantText: "bash [!aarch64]"},
		{name: "negative match", arch: "aarch64", os: "android", want: true, wantText: "bash [!arm]"},
		{name: "any wildcard", arch: "aarch64", os: "android", want: true, wantText: "bash [any]"},
		{name: "linux wildcard", arch: "amd64", os: "linux", want: true, wantText: "bash [linux-any]"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, applies, err := FilterDebianArchitectureRestriction(test.wantText, test.arch, test.os)
			if err != nil {
				t.Fatal(err)
			}
			if applies != test.want {
				t.Fatalf("applies=%v, want %v", applies, test.want)
			}
		})
	}
	if _, _, err := FilterDebianArchitectureRestriction("bash [aarch64", "aarch64", "android"); err == nil {
		t.Fatal("unterminated architecture restriction accepted")
	}
	if _, err := ParseDependencies("bash <stage1>"); err != nil {
		t.Fatalf("positive build-profile restriction must drop the alternative, not error: %v", err)
	}
}

// TestINT05Policy71Matrix covers the proven INT-05 divergences (Policy 7.1)
// plus guards for cells that were already correct.
func TestINT05Policy71Matrix(t *testing.T) {
	hostArch := platform.DebianArchitecture()
	foreignArch := "amd64"
	if canonicalArchCPU(hostArch) == "amd64" {
		foreignArch = "arm64"
	}
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{name: "qualifier any", in: "foo:any (>= 2)", want: []string{"foo>=2"}},
		{name: "qualifier native", in: "foo:native", want: []string{"foo"}},
		{name: "qualifier all", in: "foo:all", want: []string{"foo"}},
		{name: "qualifier host arch", in: "foo:" + hostArch, want: []string{"foo"}},
		{name: "qualifier foreign arch dropped", in: "foo:" + foreignArch + " (>= 2), bar", want: []string{"bar"}},
		{name: "qualifier after version", in: "foo (>= 2):any", want: []string{"foo>=2"}},
		{name: "positive profile dropped", in: "foo (>= 1) <nocheck>, bar", want: []string{"bar"}},
		{name: "negated profile kept", in: "foo (>= 1) <!nocheck>", want: []string{"foo>=1"}},
		{name: "profile alternatives", in: "foo <nocheck> | foo:any", want: []string{"foo"}},
		{name: "legacy lt", in: "foo (< 2.0)", want: []string{"foo<=2.0"}},
		{name: "legacy gt", in: "foo (> 1.0)", want: []string{"foo>=1.0"}},
		{name: "newline before version", in: "foo\n(>= 2),\nbar", want: []string{"foo>=2", "bar"}},
		{name: "no space before version", in: "foo(>=2)", want: []string{"foo>=2"}},
		{name: "name punctuation kept", in: "FOO+bar.baz-1", want: []string{"FOO+bar.baz-1"}},
		{name: "standard operators", in: "foo (<< 2), bar (= 1.0), baz (>> 0.9)", want: []string{"foo<2", "bar==1.0", "baz>0.9"}},
		{name: "shift op not mistaken for profile", in: "foo (<< 2) <!nocheck>", want: []string{"foo<2"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParseDependencies(test.in)
			if err != nil {
				t.Fatalf("ParseDependencies(%q): %v", test.in, err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("ParseDependencies(%q) = %q, want %q", test.in, got, test.want)
			}
		})
	}
	for _, in := range []string{
		"foo (1.0)", "foo >= 1", "foo | ", "foo,", "foo:", "foo:bar:baz", "foo:bad!!",
		"foo:amd64:any", "foo:any:amd64 (>= 1)", "foo (>= 1):bad!!",
	} {
		t.Run("reject "+in, func(t *testing.T) {
			if _, err := ParseDependencies(in); err == nil {
				t.Fatalf("ParseDependencies(%q) accepted, want error", in)
			}
		})
	}
}

// TestEpochColonNotArchQualifier pins the DEP-EPOCH bug: a Debian epoch
// colon inside a parenthesized constraint (Termux libssh2: openssl
// (>= 1:4.1.1)) is version, not a multi-arch qualifier, and must not enter
// archQualifierApplies with an empty qualifier.
func TestEpochColonNotArchQualifier(t *testing.T) {
	hostArch := platform.DebianArchitecture()
	foreignArch := "amd64"
	if canonicalArchCPU(hostArch) == "amd64" {
		foreignArch = "arm64"
	}
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{name: "epoch constraint", in: "openssl (>= 1:4.1.1), zlib", want: []string{"openssl>=1:4.1.1", "zlib"}},
		{name: "epoch no-space constraint", in: "openssl (>=1:4.1.1)", want: []string{"openssl>=1:4.1.1"}},
		{name: "epoch exact", in: "openssl (= 1:4.1.1-1)", want: []string{"openssl==1:4.1.1-1"}},
		{name: "epoch with trailing any qualifier", in: "openssl (>= 1:4.1.1):any", want: []string{"openssl>=1:4.1.1"}},
		{name: "epoch with name any qualifier", in: "openssl:any (>= 1:4.1.1)", want: []string{"openssl>=1:4.1.1"}},
		{name: "epoch with name native qualifier", in: "openssl:native (>= 1:4.1.1)", want: []string{"openssl>=1:4.1.1"}},
		{name: "epoch with host-arch qualifier", in: "openssl:" + hostArch + " (>= 1:4.1.1)", want: []string{"openssl>=1:4.1.1"}},
		{name: "epoch with foreign-arch qualifier dropped", in: "openssl:" + foreignArch + " (>= 1:4.1.1), zlib", want: []string{"zlib"}},
		{name: "epoch with trailing foreign qualifier dropped", in: "openssl (>= 1:4.1.1):" + foreignArch + ", zlib", want: []string{"zlib"}},
		{name: "qualifier without epoch still works", in: "libfoo:any, libbar:native", want: []string{"libfoo", "libbar"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseDependencies(tc.in)
			if err != nil {
				t.Fatalf("ParseDependencies(%q): %v", tc.in, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseDependencies(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	for _, in := range []string{
		"openssl (>= a:4.1.1)",       // non-digit epoch
		"openssl (>= :4.1.1)",        // empty epoch
		"openssl (>= 1:)",            // nothing after epoch colon
		"openssl (>= 1.0:2)",         // non-digit epoch prefix
		"openssl:",                   // empty name qualifier
		"openssl (>= 1:4.1.1):",      // empty trailing qualifier
		"openssl:any:amd64",          // double qualifier
		"openssl:any (>= 1:2):amd64", // duplicate qualifier
	} {
		t.Run("reject "+in, func(t *testing.T) {
			if _, err := ParseDependencies(in); err == nil {
				t.Fatalf("ParseDependencies(%q) accepted, want error", in)
			}
		})
	}
}

func TestINT05ArchPatternMatrix(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		arch    string
		os      string
		applies bool
	}{
		{name: "any-arm matches arm only", text: "bash [any-arm]", arch: "arm", os: "linux", applies: true},
		{name: "any-arm does not substring-match armhf", text: "bash [any-arm]", arch: "armhf", os: "linux", applies: false},
		{name: "any-arm64 matches aarch64 alias", text: "bash [any-arm64]", arch: "aarch64", os: "android", applies: true},
		{name: "arm-any is os-arm does not match armhf", text: "bash [arm-any]", arch: "armhf", os: "linux", applies: false},
		{name: "linux-any on android", text: "bash [linux-any]", arch: "aarch64", os: "android", applies: true},
		{name: "star-any", text: "bash [*-any]", arch: "amd64", os: "linux", applies: true},
		{name: "any-star", text: "bash [any-*]", arch: "amd64", os: "linux", applies: true},
		{name: "exact tuple", text: "bash [linux-amd64]", arch: "amd64", os: "linux", applies: true},
		{name: "exact tuple wrong os", text: "bash [linux-amd64]", arch: "amd64", os: "darwin", applies: false},
		{name: "profile before arch", text: "bash <nocheck> [amd64]", arch: "amd64", os: "linux", applies: false},
		{name: "negated profile before arch", text: "bash <!nocheck> [amd64]", arch: "amd64", os: "linux", applies: true},
		{name: "profile after arch negated", text: "bash [!armhf] <!stage1>", arch: "amd64", os: "linux", applies: true},
		{name: "multiple profiles AND", text: "bash <!stage1> <nocheck>", arch: "amd64", os: "linux", applies: false},
		{name: "multiple arch groups AND", text: "bash [amd64] [linux-any]", arch: "amd64", os: "linux", applies: true},
		{name: "multiple arch groups mismatch", text: "bash [amd64] [arm64]", arch: "amd64", os: "linux", applies: false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, applies, err := FilterDebianArchitectureRestriction(test.text, test.arch, test.os)
			if err != nil {
				t.Fatal(err)
			}
			if applies != test.applies {
				t.Fatalf("applies=%v, want %v", applies, test.applies)
			}
		})
	}
	if _, _, err := FilterDebianArchitectureRestriction("bash <> [amd64]", "amd64", "linux"); err == nil {
		t.Fatal("empty build-profile restriction accepted")
	}
	if _, _, err := FilterDebianArchitectureRestriction("bash <!!nocheck>", "amd64", "linux"); err == nil {
		t.Fatal("double-negated build-profile restriction accepted")
	}
}
