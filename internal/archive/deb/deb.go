package deb

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/platform"
	toml "github.com/oversonv/snowman/internal/toml"
	"github.com/oversonv/snowman/internal/version"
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

type ArMember struct {
	Name string
	Data []byte
}

type debPayloadFile struct {
	data  []byte
	mode  osFileMode
	isDir bool
}

// osFileMode is kept as a uint32 here so the parser does not depend on host
// permission semantics when building a store archive.
type osFileMode uint32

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
				return fmt.Errorf("Debian archive contains duplicate debian-binary members")
			}
			binaryVersionFound = true
			if strings.TrimSpace(string(member.Data)) != "2.0" {
				return fmt.Errorf("unsupported Debian binary package version %q", strings.TrimSpace(string(member.Data)))
			}
		case strings.HasPrefix(member.Name, "control.tar"):
			if controlFound {
				return fmt.Errorf("Debian archive contains duplicate control.tar members")
			}
			controlFound = true
			controlArchive, controlName = member.Data, member.Name
		case strings.HasPrefix(member.Name, "data.tar"):
			if dataFound {
				return fmt.Errorf("Debian archive contains duplicate data.tar members")
			}
			dataFound = true
			dataArchive, dataName = member.Data, member.Name
		}
	}
	if !binaryVersionFound || !controlFound || !dataFound || len(controlArchive) == 0 || len(dataArchive) == 0 {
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
			mode := uint32(header.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			switch header.Typeflag {
			case tar.TypeDir:
				if _, exists := metas[stored]; exists {
					return nil, nil, nil, 0, fmt.Errorf("duplicate normalized payload path %q", stored)
				}
				metas[stored] = payloadMeta{mode: mode, isDir: true}
				order = append(order, stored)
			case tar.TypeReg, tar.TypeRegA:
				if header.Size < 0 || header.Size > maxDebPayloadSize {
					return nil, nil, nil, 0, fmt.Errorf("invalid data.tar member size for %q", name)
				}
				total += header.Size
				if total > maxDebPayloadSize {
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
					return nil, nil, nil, 0, fmt.Errorf("duplicate normalized payload path %q", stored)
				}
				metas[stored] = payloadMeta{mode: mode, sha: hex.EncodeToString(hasher.Sum(nil)), size: header.Size}
				order = append(order, stored)
			case tar.TypeSymlink:
				target, targetErr := normalizeDebSymlinkTarget(stored, name, header.Linkname)
				if targetErr != nil || !platform.SafeSymlinkTarget(stored, target) {
					return nil, nil, nil, 0, fmt.Errorf("unsafe Debian symlink %q -> %q", stored, header.Linkname)
				}
				if _, exists := metas[stored]; exists {
					return nil, nil, nil, 0, fmt.Errorf("duplicate normalized payload path %q", stored)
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
				hardlinks[stored] = mappedTarget
				order = append(order, stored)
				metas[stored] = payloadMeta{mode: mode}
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
		for linkName, targetName := range hardlinks {
			target, ok := metas[targetName]
			if !ok || target.isDir || target.isLink {
				return nil, nil, nil, 0, fmt.Errorf("Debian hardlink target %q is missing or is not a regular file", targetName)
			}
			// Each hardlink is materialized as a full copy, so charge
			// the target size against the payload budget
			// here, before any zip output is written.
			if target.size > maxDebPayloadSize-total {
				return nil, nil, nil, 0, fmt.Errorf("Debian payload exceeds size limit")
			}
			total += target.size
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
		meta, known := metas[stored]
		if !known {
			return fmt.Errorf("unexpected payload entry %q in second pass", stored)
		}
		mode := meta.mode
		if header.Typeflag == tar.TypeDir {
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

func decompressStream(ctx context.Context, raw []byte, memberName string) (io.ReadCloser, error) {
	switch {
	case strings.HasSuffix(memberName, ".gz"):
		return gzip.NewReader(bytes.NewReader(raw))
	case strings.HasSuffix(memberName, ".bz2"):
		return io.NopCloser(bzip2.NewReader(bytes.NewReader(raw))), nil
	case strings.HasSuffix(memberName, ".xz"):
		return startExternalDecompressStream(ctx, raw, "xz")
	case strings.HasSuffix(memberName, ".zst"):
		return startExternalDecompressStream(ctx, raw, "zstd")
	default:
		return io.NopCloser(bytes.NewReader(raw)), nil
	}
}

type xzStream struct {
	reader io.Reader
	cmd    *exec.Cmd
	cancel context.CancelFunc
}

func (s *xzStream) Read(p []byte) (int, error) { return s.reader.Read(p) }
func (s *xzStream) Close() error {
	s.cancel()
	return s.cmd.Wait()
}

// startExternalDecompressStream starts "<tool> -dc" streaming decompression
// of raw (xz or zstd), mirroring the original xz streaming path.
func startExternalDecompressStream(ctx context.Context, raw []byte, toolName string) (io.ReadCloser, error) {
	tool, err := exec.LookPath(toolName)
	if err != nil {
		return nil, fmt.Errorf("%s is required to read %s-compressed Debian archives", toolName, toolName)
	}
	pipeCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(pipeCtx, tool, "-dc", "--")
	cmd.Stdin = bytes.NewReader(raw)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%s decompression failed: %w", toolName, err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("%s decompression failed: %w", toolName, err)
	}
	return &xzStream{reader: stdout, cmd: cmd, cancel: cancel}, nil
}

// ReadDebAr parses an ar archive from raw .deb bytes.
func ReadDebAr(raw []byte) ([]ArMember, error) {
	if len(raw) < 8 || string(raw[:8]) != "!<arch>\n" {
		return nil, fmt.Errorf("invalid Debian ar archive signature")
	}
	members := []ArMember{}
	var stringTable []byte
	for offset := 8; offset < len(raw); {
		if len(members) >= 4096 {
			return nil, fmt.Errorf("ar archive contains too many members")
		}
		if len(raw)-offset < 60 {
			return nil, fmt.Errorf("truncated ar member header")
		}
		header := raw[offset : offset+60]
		if string(header[58:60]) != "`\n" {
			return nil, fmt.Errorf("invalid ar member trailer")
		}
		nameField := strings.TrimSpace(string(header[:16]))
		if nameField == "" {
			return nil, fmt.Errorf("ar member has an empty name")
		}
		for _, field := range []struct {
			name string
			text string
			base int
		}{{"mtime", string(header[16:28]), 10}, {"uid", string(header[28:34]), 10}, {"gid", string(header[34:40]), 10}, {"mode", string(header[40:48]), 8}} {
			value := strings.TrimSpace(field.text)
			if value == "" {
				continue
			}
			if _, parseErr := strconv.ParseUint(value, field.base, 64); parseErr != nil {
				return nil, fmt.Errorf("invalid ar member %s field %q", field.name, value)
			}
		}
		sizeText := strings.TrimSpace(string(header[48:58]))
		size, err := strconv.ParseInt(sizeText, 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("invalid ar member size %q", sizeText)
		}
		start := offset + 60
		end := int64(start) + size
		if end < int64(start) || end > int64(len(raw)) {
			return nil, fmt.Errorf("ar member exceeds archive bounds")
		}
		content := raw[start:int(end)]
		switch {
		case nameField == "//":
			stringTable = append([]byte(nil), content...)
		case nameField == "/" || nameField == "__.SYMDEF" || nameField == "__.SYMDEF SORTED":
			// Symbol tables are not package payload.
		case strings.HasPrefix(nameField, "#1/"):
			nameLength, e := strconv.Atoi(strings.TrimPrefix(nameField, "#1/"))
			if e != nil || nameLength < 0 || nameLength > len(content) {
				return nil, fmt.Errorf("invalid BSD ar extended filename")
			}
			members = append(members, ArMember{Name: string(content[:nameLength]), Data: content[nameLength:]})
		case strings.HasPrefix(nameField, "/") && len(nameField) > 1:
			offsetValue, e := strconv.Atoi(strings.TrimPrefix(nameField, "/"))
			if e != nil || offsetValue < 0 || offsetValue >= len(stringTable) {
				return nil, fmt.Errorf("invalid GNU ar filename reference")
			}
			endName := bytes.IndexByte(stringTable[offsetValue:], '\n')
			if endName < 0 {
				return nil, fmt.Errorf("unterminated GNU ar filename")
			}
			name := strings.TrimSuffix(strings.TrimSuffix(string(stringTable[offsetValue:offsetValue+endName]), "/"), "\r")
			members = append(members, ArMember{Name: name, Data: content})
		default:
			name := strings.TrimSuffix(nameField, "/")
			members = append(members, ArMember{Name: name, Data: content})
		}
		offset = int(end)
		if offset%2 != 0 {
			if offset >= len(raw) || raw[offset] != '\n' {
				return nil, fmt.Errorf("missing or invalid ar member alignment padding")
			}
			offset++
		}
	}
	return members, nil
}

// DecompressDebTar decompresses a control.tar.* or data.tar.* member.
func DecompressDebTar(ctx context.Context, raw []byte, memberName string, limit int64) ([]byte, error) {
	var reader io.Reader
	switch {
	case strings.HasSuffix(memberName, ".tar"):
		if int64(len(raw)) > limit {
			return nil, fmt.Errorf("uncompressed tar exceeds size limit")
		}
		return raw, nil
	case strings.HasSuffix(memberName, ".tar.gz") || strings.HasSuffix(memberName, ".tgz"):
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		reader = gz
	case strings.HasSuffix(memberName, ".tar.bz2"):
		reader = bzip2.NewReader(bytes.NewReader(raw))
	case strings.HasSuffix(memberName, ".tar.xz") || strings.HasSuffix(memberName, ".tar.lzma"):
		return RunXZDecompress(ctx, raw, limit)
	case strings.HasSuffix(memberName, ".tar.zst"):
		return RunZstdDecompress(ctx, raw, limit)
	default:
		return nil, fmt.Errorf("unsupported Debian tar compression: %s", memberName)
	}
	result, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(result)) > limit {
		return nil, fmt.Errorf("decompressed tar exceeds size limit")
	}
	return result, nil
}

var errDecompressedOutputLimit = errors.New("decompressed output exceeds size limit")

type limitedOutput struct {
	buffer bytes.Buffer
	limit  int64
}

func (w *limitedOutput) Write(data []byte) (int, error) {
	if int64(w.buffer.Len())+int64(len(data)) > w.limit {
		return 0, errDecompressedOutputLimit
	}
	return w.buffer.Write(data)
}

// RunXZDecompress decompresses raw xz/lzma data with a strict output byte limit.
func RunXZDecompress(parent context.Context, raw []byte, limit int64) ([]byte, error) {
	return runLimitedExternalDecompress(parent, raw, limit, "xz")
}

// RunZstdDecompress decompresses raw zstd data with a strict output byte limit.
func RunZstdDecompress(parent context.Context, raw []byte, limit int64) ([]byte, error) {
	return runLimitedExternalDecompress(parent, raw, limit, "zstd")
}

func runLimitedExternalDecompress(parent context.Context, raw []byte, limit int64, toolName string) ([]byte, error) {
	if parent == nil {
		parent = context.Background()
	}
	if limit <= 0 {
		return nil, fmt.Errorf("invalid decompressed output limit")
	}
	tool, err := exec.LookPath(toolName)
	if err != nil {
		return nil, fmt.Errorf("%s is required to read %s-compressed Debian archives", toolName, toolName)
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, "-dc", "--")
	cmd.Stdin = bytes.NewReader(raw)
	output := &limitedOutput{limit: limit}
	var stderr limitedOutput
	stderr.limit = 64 << 10
	cmd.Stdout = output
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, errDecompressedOutputLimit) {
			return nil, errDecompressedOutputLimit
		}
		if stderr.buffer.Len() > 0 {
			return nil, fmt.Errorf("%s decompression failed: %w: %s", toolName, err, strings.TrimSpace(stderr.buffer.String()))
		}
		return nil, fmt.Errorf("%s decompression failed: %w", toolName, err)
	}
	return output.buffer.Bytes(), nil
}

// ReadDebControlTar extracts the control file from a decompressed control.tar.
// Maintainer scripts are intentionally not returned by this compatibility
// helper; callers that need to report skipped hooks should use
// ReadDebControlTarMetadata.
func ReadDebControlTar(raw []byte) ([]byte, error) {
	control, _, _, err := ReadDebControlTarMetadata(raw)
	return control, err
}

// ReadDebControlTarMetadata extracts the Debian control file and returns the
// names of maintainer scripts/triggers found beside it. Snowman records these
// names for user visibility but never executes package-provided scripts:
// installs are declarative (unpack + profile switch), like `nix profile install`.
func ReadDebControlTarMetadata(raw []byte) ([]byte, map[string][]byte, []string, error) {
	tr := tar.NewReader(bytes.NewReader(raw))
	var control []byte
	maintainerScripts := []string{}
	scriptContents := map[string][]byte{}
	seenScripts := map[string]bool{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, nil, fmt.Errorf("invalid control.tar archive: %w", err)
		}
		name, normalizeErr := normalizeDebPayloadPath(header.Name)
		if normalizeErr != nil {
			return nil, nil, nil, fmt.Errorf("invalid control.tar path: %w", normalizeErr)
		}
		baseName := path.Base(name)
		switch baseName {
		case "preinst", "postinst", "prerm", "postrm", "config", "triggers":
			// Debian control members are top-level files (usually prefixed by
			// ./). Do not mistake a nested payload-like filename for a hook.
			if name != baseName {
				continue
			}
			if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
				return nil, nil, nil, fmt.Errorf("Debian maintainer member %q is not a regular file", baseName)
			}
			if seenScripts[baseName] {
				return nil, nil, nil, fmt.Errorf("control.tar contains duplicate maintainer member %q", baseName)
			}
			seenScripts[baseName] = true
			maintainerScripts = append(maintainerScripts, baseName)
			content, err := io.ReadAll(io.LimitReader(tr, maxDebControlSize+1))
			if err != nil {
				return nil, nil, nil, err
			}
			if int64(len(content)) > maxDebControlSize {
				return nil, nil, nil, fmt.Errorf("Debian maintainer script %q exceeds size limit", baseName)
			}
			scriptContents[baseName] = content
		case "control":
			if control != nil {
				return nil, nil, nil, fmt.Errorf("control.tar contains duplicate control files")
			}
			if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
				return nil, nil, nil, fmt.Errorf("Debian control member is not a regular file")
			}
			content, err := io.ReadAll(io.LimitReader(tr, maxDebControlSize+1))
			if err != nil {
				return nil, nil, nil, err
			}
			if int64(len(content)) > maxDebControlSize {
				return nil, nil, nil, fmt.Errorf("Debian control file exceeds size limit")
			}
			control = content
		}
	}
	if control == nil {
		return nil, nil, nil, fmt.Errorf("control.tar does not contain a control file")
	}
	sort.Strings(maintainerScripts)
	return control, scriptContents, maintainerScripts, nil
}

func readDebDataTar(raw []byte) (map[string]debPayloadFile, error) {
	tr := tar.NewReader(bytes.NewReader(raw))
	files := map[string]debPayloadFile{}
	links := []struct {
		name, target string
		mode         uint32
	}{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid data.tar archive: %w", err)
		}
		name, err := normalizeDebPayloadPath(header.Name)
		if err != nil {
			return nil, err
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
			return nil, err
		}
		mode := uint32(header.Mode) & 0o777
		if mode == 0 {
			mode = 0o644
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if _, exists := files[stored]; exists {
				return nil, fmt.Errorf("duplicate normalized payload path %q", stored)
			}
			files[stored] = debPayloadFile{mode: osFileMode(mode), isDir: true}
		case tar.TypeReg, tar.TypeRegA:
			if header.Size < 0 || header.Size > maxDebPayloadSize {
				return nil, fmt.Errorf("invalid data.tar member size for %q", name)
			}
			content, err := io.ReadAll(io.LimitReader(tr, maxDebPayloadSize+1))
			if err != nil {
				return nil, err
			}
			if int64(len(content)) > maxDebPayloadSize || int64(len(content)) != header.Size {
				return nil, fmt.Errorf("invalid data.tar member contents for %q", name)
			}
			if _, exists := files[stored]; exists {
				return nil, fmt.Errorf("duplicate normalized payload path %q", stored)
			}
			files[stored] = debPayloadFile{data: content, mode: osFileMode(mode)}
		case tar.TypeSymlink:
			target, targetErr := normalizeDebSymlinkTarget(stored, name, header.Linkname)
			if targetErr != nil || !platform.SafeSymlinkTarget(stored, target) {
				return nil, fmt.Errorf("unsafe Debian symlink %q -> %q", stored, header.Linkname)
			}
			if _, exists := files[stored]; exists {
				return nil, fmt.Errorf("duplicate normalized payload path %q", stored)
			}
			files[stored] = debPayloadFile{data: []byte(target), mode: osFileMode(0o120000)}
		case tar.TypeLink:
			target, targetErr := normalizeDebPayloadPath(header.Linkname)
			if targetErr != nil {
				return nil, targetErr
			}
			mappedTarget, targetErr := mapDebPayloadPath(target)
			if targetErr != nil {
				return nil, targetErr
			}
			links = append(links, struct {
				name, target string
				mode         uint32
			}{stored, mappedTarget, mode})
		default:
			return nil, fmt.Errorf("unsupported special Debian payload entry %q (type %d)", name, header.Typeflag)
		}
	}
	for _, link := range links {
		target, ok := files[link.target]
		if !ok || target.isDir || target.mode&0o170000 == 0o120000 {
			return nil, fmt.Errorf("Debian hardlink target %q is missing or is not a regular file", link.target)
		}
		if _, exists := files[link.name]; exists {
			return nil, fmt.Errorf("duplicate normalized payload path %q", link.name)
		}
		files[link.name] = debPayloadFile{data: target.data, mode: osFileMode(link.mode)}
	}
	return files, nil
}

func normalizeDebPayloadPath(raw string) (string, error) {
	if raw == "" || strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("unsafe absolute or empty Debian payload path %q", raw)
	}
	value := raw
	for strings.HasPrefix(value, "./") {
		value = strings.TrimPrefix(value, "./")
	}
	clean := path.Clean(value)
	if clean == "." || clean == "" {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("Debian payload path escapes package root: %q", raw)
	}
	return clean, nil
}

func trimAndroidAppPrefix(raw string) (string, bool) {
	if strings.HasPrefix(raw, "data/data/") {
		rest := strings.TrimPrefix(raw, "data/data/")
		if idx := strings.Index(rest, "/files/usr/"); idx > 0 {
			return rest[idx+len("/files/usr/"):], true
		}
	}
	if strings.HasPrefix(raw, "data/user/") {
		rest := strings.TrimPrefix(raw, "data/user/")
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			appRest := rest[slash+1:]
			if idx := strings.Index(appRest, "/files/usr/"); idx > 0 {
				return appRest[idx+len("/files/usr/"):], true
			}
		}
	}
	return raw, false
}

func isAndroidAppUsrRoot(raw string) bool {
	if strings.HasPrefix(raw, "data/data/") && strings.HasSuffix(raw, "/files/usr") {
		return strings.Count(raw, "/") == 4
	}
	if strings.HasPrefix(raw, "data/user/") && strings.HasSuffix(raw, "/files/usr") {
		return strings.Count(raw, "/") == 5
	}
	return false
}

func mapDebPayloadPath(raw string) (string, error) {
	value, termuxPath := trimAndroidAppPrefix(raw)
	if strings.HasPrefix(value, "usr/") {
		value = strings.TrimPrefix(value, "usr/")
	}
	if value == "" || value == "." || value == ".." || strings.HasPrefix(value, "../") {
		return "", fmt.Errorf("invalid Debian payload path %q", raw)
	}
	parts := strings.Split(value, "/")
	switch parts[0] {
	case "bin", "sbin", "games":
		remaining := strings.TrimPrefix(value, parts[0])
		remaining = strings.TrimPrefix(remaining, "/")
		if remaining == "" {
			return "", fmt.Errorf("invalid Debian binary payload path %q", raw)
		}
		return "payload/bin/" + remaining, nil
	}
	if termuxPath {
		return "payload/usr/" + path.Clean(value), nil
	}
	if strings.HasPrefix(raw, "usr/") {
		return "payload/usr/" + path.Clean(value), nil
	}
	return "payload/" + path.Clean(value), nil
}

func mapDebPayloadDirectoryPath(raw string) (string, bool) {
	if isAndroidAppUsrRoot(raw) {
		return "payload/usr", true
	}
	value, _ := trimAndroidAppPrefix(raw)
	if strings.HasPrefix(value, "usr/") {
		value = strings.TrimPrefix(value, "usr/")
	}

	switch value {
	case "bin", "sbin", "games":
		return "payload/bin", true
	default:
		return "", false
	}
}

func normalizeDebSymlinkTarget(storedName, originalName, rawTarget string) (string, error) {
	var mappedTarget string
	if strings.HasPrefix(rawTarget, "/") {
		_, isAppPrefix := trimAndroidAppPrefix(strings.TrimPrefix(rawTarget, "/"))
		allowed := isAppPrefix ||
			strings.HasPrefix(rawTarget, "/usr/") || strings.HasPrefix(rawTarget, "/bin/") ||
			strings.HasPrefix(rawTarget, "/sbin/") || strings.HasPrefix(rawTarget, "/etc/") ||
			strings.HasPrefix(rawTarget, "/lib/") || strings.HasPrefix(rawTarget, "/lib64/")
		if !allowed {
			return "", fmt.Errorf("absolute symlink target is outside a supported package prefix")
		}
		target, err := mapDebPayloadPath(strings.TrimPrefix(rawTarget, "/"))
		if err != nil {
			return "", err
		}
		mappedTarget = target
	} else {
		if strings.Contains(rawTarget, "\\") || rawTarget == "" {
			return "", fmt.Errorf("invalid symlink target")
		}
		resolved := path.Clean(path.Join(path.Dir(originalName), rawTarget))
		normalized, err := normalizeDebPayloadPath(resolved)
		if err != nil {
			return "", fmt.Errorf("relative symlink target escapes package root")
		}
		mappedTarget, err = mapDebPayloadPath(normalized)
		if err != nil {
			return "", err
		}
	}
	relative, err := filepath.Rel(filepath.FromSlash(path.Dir(storedName)), filepath.FromSlash(mappedTarget))
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(relative), nil
}

func fileModeForZip(mode uint32) os.FileMode {
	if mode&0o170000 == 0o120000 {
		return os.ModeSymlink | 0o777
	}
	return os.FileMode(mode & 0o777)
}

func debArchitectureMatches(arch string) bool {
	if arch == "all" {
		return true
	}
	return arch == platform.DebianArchitecture()
}

// GoArchitectureForDebian maps a Debian architecture name to a Go GOARCH value.
func GoArchitectureForDebian(arch string) string {
	if arch == "all" {
		return "all"
	}
	switch arch {
	case "aarch64", "arm64":
		return "arm64"
	case "arm", "armhf", "armel":
		return "arm"
	case "i686", "i386":
		return "386"
	case "x86_64", "amd64":
		return "amd64"
	default:
		return arch
	}
}

// ParseDependencies parses Debian Pre-Depends / Depends / Conflicts fields.
func ParseDependencies(fields ...string) ([]string, error) {
	result := []string{}
	for _, raw := range fields {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		for _, group := range strings.Split(raw, ",") {
			alternatives := []string{}
			for _, rawAlternative := range strings.Split(group, "|") {
				alternative := strings.TrimSpace(rawAlternative)
				filtered, applies, err := FilterDebianArchitectureRestriction(alternative, platform.DebianArchitecture(), platform.GOOS)
				if err != nil {
					return nil, err
				}
				if !applies {
					continue
				}
				name, constraint, qualApplies, err := parseDebDependencyAlternative(filtered, platform.DebianArchitecture())
				if err != nil {
					return nil, err
				}
				if !qualApplies {
					continue
				}
				alternatives = append(alternatives, name+constraint)
			}
			if len(alternatives) > 0 {
				result = append(result, strings.Join(alternatives, " | "))
			}
		}
	}
	return result, nil
}

// FilterDebianArchitectureRestriction evaluates Debian architecture restrictions
// and build-profile restrictions on a dependency alternative (Policy 7.1).
// Architecture groups `[...]` and build-profile groups `<...>` may appear in
// any order and are combined with AND semantics across groups; within an
// architecture group positive patterns are OR, negated patterns veto. Build
// profiles are evaluated against the empty active set (snowman activates no
// profiles): a positive term makes the alternative inapplicable, a negated
// term `<!p>` keeps it applicable, matching dpkg with no profiles enabled.
// The returned string has all restriction groups removed.
func FilterDebianArchitectureRestriction(raw, architecture, operatingSystem string) (string, bool, error) {
	core, archGroups, profileGroups, err := extractDependencyRestrictions(raw)
	if err != nil {
		return "", false, err
	}
	applies := true
	for _, conditions := range archGroups {
		positiveMatch := false
		hasPositive := false
		negativeMatch := false
		for _, condition := range conditions {
			negative := strings.HasPrefix(condition, "!")
			pattern := strings.TrimPrefix(condition, "!")
			matched := matchDebianArchitecturePattern(pattern, architecture, operatingSystem)
			if negative {
				negativeMatch = negativeMatch || matched
			} else {
				hasPositive = true
				positiveMatch = positiveMatch || matched
			}
		}
		if negativeMatch || (hasPositive && !positiveMatch) {
			applies = false
		}
	}
	for _, terms := range profileGroups {
		for _, term := range terms {
			if !strings.HasPrefix(term, "!") {
				applies = false
			}
		}
	}
	return strings.TrimSpace(core), applies, nil
}

// extractDependencyRestrictions removes [...] and <...> groups (outside any
// parenthesized version constraint, where `<`/`>` are operators) and returns
// their contents in order of appearance.
func extractDependencyRestrictions(raw string) (string, [][]string, [][]string, error) {
	var archGroups, profileGroups [][]string
	var core strings.Builder
	inParen := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inParen {
			core.WriteByte(ch)
			if ch == ')' {
				inParen = false
			}
			continue
		}
		switch ch {
		case '(':
			inParen = true
			core.WriteByte(ch)
		case ']':
			return "", nil, nil, fmt.Errorf("invalid Debian architecture restriction %q", raw)
		case '[', '<':
			closer := byte(']')
			if ch == '<' {
				closer = '>'
			}
			end := strings.IndexByte(raw[i+1:], closer)
			if end < 0 {
				return "", nil, nil, fmt.Errorf("invalid Debian restriction %q", raw)
			}
			content := raw[i+1 : i+1+end]
			if strings.ContainsAny(content, "[]<>()") || strings.Contains(content, "((") {
				return "", nil, nil, fmt.Errorf("invalid Debian restriction %q", raw)
			}
			fields := strings.Fields(content)
			if len(fields) == 0 {
				return "", nil, nil, fmt.Errorf("empty Debian restriction %q", raw)
			}
			for _, field := range fields {
				if err := validateRestrictionTerm(field, ch == '<'); err != nil {
					return "", nil, nil, fmt.Errorf("invalid Debian restriction %q", raw)
				}
			}
			if ch == '[' {
				archGroups = append(archGroups, fields)
			} else {
				profileGroups = append(profileGroups, fields)
			}
			i += end + 1
			core.WriteByte(' ')
		default:
			core.WriteByte(ch)
		}
	}
	if inParen {
		return "", nil, nil, fmt.Errorf("invalid Debian dependency %q", raw)
	}
	return core.String(), archGroups, profileGroups, nil
}

func validateRestrictionTerm(term string, profile bool) error {
	name := strings.TrimPrefix(term, "!")
	if name == "" || strings.HasPrefix(name, "!") {
		return fmt.Errorf("invalid restriction term")
	}
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || (!profile && (r == '*' || r == '.'))
		if !ok || (i == 0 && (r == '-' || r == '_')) {
			return fmt.Errorf("invalid restriction term")
		}
	}
	return nil
}

// canonicalArchCPU folds alias spellings of the same Debian CPU architecture.
func canonicalArchCPU(arch string) string {
	switch strings.ToLower(arch) {
	case "aarch64":
		return "arm64"
	case "x86_64":
		return "amd64"
	case "i686":
		return "i386"
	default:
		return strings.ToLower(arch)
	}
}

func matchDebianArchitecturePattern(pattern, architecture, operatingSystem string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	arch := strings.ToLower(strings.TrimSpace(architecture))
	osName := strings.ToLower(operatingSystem)
	if osName == "android" {
		osName = "linux"
	}
	archOS, archCPU := osName, arch
	if i := strings.Index(arch, "-"); i >= 0 {
		archOS, archCPU = arch[:i], arch[i+1:]
	}
	archCPU = canonicalArchCPU(archCPU)
	if p == "any" || p == "*" || p == arch {
		return true
	}
	if i := strings.Index(p, "-"); i >= 0 {
		pOS, pCPU := p[:i], p[i+1:]
		osMatch := pOS == "any" || pOS == "*" || pOS == archOS
		cpuMatch := pCPU == "any" || pCPU == "*" || canonicalArchCPU(pCPU) == archCPU
		return osMatch && cpuMatch
	}
	return canonicalArchCPU(p) == archCPU || p == archOS
}

// archQualifierApplies evaluates a Policy 7.1 multi-arch qualifier (`:any`,
// `:native`, `:all`, or a specific architecture) against the host arch.
func archQualifierApplies(qualifier, architecture string) (bool, error) {
	q := strings.ToLower(strings.TrimSpace(qualifier))
	if q == "" {
		return false, fmt.Errorf("empty Debian architecture qualifier")
	}
	for _, r := range q {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false, fmt.Errorf("invalid Debian architecture qualifier %q", qualifier)
		}
	}
	switch q {
	case "any", "native", "all":
		return true, nil
	}
	return canonicalArchCPU(q) == canonicalArchCPU(architecture), nil
}

func parseDebDependencyAlternative(raw, architecture string) (string, string, bool, error) {
	if raw == "" {
		return "", "", false, fmt.Errorf("empty Debian dependency alternative")
	}
	name := raw
	constraint := ""
	qualifier := ""
	if open := strings.Index(raw, "("); open >= 0 {
		name = strings.TrimSpace(raw[:open])
		rest := raw[open+1:]
		closeIdx := strings.IndexByte(rest, ')')
		if closeIdx < 0 {
			return "", "", false, fmt.Errorf("invalid Debian dependency %q", raw)
		}
		after := strings.TrimSpace(rest[closeIdx+1:])
		if strings.HasPrefix(after, ":") {
			qualifier = strings.TrimSpace(after[1:])
			if strings.ContainsAny(qualifier, " \t\n\r") {
				return "", "", false, fmt.Errorf("invalid Debian dependency %q", raw)
			}
		} else if after != "" {
			return "", "", false, fmt.Errorf("invalid Debian dependency constraint %q", raw)
		}
		parts := strings.Fields(strings.TrimSpace(rest[:closeIdx]))
		if len(parts) == 1 {
			// Whitespace between operator and version is optional for dpkg.
			for _, prefix := range []string{"<<", ">>", "<=", ">=", "<", ">", "="} {
				if strings.HasPrefix(parts[0], prefix) && len(parts[0]) > len(prefix) {
					parts = []string{prefix, strings.TrimPrefix(parts[0], prefix)}
					break
				}
			}
		}
		if len(parts) != 2 {
			return "", "", false, fmt.Errorf("invalid Debian dependency constraint %q", raw)
		}
		// "<" and ">" are the legacy dpkg spellings of "<=" and ">=".
		op := map[string]string{"=": "==", ">=": ">=", "<=": "<=", ">>": ">", "<<": "<", ">": ">=", "<": "<="}[parts[0]]
		if op == "" || !version.ParseDebian(parts[1]).Valid {
			return "", "", false, fmt.Errorf("unsupported Debian dependency constraint %q", raw)
		}
		constraint = op + parts[1]
	} else if strings.ContainsAny(raw, "()") {
		return "", "", false, fmt.Errorf("invalid Debian dependency %q", raw)
	}
	if colon := strings.Index(name, ":"); colon >= 0 {
		if qualifier != "" {
			return "", "", false, fmt.Errorf("duplicate Debian architecture qualifier %q", raw)
		}
		qualifier = name[colon+1:]
		if strings.Contains(qualifier, ":") {
			return "", "", false, fmt.Errorf("invalid Debian architecture qualifier %q", raw)
		}
		name = name[:colon]
	}
	if qualifier != "" || strings.Contains(raw, ":") {
		applies, err := archQualifierApplies(qualifier, architecture)
		if err != nil {
			return "", "", false, err
		}
		if !applies {
			return "", "", false, nil
		}
	}
	name = strings.TrimSpace(name)
	if !version.IsValidPackageName(name) {
		return "", "", false, fmt.Errorf("invalid Debian dependency package name %q", name)
	}
	return name, constraint, true, nil
}
