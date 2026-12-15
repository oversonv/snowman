package deb

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"sort"
	"strings"
	"testing"
)

// INT-12 regression tests. Pre-fix behavior (recorded by running these
// fixtures against the unfixed converter):
//   - usr/sbin/foo, usr/games/foo, sbin/foo and usr/bin/foo all map to
//     payload/bin/foo; a bin/foo + sbin/foo pair fails with a generic
//     "duplicate normalized payload path" error (no silent overwrite).
//   - Separate ./usr/bin/, ./usr/sbin/ and ./usr/games/ directory
//     entries (all mapping to the payload/bin directory) failed with
//     that same duplicate error even with no file-name collision.
//   - Any FIFO/char/block entry aborted the whole conversion with
//     "unsupported special Debian payload entry".
//   - Absolute symlinks to /opt/..., /var/... were rejected outright
//     ("absolute symlink target is outside a supported package
//     prefix"), while /usr/local/... and /etc/... already worked.

func int12Payloads(t *testing.T, zipBytes []byte) (map[string]string, []string, string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	var names []string
	var checksums, manifest string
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
		switch {
		case f.Name == "checksums.sha256":
			checksums = buf.String()
		case f.Name == "package.toml":
			manifest = buf.String()
		}
		if strings.HasPrefix(f.Name, "payload/") {
			names = append(names, f.Name)
			found[f.Name] = buf.String()
		}
	}
	sort.Strings(names)
	return found, names, checksums + "\n---MANIFEST---\n" + manifest
}

func TestINT12SbinGamesMergeIntoBinKeepAndDocument(t *testing.T) {
	control := "Package: mergebin\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	// Keeping the merge is deliberate: store/app/journal require every
	// entrypoint under payload/bin/ (store package validation, database
	// validation, launcher generation). Mapping sbin/games to distinct
	// payload/sbin|games roots would make those tools unreachable and
	// their packages invalid, so distinct roots need a cross-scope
	// design (out of INT-12 scope). Pin the merge instead.
	entries := []debFixtureEntry{
		{Name: "./usr/bin/from-bin", Data: []byte("bin"), Mode: 0o755},
		{Name: "./usr/sbin/from-sbin", Data: []byte("sbin"), Mode: 0o755},
		{Name: "./sbin/from-root-sbin", Data: []byte("root-sbin"), Mode: 0o755},
		{Name: "./usr/games/from-games", Data: []byte("games"), Mode: 0o755},
		{Name: "./games/from-root-games", Data: []byte("root-games"), Mode: 0o755},
	}
	deb := makeDebFixture(t, control, entries, "")
	got, err := ToZip(context.Background(), deb)
	if err != nil {
		t.Fatalf("sbin/games merge conversion failed: %v", err)
	}
	found, _, extra := int12Payloads(t, got)
	for name, want := range map[string]string{
		"payload/bin/from-bin":        "bin",
		"payload/bin/from-sbin":       "sbin",
		"payload/bin/from-root-sbin":  "root-sbin",
		"payload/bin/from-games":      "games",
		"payload/bin/from-root-games": "root-games",
	} {
		if found[name] != want {
			t.Fatalf("%s = %q, want %q (all payloads: %v)", name, found[name], want, found)
		}
		for _, ep := range []string{"from-bin", "from-sbin", "from-root-sbin", "from-games", "from-root-games"} {
			if !strings.Contains(extra, "payload/bin/"+ep) {
				t.Fatalf("manifest/checksums missing entrypoint payload/bin/%s:\n%s", ep, extra)
			}
		}
	}
}

func TestINT12BinSbinFileCollisionIsFatalWithSourceINT12(t *testing.T) {
	control := "Package: collidebin\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	entries := []debFixtureEntry{
		{Name: "./usr/bin/foo", Data: []byte("bin-foo"), Mode: 0o755},
		{Name: "./usr/sbin/foo", Data: []byte("sbin-foo"), Mode: 0o755},
	}
	deb := makeDebFixture(t, control, entries, "")
	var out bytes.Buffer
	err := ToZipToWriter(context.Background(), deb, &out)
	if err == nil {
		t.Fatal("bin/foo + sbin/foo collision accepted (silent overwrite or merge), want duplicate error")
	}
	// Error must name the normalized destination AND the offending
	// original entry, so the sbin->bin surprise is diagnosable.
	if !strings.Contains(err.Error(), "duplicate normalized payload path") ||
		!strings.Contains(err.Error(), "payload/bin/foo") ||
		!strings.Contains(err.Error(), "usr/sbin/foo") {
		t.Fatalf("collision error = %v, want duplicate normalized payload path naming payload/bin/foo and usr/sbin/foo", err)
	}
	if out.Len() != 0 {
		t.Fatalf("collision wrote %d bytes before rejecting", out.Len())
	}
	// Reverse order collides too (the second entry is reported).
	entries[0], entries[1] = entries[1], entries[0]
	deb = makeDebFixture(t, control, entries, "")
	if _, err := ToZip(context.Background(), deb); err == nil || !strings.Contains(err.Error(), "usr/bin/foo") {
		t.Fatalf("reverse collision err = %v, want duplicate naming usr/bin/foo", err)
	}
}

func TestINT12BinSbinGamesDirEntriesMergeINT12(t *testing.T) {
	control := "Package: dirmerge\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	// Real debs routinely carry separate ./usr/bin/, ./usr/sbin/ and
	// ./usr/games/ directory entries; all three normalize to the single
	// payload/bin directory. Directory duplicates must merge (idempotent)
	// instead of failing the whole package.
	entries := []debFixtureEntry{
		{Name: "./usr/bin/", Mode: 0o755, Type: tar.TypeDir},
		{Name: "./usr/sbin/", Mode: 0o755, Type: tar.TypeDir},
		{Name: "./usr/games/", Mode: 0o755, Type: tar.TypeDir},
		{Name: "./usr/share/", Mode: 0o755, Type: tar.TypeDir},
		{Name: "./usr/share/", Mode: 0o755, Type: tar.TypeDir},
		{Name: "./usr/sbin/tool", Data: []byte("tool"), Mode: 0o755},
		{Name: "./usr/share/doc/readme", Data: []byte("readme"), Mode: 0o644},
	}
	deb := makeDebFixture(t, control, entries, "")
	got, err := ToZip(context.Background(), deb)
	if err != nil {
		t.Fatalf("duplicate directory entries rejected: %v", err)
	}
	found, names, _ := int12Payloads(t, got)
	if found["payload/bin/tool"] != "tool" {
		t.Fatalf("payload/bin/tool = %q, want tool (names=%v)", found["payload/bin/tool"], names)
	}
	dirCount := 0
	for _, n := range names {
		if n == "payload/bin/" {
			dirCount++
		}
	}
	if dirCount != 1 {
		t.Fatalf("payload/bin/ dir entries in zip = %d, want exactly 1 (names=%v)", dirCount, names)
	}
	// A directory colliding with a regular file must still be fatal.
	bad := []debFixtureEntry{
		{Name: "./usr/share/clash", Data: []byte("file"), Mode: 0o644},
		{Name: "./usr/share/clash/", Mode: 0o755, Type: tar.TypeDir},
	}
	deb = makeDebFixture(t, control, bad, "")
	if _, err := ToZip(context.Background(), deb); err == nil {
		t.Fatal("dir entry colliding with regular file accepted, want duplicate error")
	}
}

func TestINT12SpecialFilesSkippedNotFatal(t *testing.T) {
	control := "Package: specialskip\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	// Snowman installs from zip into a profile store: it has no mknod /
	// mkfifo path (and unprivileged Android/Termux cannot create device
	// nodes), and maintainer scripts never run. A device/FIFO entry can
	// therefore never be materialized correctly, exactly as dpkg skips
	// such entries with a warning when unprivileged. The converter API
	// (ToZip -> []byte/error, plus a closed package.toml schema) has no
	// warning channel, so skipped entries are documented in code and
	// pinned here as *absent* from zip, checksums and manifest; the
	// rest of the package installs degraded instead of failing wholly.
	entries := []debFixtureEntry{
		{Name: "./usr/bin/tool", Data: []byte("tool"), Mode: 0o755},
		{Name: "./usr/share/pipe", Mode: 0o644, Type: tar.TypeFifo},
		{Name: "./usr/share/chardev", Mode: 0o644, Type: tar.TypeChar},
		{Name: "./usr/share/blockdev", Mode: 0o644, Type: tar.TypeBlock},
		{Name: "./usr/share/doc/readme", Data: []byte("readme"), Mode: 0o644},
	}
	deb := makeDebFixture(t, control, entries, "")
	got, err := ToZip(context.Background(), deb)
	if err != nil {
		t.Fatalf("special entries still abort conversion: %v", err)
	}
	found, names, extra := int12Payloads(t, got)
	if found["payload/bin/tool"] != "tool" || found["payload/usr/share/doc/readme"] != "readme" {
		t.Fatalf("regular payload missing/lost: %v names=%v", found, names)
	}
	for _, skipped := range []string{"pipe", "chardev", "blockdev"} {
		for _, n := range names {
			if strings.Contains(n, skipped) {
				t.Fatalf("special entry %q materialized as zip entry %q", skipped, n)
			}
		}
		if strings.Contains(extra, skipped) {
			t.Fatalf("checksums/manifest mention skipped special entry %q:\n%s", skipped, extra)
		}
	}
	// A deb whose payload is ONLY special files still fails (nothing
	// installable), rather than producing an empty package.
	onlySpecial := []debFixtureEntry{
		{Name: "./usr/share/pipe", Mode: 0o644, Type: tar.TypeFifo},
	}
	deb = makeDebFixture(t, control, onlySpecial, "")
	if _, err := ToZip(context.Background(), deb); err == nil || !strings.Contains(err.Error(), "no supported payload files") {
		t.Fatalf("only-special deb err = %v, want 'no supported payload files'", err)
	}
}

func TestINT12AbsoluteSymlinkWidenedIntoPayloadNamespace(t *testing.T) {
	control := "Package: abssymlink\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	// Any absolute target is rewritten into the payload namespace via
	// mapDebPayloadPath and then relativised (caller re-checks
	// SafeSymlinkTarget), so widening cannot create a host escape: the
	// stored target is always relative and resolves inside payload/.
	cases := []struct {
		name       string
		linkName   string
		targetFile string // regular file the absolute target should land on
		absTarget  string
		storedLink string
		wantStored string // relativised content written to the zip
	}{
		{"opt", "./usr/bin/optlink", "./opt/foo", "/opt/foo", "payload/bin/optlink", "../opt/foo"},
		{"usr local", "./usr/bin/locallink", "./usr/local/bin/foo", "/usr/local/bin/foo", "payload/bin/locallink", "../usr/local/bin/foo"},
		{"var", "./usr/bin/varlink", "./var/lib/foo", "/var/lib/foo", "payload/bin/varlink", "../var/lib/foo"},
		{"etc alternatives (already allowed)", "./usr/bin/altlink", "./etc/alternatives/foo", "/etc/alternatives/foo", "payload/bin/altlink", "../etc/alternatives/foo"},
		{"absolute with dotdot cleaned inside", "./usr/bin/cleanlink", "./etc/passwd", "/opt/../etc/passwd", "payload/bin/cleanlink", "../etc/passwd"},
		{"usr bin absolute", "./usr/share/uplink", "./usr/bin/tool", "/usr/bin/tool", "payload/usr/share/uplink", "../../bin/tool"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := []debFixtureEntry{
				{Name: tc.targetFile, Data: []byte("target"), Mode: 0o644},
				{Name: tc.linkName, Linkname: tc.absTarget, Mode: 0o777, Type: tar.TypeSymlink},
			}
			deb := makeDebFixture(t, control, entries, "")
			got, err := ToZip(context.Background(), deb)
			if err != nil {
				t.Fatalf("absolute symlink %q rejected: %v", tc.absTarget, err)
			}
			found, _, _ := int12Payloads(t, got)
			if found[tc.storedLink] != tc.wantStored {
				t.Fatalf("stored symlink = %q, want relativised %q (all=%v)", found[tc.storedLink], tc.wantStored, found)
			}
		})
	}
}

func TestINT12AbsoluteSymlinkStillRejectsEscapes(t *testing.T) {
	control := "Package: abssymlinkbad\nVersion: 1.0-1\nArchitecture: all\nDescription: test\n"
	cases := []struct {
		name     string
		linkName string
		target   string
	}{
		{"root only", "./usr/bin/rootlink", "/"},
		{"backslash", "./usr/bin/bslink", "/opt\\foo"},
		{"relative escape", "./usr/bin/esclink", "../../../etc/passwd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := []debFixtureEntry{
				{Name: "./usr/bin/anchor", Data: []byte("x"), Mode: 0o755},
				{Name: tc.linkName, Linkname: tc.target, Mode: 0o777, Type: tar.TypeSymlink},
			}
			deb := makeDebFixture(t, control, entries, "")
			if _, err := ToZip(context.Background(), deb); err == nil {
				t.Fatalf("unsafe symlink %q -> %q accepted, want rejection", tc.linkName, tc.target)
			}
		})
	}
}
