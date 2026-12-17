package deb

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/toml"
	"github.com/oversonv/snowman/internal/version"
	"io"
	"os"
	"sort"
	"strings"
)

const (
	MaxDebControlSize = int64(8 << 20)
	maxDebControlSize = MaxDebControlSize
	maxDebPayloadSize = int64(512 << 20)
	// maxDecompressedDataTarSize bounds the on-disk spool of the
	// decompressed data.tar. Regular-file payload bytes are already
	// capped at maxDebPayloadSize during validation, so this allows
	// up to the same amount again (plus a small slack) for tar headers,
	// padding and extended headers, and nothing more.
	maxDecompressedDataTarSize = 2*maxDebPayloadSize + (8 << 20)
)

var errDataTarSpoolLimit = errors.New("decompressed data.tar exceeds size limit")

// spoolLimitWriter counts bytes written to the data.tar spool and
// refuses to write past limit.
type spoolLimitWriter struct {
	w       io.Writer
	limit   int64
	written int64
}

func (w *spoolLimitWriter) Write(p []byte) (int, error) {
	if w.written+int64(len(p)) > w.limit {
		return 0, errDataTarSpoolLimit
	}
	n, err := w.w.Write(p)
	w.written += int64(n)
	return n, err
}

// ToZip reads the Debian ar container and its control/data tar archives
// directly. dpkg-deb is deliberately not a runtime dependency.
func ToZip(ctx context.Context, raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := ToZipToWriter(ctx, raw, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ToZipToWriter converts a .deb to the internal zip layout streaming to out.
// Nothing proportional to the payload size is held in memory: the data tar
// is decompressed exactly once into a temporary spool file (bounded by
// maxDecompressedDataTarSize) and later passes re-read that spool.
func ToZipToWriter(ctx context.Context, raw []byte, out io.Writer) error {
	members, err := ReadDebAr(raw)
	if err != nil {
		return err
	}
	var controlArchive, dataArchive []byte
	var controlName, dataName string
	binaryVersionFound := false
	controlFound := false
	dataFound := false
	for _, member := range members {
		switch {
		case member.Name == "debian-binary":
			if binaryVersionFound {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return fmt.Errorf("Debian archive contains duplicate debian-binary members")
			}
			binaryVersionFound = true
			if strings.TrimSpace(string(member.Data)) != "2.0" {
				return fmt.Errorf("unsupported Debian binary package version %q", strings.TrimSpace(string(member.Data)))
			}
		case strings.HasPrefix(member.Name, "control.tar"):
			if controlFound {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return fmt.Errorf("Debian archive contains duplicate control.tar members")
			}
			controlFound = true
			controlArchive, controlName = member.Data, member.Name
		case strings.HasPrefix(member.Name, "data.tar"):
			if dataFound {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return fmt.Errorf("Debian archive contains duplicate data.tar members")
			}
			dataFound = true
			dataArchive, dataName = member.Data, member.Name
		}
	}
	if !binaryVersionFound || !controlFound || !dataFound || len(controlArchive) == 0 || len(dataArchive) == 0 {
		//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
		return fmt.Errorf("Debian archive must contain one debian-binary, one control.tar and one data.tar member")
	}

	controlRaw, err := DecompressDebTar(ctx, controlArchive, controlName, maxDebControlSize)
	if err != nil {
		return fmt.Errorf("cannot decompress %s: %w", controlName, err)
	}
	control, maintainerContents, maintainerScripts, err := ReadDebControlTarMetadata(controlRaw)
	if err != nil {
		return err
	}
	fields, err := ParseControlFieldsStrict(string(control))
	if err != nil {
		return fmt.Errorf("invalid Debian control file: %w", err)
	}
	name, ver, arch := fields["package"], fields["version"], fields["architecture"]
	if !version.IsValidPackageName(name) || !version.ParseDebian(ver).Valid {
		return fmt.Errorf(".deb contains an invalid Package or Debian Version field: %q %q", name, ver)
	}
	if !debArchitectureMatches(arch) {
		return fmt.Errorf(".deb architecture %q is incompatible with %s/%s (expected %s or all)", arch, platform.GOOS, platform.GOARCH, platform.DebianArchitecture())
	}
	deps, err := ParseDependencies(fields["pre-depends"], fields["depends"])
	if err != nil {
		return err
	}
	// The ar member slices reference the original .deb buffer. Drop all
	// references except dataArchive before expanding the payload.
	members = nil
	controlArchive = nil
	controlRaw = nil
	control = nil
	raw = nil
	// Spool the decompressed data.tar to a temp file during the
	// validation pass below, so the payload is decompressed exactly
	// once (one xz subprocess for xz debs). Later passes re-read the
	// spool from the page cache instead of respawning the decompressor
	// — formerly once more for the copy pass and once per hardlink.
	spool, err := os.CreateTemp("", "snowman-deb-data-*.tar")
	if err != nil {
		return fmt.Errorf("create decompressed data.tar spool: %w", err)
	}
	defer func() {
		spool.Close()
		os.Remove(spool.Name())
	}()
	spoolWriter := &spoolLimitWriter{w: spool, limit: maxDecompressedDataTarSize}
	type payloadMeta struct {
		mode   uint32
		isDir  bool
		isLink bool
		target string
		sha    string
		size   int64
	}
	collectMeta := func() (map[string]payloadMeta, []string, map[string]string, int64, error) {
		stream, err := decompressStream(ctx, dataArchive, dataName)
		if err != nil {
			return nil, nil, nil, 0, err
		}
		defer stream.Close()
		// Tee every decompressed byte into the spool as the tar
		// reader consumes it: this one decompression serves both
		// validation here and all later passes over the spool file.
		tr := tar.NewReader(io.TeeReader(stream, spoolWriter))
		metas := map[string]payloadMeta{}
		var order []string
		hardlinks := map[string]string{}
		var total int64
		for {
			header, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				if errors.Is(err, errDataTarSpoolLimit) {
					return nil, nil, nil, 0, errDataTarSpoolLimit
				}
				return nil, nil, nil, 0, fmt.Errorf("invalid data.tar archive: %w", err)
			}
			name, err := normalizeDebPayloadPath(header.Name)
			if err != nil {
				return nil, nil, nil, 0, err
			}
			if name == "" {
				continue
			}
			stored, err := mapDebPayloadPath(name)
			if err != nil && header.Typeflag == tar.TypeDir {
				if directoryPath, ok := mapDebPayloadDirectoryPath(name); ok {
					stored = directoryPath
					err = nil
				}
			}
			if err != nil {
				return nil, nil, nil, 0, err
			}
			mode := sanitizeDebMode(uint32(header.Mode))
			if mode == 0 {
				mode = 0o644
			}
			switch header.Typeflag {
			case tar.TypeDir:
				if existing, exists := metas[stored]; exists {
					// INT-12: directory entries are idempotent. Distinct
					// source dirs (usr/bin, usr/sbin, usr/games) all
					// normalize to payload/bin, and real debs routinely
					// carry each of them; merging the directory itself
					// must not fail the package. A dir colliding with a
					// non-directory entry stays fatal.
					if existing.isDir {
						continue
					}
					return nil, nil, nil, 0, fmt.Errorf("duplicate normalized payload path %q (from %q)", stored, name)
				}
				metas[stored] = payloadMeta{mode: mode, isDir: true}
				order = append(order, stored)
			//lint:ignore SA1019 pre-POSIX tar entries use TypeRegA ('\0'); real data.tar archives must keep being accepted
			case tar.TypeReg, tar.TypeRegA:
				if header.Size < 0 || header.Size > maxDebPayloadSize {
					return nil, nil, nil, 0, fmt.Errorf("invalid data.tar member size for %q", name)
				}
				total += header.Size
				if total > maxDebPayloadSize {
					//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
					return nil, nil, nil, 0, fmt.Errorf("Debian payload exceeds size limit")
				}
				hasher := sha256.New()
				written, err := io.Copy(hasher, io.LimitReader(tr, header.Size+1))
				if err != nil {
					if errors.Is(err, errDataTarSpoolLimit) {
						return nil, nil, nil, 0, errDataTarSpoolLimit
					}
					return nil, nil, nil, 0, err
				}
				if written != header.Size {
					return nil, nil, nil, 0, fmt.Errorf("invalid data.tar member contents for %q", name)
				}
				if _, exists := metas[stored]; exists {
					return nil, nil, nil, 0, fmt.Errorf("duplicate normalized payload path %q (from %q)", stored, name)
				}
				metas[stored] = payloadMeta{mode: mode, sha: hex.EncodeToString(hasher.Sum(nil)), size: header.Size}
				order = append(order, stored)
			case tar.TypeSymlink:
				target, targetErr := normalizeDebSymlinkTarget(stored, name, header.Linkname)
				if targetErr != nil || !platform.SafeSymlinkTarget(stored, target) {
					return nil, nil, nil, 0, fmt.Errorf("unsafe Debian symlink %q -> %q", stored, header.Linkname)
				}
				if _, exists := metas[stored]; exists {
					return nil, nil, nil, 0, fmt.Errorf("duplicate normalized payload path %q (from %q)", stored, name)
				}
				targetSum := sha256.Sum256([]byte(target))
				metas[stored] = payloadMeta{mode: 0o120000, isLink: true, target: target, sha: hex.EncodeToString(targetSum[:])}
				order = append(order, stored)
			case tar.TypeLink:
				target, targetErr := normalizeDebPayloadPath(header.Linkname)
				if targetErr != nil {
					return nil, nil, nil, 0, targetErr
				}
				mappedTarget, targetErr := mapDebPayloadPath(target)
				if targetErr != nil {
					return nil, nil, nil, 0, targetErr
				}
				if _, exists := metas[stored]; exists {
					return nil, nil, nil, 0, fmt.Errorf("duplicate normalized payload path %q (from %q)", stored, name)
				}
				hardlinks[stored] = mappedTarget
				order = append(order, stored)
				metas[stored] = payloadMeta{mode: mode}
			case tar.TypeFifo, tar.TypeChar, tar.TypeBlock:
				// INT-12: skip special files instead of aborting the
				// whole package. Snowman installs unprivileged from a
				// zip into a profile store: it has no mknod/mkfifo
				// materialization path, and maintainer scripts never
				// run, so a device node or FIFO can never be created
				// correctly (dpkg likewise skips such entries with a
				// warning when unprivileged; /dev nodes are provided
				// by the host kernel). The ToZip API and the closed
				// package.toml schema have no warning channel, so a
				// skipped entry is recorded by its absence from the
				// zip, checksums and manifest. Unknown tar types stay
				// fatal below. A deb with only special entries still
				// fails the len(metas)==0 check after collection.
				continue
			default:
				return nil, nil, nil, 0, fmt.Errorf("unsupported special Debian payload entry %q (type %d)", name, header.Typeflag)
			}
		}
		// Capture any trailing record padding the tar reader did not
		// pull. Errors here (e.g. a gzip footer past the tar EOF
		// marker, or the spool limit on trailing bytes) do not affect
		// the spool: the EOF zero blocks are already teed in above,
		// and re-reads stop there exactly as the live stream did.
		_, _ = io.Copy(spoolWriter, stream)
		// Resolve hardlinks deterministically (sorted), following
		// chains (a hardlink whose target is itself a hardlink) to the
		// terminal regular file. hardlinks is canonicalized to point
		// straight at that terminal, so the copy pass spools only
		// terminal targets and materialization needs no chain logic.
		linkNames := make([]string, 0, len(hardlinks))
		for linkName := range hardlinks {
			linkNames = append(linkNames, linkName)
		}
		sort.Strings(linkNames)
		for _, linkName := range linkNames {
			visited := map[string]bool{linkName: true}
			terminal := hardlinks[linkName]
			for {
				if visited[terminal] {
					//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
					return nil, nil, nil, 0, fmt.Errorf("Debian hardlink target %q is missing or is not a regular file (hardlink cycle)", terminal)
				}
				visited[terminal] = true
				next, isLink := hardlinks[terminal]
				if !isLink {
					break
				}
				terminal = next
			}
			target, ok := metas[terminal]
			if !ok || target.isDir || target.isLink {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return nil, nil, nil, 0, fmt.Errorf("Debian hardlink target %q is missing or is not a regular file", terminal)
			}
			// Each hardlink is materialized as a full copy, so charge
			// the terminal size against the payload budget once per
			// link in the chain, here, before any zip output is written.
			if target.size > maxDebPayloadSize-total {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return nil, nil, nil, 0, fmt.Errorf("Debian payload exceeds size limit")
			}
			total += target.size
			hardlinks[linkName] = terminal
			metas[linkName] = payloadMeta{mode: metas[linkName].mode, sha: target.sha, size: target.size}
		}
		return metas, order, hardlinks, total, nil
	}
	metas, _, hardlinks, _, err := collectMeta()
	if err != nil {
		return err
	}
	if len(metas) == 0 {
		return fmt.Errorf(".deb contains no supported payload files")
	}
	paths := make([]string, 0, len(metas))
	for name := range metas {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	entrypoints := []string{}
	for _, name := range paths {
		if strings.HasPrefix(name, "payload/bin/") && !metas[name].isDir {
			entrypoints = append(entrypoints, name)
		}
	}
	targetOS := "linux"
	if platform.GOOS == "android" {
		targetOS = "android"
	}
	goArch := GoArchitectureForDebian(arch)
	var manifest strings.Builder
	fmt.Fprintln(&manifest, "[package]")
	fmt.Fprintf(&manifest, "name = %s\n", toml.Quote(name))
	fmt.Fprintf(&manifest, "version = %s\n", toml.Quote(ver))
	fmt.Fprintf(&manifest, "platform = %s\n", toml.Quote(targetOS))
	fmt.Fprintf(&manifest, "architecture = %s\n", toml.Quote(goArch))
	fmt.Fprintf(&manifest, "dependencies = %s\n", toml.QuoteArray(deps))
	fmt.Fprintf(&manifest, "entrypoints = %s\n", toml.QuoteArray(entrypoints))
	if len(maintainerScripts) > 0 {
		fmt.Fprintf(&manifest, "maintainer_scripts = %s\n", toml.QuoteArray(maintainerScripts))
	}
	manifestRaw := []byte(manifest.String())
	checksums := strings.Builder{}
	for _, entryName := range paths {
		if metas[entryName].isDir {
			continue
		}
		fmt.Fprintf(&checksums, "%s  %s\n", metas[entryName].sha, entryName)
	}
	zw := zip.NewWriter(out)
	write := func(entryName string, content []byte, mode uint32) error {
		header := &zip.FileHeader{Name: entryName, Method: zip.Deflate}
		header.SetMode(fileModeForZip(mode))
		w, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		_, err = w.Write(content)
		return err
	}
	if err := write("package.toml", manifestRaw, 0o644); err != nil {
		return err
	}
	if err := write("checksums.sha256", []byte(checksums.String()), 0o644); err != nil {
		return err
	}
	// Distinct hardlink targets are spooled to temp files during this
	// copy pass (while their bytes stream past anyway), so materializing
	// hardlinks afterwards needs no further tar scan at all. Total
	// spooled bytes are bounded by the distinct targets' sizes, already
	// charged against maxDebPayloadSize in collectMeta.
	neededTargets := map[string]bool{}
	for _, targetName := range hardlinks {
		neededTargets[targetName] = true
	}
	targetSpools := map[string]*os.File{}
	defer func() {
		for _, f := range targetSpools {
			name := f.Name()
			f.Close()
			os.Remove(name)
		}
	}()
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek decompressed data.tar spool: %w", err)
	}
	tr := tar.NewReader(spool)
	writtenDirs := map[string]bool{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid data.tar archive: %w", err)
		}
		name, err := normalizeDebPayloadPath(header.Name)
		if err != nil {
			return err
		}
		if name == "" {
			continue
		}
		stored, err := mapDebPayloadPath(name)
		if err != nil && header.Typeflag == tar.TypeDir {
			if directoryPath, ok := mapDebPayloadDirectoryPath(name); ok {
				stored = directoryPath
				err = nil
			}
		}
		if err != nil {
			return err
		}
		// Mirror collectMeta: special files are skipped, not copied.
		if header.Typeflag == tar.TypeFifo || header.Typeflag == tar.TypeChar || header.Typeflag == tar.TypeBlock {
			continue
		}
		meta, known := metas[stored]
		if !known {
			return fmt.Errorf("unexpected payload entry %q in second pass", stored)
		}
		mode := meta.mode
		if header.Typeflag == tar.TypeDir {
			// Mirror collectMeta's idempotent directories: emit each
			// normalized directory exactly once.
			if writtenDirs[stored] {
				continue
			}
			writtenDirs[stored] = true
			zipHeader := &zip.FileHeader{Name: strings.TrimSuffix(stored, "/") + "/", Method: zip.Store}
			zipHeader.SetMode(os.ModeDir | os.FileMode(mode))
			if _, err := zw.CreateHeader(zipHeader); err != nil {
				return err
			}
			continue
		}
		if header.Typeflag == tar.TypeLink {
			// Hardlink contents are materialized from target spools below.
			continue
		}
		zipHeader := &zip.FileHeader{Name: stored, Method: zip.Deflate}
		if strings.HasPrefix(stored, "payload/bin/") && mode&0o111 == 0 {
			mode |= 0o111
		}
		if meta.isLink {
			zipHeader.SetMode(fileModeForZip(0o120000))
			w, err := zw.CreateHeader(zipHeader)
			if err != nil {
				return err
			}
			if _, err := w.Write([]byte(meta.target)); err != nil {
				return err
			}
			continue
		}
		zipHeader.SetMode(fileModeForZip(mode))
		w, err := zw.CreateHeader(zipHeader)
		if err != nil {
			return err
		}
		var copyDest io.Writer = w
		if neededTargets[stored] {
			targetSpool, exists := targetSpools[stored]
			if !exists {
				targetSpool, err = os.CreateTemp("", "snowman-deb-hardlink-*")
				if err != nil {
					return fmt.Errorf("create hardlink target spool: %w", err)
				}
				targetSpools[stored] = targetSpool
			}
			copyDest = io.MultiWriter(w, targetSpool)
		}
		if _, err := io.Copy(copyDest, tr); err != nil {
			return err
		}
	}
	// Materialize hardlinks as copies of their targets from the
	// per-target spools captured during the copy pass above: no
	// further decompression or tar scan per hardlink. Link order is
	// sorted for determinism (previously map-iteration order).
	missingTargets := []string{}
	for targetName := range neededTargets {
		if _, ok := targetSpools[targetName]; !ok {
			missingTargets = append(missingTargets, targetName)
		}
	}
	if len(missingTargets) > 0 {
		sort.Strings(missingTargets)
		//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
		return fmt.Errorf("Debian hardlink target %q not found in payload", missingTargets[0])
	}
	linkNames := make([]string, 0, len(hardlinks))
	for linkName := range hardlinks {
		linkNames = append(linkNames, linkName)
	}
	sort.Strings(linkNames)
	for _, linkName := range linkNames {
		targetSpool := targetSpools[hardlinks[linkName]]
		if _, err := targetSpool.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("seek hardlink target spool: %w", err)
		}
		zipHeader := &zip.FileHeader{Name: linkName, Method: zip.Deflate}
		zipHeader.SetMode(fileModeForZip(metas[linkName].mode))
		w, err := zw.CreateHeader(zipHeader)
		if err != nil {
			return err
		}
		if _, err := io.Copy(w, targetSpool); err != nil {
			return err
		}
	}
	for _, scriptName := range maintainerScripts {
		if err := write("maintainer/"+scriptName, maintainerContents[scriptName], 0o755); err != nil {
			return err
		}
	}
	return zw.Close()
}
