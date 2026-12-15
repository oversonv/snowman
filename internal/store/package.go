package store

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/archive/deb"
	"github.com/oversonv/snowman/internal/archive/spkg"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	toml "github.com/oversonv/snowman/internal/toml"
	versionpkg "github.com/oversonv/snowman/internal/version"
)

const maxPackagePayloadSize = domain.MaxPackagePayloadSize

// contextErr returns ctx.Err() (nil for a nil/live context). Cancellation
// is returned bare (not wrapped in a formatted/AppError error) so callers
// preserve errors.Is(err, context.Canceled|DeadlineExceeded); the CLI's
// reportError maps those to exit 130.
func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// copyWithContext copies up to limit+1 bytes (so callers can detect
// overflow exactly as with io.LimitReader(src, limit+1)) checking ctx
// between 32 KiB chunks — the same buffer granularity io.Copy uses, so
// the check costs one atomic/mutex read per chunk and a single huge
// entry (512 MiB payload cap) stays cancellable mid-entry instead of
// only per-entry.
func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader, limit int64) (int64, error) {
	var written int64
	buf := make([]byte, 32<<10)
	for {
		if err := contextErr(ctx); err != nil {
			return written, err
		}
		remaining := limit + 1 - written
		if remaining <= 0 {
			return written, nil
		}
		chunk := buf
		if remaining < int64(len(buf)) {
			chunk = buf[:remaining]
		}
		n, readErr := src.Read(chunk)
		if n > 0 {
			if _, writeErr := dst.Write(chunk[:n]); writeErr != nil {
				return written, writeErr
			}
			written += int64(n)
		}
		if readErr == io.EOF {
			return written, nil
		}
		if readErr != nil {
			return written, readErr
		}
	}
}

var sha256HexPattern = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)

func ParsePackageTOML(raw []byte) (domain.PackageManifest, error) {
	m := domain.PackageManifest{Platform: "all", Architecture: "all", Dependencies: []string{}, Entrypoints: []string{}, MaintainerScripts: []string{}}
	doc, err := toml.Parse(string(raw))
	if err != nil {
		return m, err
	}
	if err := tomlRejectUnknownKeys(doc, "package"); err != nil {
		return m, err
	}
	packageValue, ok := doc["package"].(map[string]any)
	if !ok {
		return m, fmt.Errorf("package.toml requires [package], name and version")
	}
	if err := tomlRejectUnknownKeys(packageValue, "name", "version", "platform", "architecture", "dependencies", "entrypoints", "maintainer_scripts", "license"); err != nil {
		return m, err
	}
	var valid bool
	if m.Name, valid = tomlString(packageValue, "name"); !valid {
		return m, fmt.Errorf("package.toml requires [package], name and version")
	}
	if m.Version, valid = tomlString(packageValue, "version"); !valid {
		return m, fmt.Errorf("package.toml requires [package], name and version")
	}
	if value, exists := packageValue["platform"]; exists {
		m.Platform, valid = value.(string)
		if !valid {
			return m, fmt.Errorf("package.platform must be a TOML string")
		}
	}
	if value, exists := packageValue["architecture"]; exists {
		m.Architecture, valid = value.(string)
		if !valid {
			return m, fmt.Errorf("package.architecture must be a TOML string")
		}
	}
	if value, exists := packageValue["dependencies"]; exists {
		m.Dependencies, valid = tomlStringArray(value)
		if !valid {
			return m, fmt.Errorf("package.dependencies must be a TOML array of strings")
		}
	}
	if value, exists := packageValue["entrypoints"]; exists {
		m.Entrypoints, valid = tomlStringArray(value)
		if !valid {
			return m, fmt.Errorf("package.entrypoints must be a TOML array of strings")
		}
	}
	if value, exists := packageValue["license"]; exists {
		if text, ok := value.(string); ok {
			m.License = text
		}
	}
	if value, exists := packageValue["maintainer_scripts"]; exists {
		m.MaintainerScripts, valid = tomlStringArray(value)
		if !valid {
			return m, fmt.Errorf("package.maintainer_scripts must be a TOML array of strings")
		}
	}
	if !versionpkg.IsValidPackageName(m.Name) || !versionpkg.IsValid(m.Version) {
		return m, fmt.Errorf("package.toml requires a valid package name and Debian or PEP 440 version")
	}
	if m.Platform != "all" && m.Platform != platform.GOOS {
		return m, fmt.Errorf("package platform %q does not match %q", m.Platform, platform.GOOS)
	}
	if m.Architecture != "all" && m.Architecture != platform.GOARCH {
		return m, fmt.Errorf("package architecture %q does not match %q", m.Architecture, platform.GOARCH)
	}
	for _, dep := range m.Dependencies {
		if _, err := ParseDependencyGroup(dep); err != nil {
			return m, fmt.Errorf("invalid dependency %q: %w", dep, err)
		}
	}
	for _, entry := range m.Entrypoints {
		if !platform.SafeArchivePath(entry) || !strings.HasPrefix(filepath.ToSlash(entry), "payload/bin/") {
			return m, fmt.Errorf("invalid entrypoint %q", entry)
		}
	}
	for _, script := range m.MaintainerScripts {
		if !isKnownDebianMaintainerScript(script) {
			return m, fmt.Errorf("invalid maintainer script name %q", script)
		}
	}
	return m, nil
}

func isKnownDebianMaintainerScript(name string) bool {
	switch name {
	case "preinst", "postinst", "prerm", "postrm", "config", "triggers":
		return true
	default:
		return false
	}
}

func tomlRejectUnknownKeys(values map[string]any, allowed ...string) error {
	known := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		known[key] = true
	}
	for key := range values {
		if !known[key] {
			return fmt.Errorf("unknown TOML field %q", key)
		}
	}
	return nil
}

func tomlString(values map[string]any, key string) (string, bool) {
	value, exists := values[key]
	if !exists {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func tomlStringArray(value any) ([]string, bool) {
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	result := make([]string, len(items))
	for i, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		result[i] = text
	}
	return result, true
}

// spkgToZipBytes converts a .spkg byte slice to the internal zip
// layout in memory (parity with the deb []byte wrappers; the
// streaming file path is used by the app layer).
func spkgToZipBytes(ctx context.Context, raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := spkg.ToZipToWriter(ctx, bytes.NewReader(raw), &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func InspectPackageArchive(ctx context.Context, raw []byte) (domain.PackageManifest, []string, error) {
	if spkg.IsSpkgHeader(raw) {
		converted, err := spkgToZipBytes(ctx, raw)
		if err != nil {
			return domain.PackageManifest{}, nil, err
		}
		reader, err := zip.NewReader(bytes.NewReader(converted), int64(len(converted)))
		if err != nil {
			return domain.PackageManifest{}, nil, fmt.Errorf("invalid internal package staging archive: %w", err)
		}
		return inspectPackageZip(ctx, reader, false)
	}
	if bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		converted, err := deb.ToZip(ctx, raw)
		if err != nil {
			return domain.PackageManifest{}, nil, err
		}
		// The converted zip was generated in-process above (its
		// checksums.sha256 holds the digests deb conversion computed
		// from the very same payload bytes), so re-hashing its payload
		// files here would only recompute those digests (PERF-04).
		reader, err := zip.NewReader(bytes.NewReader(converted), int64(len(converted)))
		if err != nil {
			return domain.PackageManifest{}, nil, fmt.Errorf("invalid internal package staging archive: %w", err)
		}
		return inspectPackageZip(ctx, reader, false)
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return domain.PackageManifest{}, nil, fmt.Errorf("invalid internal package staging archive: %w", err)
	}
	return inspectPackageZip(ctx, reader, true)
}

// InspectPackageArchiveAt is InspectPackageArchive for a file-backed zip:
// the archive is read via ReaderAt and never loaded into memory whole.
func InspectPackageArchiveAt(ctx context.Context, r io.ReaderAt, size int64) (domain.PackageManifest, []string, error) {
	reader, err := zip.NewReader(r, size)
	if err != nil {
		return domain.PackageManifest{}, nil, fmt.Errorf("invalid internal package staging archive: %w", err)
	}
	return inspectPackageZip(ctx, reader, true)
}

// InspectGeneratedPackageArchiveAt is InspectPackageArchiveAt for a zip the
// caller generated in-process (e.g. deb.ToZipToWriter writing to a private
// temp file) from input whose integrity was already established. Such a
// zip's checksums.sha256 was computed by the generator from the same payload
// bytes it wrote, so re-inflating and re-hashing every regular payload file
// would only recompute those digests (PERF-04). All structural checks are
// retained: safe/duplicate paths, member allowlist, maintainer-script
// rules, manifest parsing, checksum-record completeness, entrypoint
// existence, the expanded-size limit, and symlink-target safety (symlink
// payloads are still read and hashed, since they are read anyway).
// Zip CRCs are still enforced when extraction (or any later read) inflates
// an entry, and the stored checksums.sha256 remains the reference for
// post-install verification of the extracted tree.
//
// Never use this for an externally supplied archive: there the per-file
// checksum re-verification in InspectPackageArchiveAt is the integrity
// check against that archive's own checksums.sha256.
func InspectGeneratedPackageArchiveAt(ctx context.Context, r io.ReaderAt, size int64) (domain.PackageManifest, []string, error) {
	reader, err := zip.NewReader(r, size)
	if err != nil {
		return domain.PackageManifest{}, nil, fmt.Errorf("invalid internal package staging archive: %w", err)
	}
	return inspectPackageZip(ctx, reader, false)
}

func inspectPackageZip(ctx context.Context, reader *zip.Reader, verifyPayloadChecksums bool) (domain.PackageManifest, []string, error) {
	if err := contextErr(ctx); err != nil {
		return domain.PackageManifest{}, nil, err
	}
	var err error
	files := map[string]*zip.File{}
	var packageTOML, checksums []byte
	var payloadSize int64
	for _, f := range reader.File {
		if err := contextErr(ctx); err != nil {
			return domain.PackageManifest{}, nil, err
		}
		name := filepath.ToSlash(f.Name)
		checkName := strings.TrimSuffix(name, "/")
		if !platform.SafeArchivePath(checkName) {
			return domain.PackageManifest{}, nil, fmt.Errorf("unsafe archive path %q", name)
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if _, exists := files[name]; exists {
			return domain.PackageManifest{}, nil, fmt.Errorf("duplicate archive path %q", name)
		}
		files[name] = f
		if name == "package.toml" {
			packageTOML, err = readZipFileLimitCtx(ctx, f, 64<<20)
			if err != nil {
				return domain.PackageManifest{}, nil, err
			}
		}
		if name == "checksums.sha256" {
			checksums, err = readZipFileLimitCtx(ctx, f, 64<<20)
			if err != nil {
				return domain.PackageManifest{}, nil, err
			}
		}
		if name != "package.toml" && name != "checksums.sha256" && !strings.HasPrefix(name, "payload/") && !strings.HasPrefix(name, "maintainer/") {
			return domain.PackageManifest{}, nil, fmt.Errorf("unexpected archive member %q", name)
		}
	}
	if packageTOML == nil || checksums == nil {
		return domain.PackageManifest{}, nil, fmt.Errorf("package.toml and checksums.sha256 are required")
	}
	manifest, err := ParsePackageTOML(packageTOML)
	if err != nil {
		return manifest, nil, err
	}
	allowedScripts := map[string]bool{}
	for _, script := range manifest.MaintainerScripts {
		allowedScripts[script] = true
	}
	for name, f := range files {
		if !strings.HasPrefix(name, "maintainer/") {
			continue
		}
		if !allowedScripts[path.Base(name)] || f.UncompressedSize64 > 256<<10 {
			return manifest, nil, fmt.Errorf("unexpected maintainer archive member %q", name)
		}
	}
	expected := map[string]string{}
	for _, line := range strings.Split(string(checksums), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) != 2 {
			return manifest, nil, fmt.Errorf("invalid checksums.sha256 entry")
		}
		digest := strings.TrimPrefix(parts[0], "*")
		name := strings.TrimPrefix(parts[1], "*")
		if !sha256HexPattern.MatchString(digest) || !strings.HasPrefix(name, "payload/") || !platform.SafeArchivePath(name) {
			return manifest, nil, fmt.Errorf("invalid checksum record")
		}
		if _, exists := expected[filepath.ToSlash(name)]; exists {
			return manifest, nil, fmt.Errorf("duplicate checksum record for %s", name)
		}
		expected[filepath.ToSlash(name)] = strings.ToLower(digest)
	}
	fileNames := make([]string, 0)
	for name, f := range files {
		if err := contextErr(ctx); err != nil {
			return manifest, nil, err
		}
		if !strings.HasPrefix(name, "payload/") {
			continue
		}
		rel := strings.TrimPrefix(name, "payload/")
		digest, ok := expected[name]
		if !ok {
			return manifest, nil, fmt.Errorf("missing checksum for %s", name)
		}
		if !verifyPayloadChecksums && f.Mode()&os.ModeSymlink == 0 {
			// Generated archive (see InspectGeneratedPackageArchiveAt):
			// the generator already hashed these bytes when writing
			// checksums.sha256. Enforce the size limit from the header
			// (extraction re-enforces it against actual bytes read)
			// without inflating/hashing the payload again.
			remaining := maxPackagePayloadSize - payloadSize
			if remaining < 0 || f.UncompressedSize64 > uint64(remaining) {
				return manifest, nil, fmt.Errorf("package payload exceeds the 512 MiB expanded size limit")
			}
			payloadSize += int64(f.UncompressedSize64)
			fileNames = append(fileNames, "payload/"+rel)
			continue
		}
		rc, e := f.Open()
		if e != nil {
			return manifest, nil, e
		}
		hasher := sha256.New()
		remainingLimit := maxPackagePayloadSize - payloadSize
		var written int64
		if f.Mode()&os.ModeSymlink != 0 {
			var buf bytes.Buffer
			_, readErr := copyWithContext(ctx, &buf, rc, remainingLimit)
			content := buf.Bytes()
			_ = rc.Close()
			if readErr != nil {
				return manifest, nil, readErr
			}
			written = int64(len(content))
			if written > remainingLimit {
				return manifest, nil, fmt.Errorf("package payload exceeds the 512 MiB expanded size limit")
			}
			if !platform.SafeSymlinkTarget(name, string(content)) {
				return manifest, nil, fmt.Errorf("unsafe package symlink %q -> %q", name, string(content))
			}
			_, _ = hasher.Write(content)
		} else {
			copied, copyErr := copyWithContext(ctx, hasher, rc, remainingLimit)
			_ = rc.Close()
			if copyErr != nil {
				return manifest, nil, copyErr
			}
			written = copied
			if written > remainingLimit {
				return manifest, nil, fmt.Errorf("package payload exceeds the 512 MiB expanded size limit")
			}
		}
		payloadSize += written
		if hex.EncodeToString(hasher.Sum(nil)) != digest {
			return manifest, nil, fmt.Errorf("checksum mismatch for %s", name)
		}
		fileNames = append(fileNames, "payload/"+rel)
	}
	for _, entry := range manifest.Entrypoints {
		if _, ok := files[filepath.ToSlash(entry)]; !ok {
			return manifest, nil, fmt.Errorf("entrypoint %s does not exist", entry)
		}
	}
	for name := range expected {
		full := name
		if !strings.HasPrefix(full, "payload/") {
			full = "payload/" + full
		}
		if _, ok := files[full]; !ok {
			return manifest, nil, fmt.Errorf("checksum references missing file %s", name)
		}
	}
	fileNames = append(fileNames, "package.toml", "checksums.sha256")
	sort.Strings(fileNames)
	return manifest, fileNames, nil
}

func ExtractMaintainerScripts(ctx context.Context, raw []byte, destination string, manifest domain.PackageManifest) error {
	if spkg.IsSpkgHeader(raw) {
		converted, err := spkgToZipBytes(ctx, raw)
		if err != nil {
			return err
		}
		raw = converted
	}
	if bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		converted, err := deb.ToZip(ctx, raw)
		if err != nil {
			return err
		}
		raw = converted
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return err
	}
	return extractMaintainerScriptsZip(ctx, reader, destination, manifest)
}

// ExtractMaintainerScriptsAt is ExtractMaintainerScripts for a file-backed zip.
func ExtractMaintainerScriptsAt(ctx context.Context, r io.ReaderAt, size int64, destination string, manifest domain.PackageManifest) error {
	reader, err := zip.NewReader(r, size)
	if err != nil {
		return err
	}
	return extractMaintainerScriptsZip(ctx, reader, destination, manifest)
}

func extractMaintainerScriptsZip(ctx context.Context, reader *zip.Reader, destination string, manifest domain.PackageManifest) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	absDestination, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	allowedScripts := map[string]bool{}
	for _, script := range manifest.MaintainerScripts {
		allowedScripts[script] = true
	}
	for _, f := range reader.File {
		if err := contextErr(ctx); err != nil {
			return err
		}
		name := filepath.ToSlash(f.Name)
		if !strings.HasPrefix(name, "maintainer/") || f.FileInfo().IsDir() {
			continue
		}
		if !allowedScripts[path.Base(name)] {
			return fmt.Errorf("unexpected maintainer archive member %q", name)
		}
		content, err := readZipFileLimitCtx(ctx, f, 256<<10)
		if err != nil {
			return err
		}
		target := filepath.Join(absDestination, "maintainer", path.Base(name))
		// SEC-11/SEC-01: unlike extractPackageZip (which validates parents
		// per member), this path previously wrote through any symlinked
		// maintainer/ parent; the Within variant rejects it.
		if err := platform.AtomicWriteFileWithin(absDestination, target, content, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func ExtractPackageArchive(ctx context.Context, raw []byte, destination string, manifest domain.PackageManifest) ([]string, error) {
	if spkg.IsSpkgHeader(raw) {
		converted, err := spkgToZipBytes(ctx, raw)
		if err != nil {
			return nil, err
		}
		raw = converted
	}
	if bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		converted, err := deb.ToZip(ctx, raw)
		if err != nil {
			return nil, err
		}
		raw = converted
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	return extractPackageZip(ctx, reader, destination, manifest)
}

// ExtractPackageArchiveAt is ExtractPackageArchive for a file-backed zip.
func ExtractPackageArchiveAt(ctx context.Context, r io.ReaderAt, size int64, destination string, manifest domain.PackageManifest) ([]string, error) {
	reader, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	return extractPackageZip(ctx, reader, destination, manifest)
}

// sanitizePayloadMode clamps an archive-supplied mode for on-disk use
// (SEC-08): Perm() drops the setuid/setgid/sticky and file-type bits
// os.FileMode carries outside the low 9 permission bits, and we
// additionally strip other-write (0o002) so a world-writable payload
// file/dir in a shared or root-owned store cannot be tampered with by
// another local user and then executed through a published launcher.
// Owner/group semantics (including exec) are preserved.
func sanitizePayloadMode(mode os.FileMode) os.FileMode {
	return mode.Perm() &^ 0o002
}

func extractPackageZip(ctx context.Context, reader *zip.Reader, destination string, manifest domain.PackageManifest) ([]string, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return nil, err
	}
	absDestination, err := filepath.Abs(destination)
	if err != nil {
		return nil, err
	}
	allowedScripts := map[string]bool{}
	for _, script := range manifest.MaintainerScripts {
		allowedScripts[script] = true
	}
	validateNoSymlinkParents := func(target string) error {
		absTarget, err := filepath.Abs(target)
		if err != nil {
			return err
		}
		return platform.ValidateNoSymlinkParents(absDestination, absTarget)
	}
	files := []string{"package.toml", "checksums.sha256"}
	var payloadSize int64
	for _, f := range reader.File {
		if err := contextErr(ctx); err != nil {
			return nil, err
		}
		name := filepath.ToSlash(f.Name)
		if (name == "package.toml" || name == "checksums.sha256") && !f.FileInfo().IsDir() {
			content, e := readZipFileLimitCtx(ctx, f, 64<<20)
			if e != nil {
				return nil, e
			}
			target := filepath.Join(destination, name)
			if e := validateNoSymlinkParents(target); e != nil {
				return nil, e
			}
			if e := platform.AtomicWriteFile(target, content, 0o644); e != nil {
				return nil, e
			}
			continue
		}
		if strings.HasPrefix(name, "maintainer/") {
			if f.FileInfo().IsDir() {
				continue
			}
			if !allowedScripts[path.Base(name)] {
				return nil, fmt.Errorf("unexpected maintainer archive member %q", name)
			}
			content, e := readZipFileLimitCtx(ctx, f, 256<<10)
			if e != nil {
				return nil, e
			}
			target := filepath.Join(destination, "maintainer", path.Base(name))
			if err := validateNoSymlinkParents(target); err != nil {
				return nil, err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return nil, err
			}
			if e := platform.AtomicWriteFile(target, content, 0o755); e != nil {
				return nil, e
			}
			continue
		}
		if !strings.HasPrefix(name, "payload/") {
			continue
		}
		target := filepath.Join(destination, filepath.FromSlash(name))
		if f.FileInfo().IsDir() {
			if !platform.PathWithin(destination, target) {
				return nil, fmt.Errorf("archive directory escapes package directory")
			}
			if err := validateNoSymlinkParents(target); err != nil {
				return nil, err
			}
			permissions := sanitizePayloadMode(f.Mode())
			if permissions == 0 {
				permissions = 0o755
			}
			if err := os.MkdirAll(target, permissions); err != nil {
				return nil, err
			}
			// MkdirAll is subject to umask and is a no-op for an
			// existing dir (e.g. auto-created as a file's parent),
			// so enforce the sanitized mode exactly, as regular
			// files below are chmodded. Lstat first: never chmod
			// through a symlink planted at the final component.
			info, err := os.Lstat(target)
			if err != nil {
				return nil, err
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return nil, fmt.Errorf("archive directory %q is not a directory", name)
			}
			if err := os.Chmod(target, permissions); err != nil {
				return nil, err
			}
			continue
		}
		if !platform.PathWithin(destination, target) {
			return nil, fmt.Errorf("archive path escapes package directory")
		}
		if err := validateNoSymlinkParents(target); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, err
		}
		mode := f.Mode()
		remainingLimit := maxPackagePayloadSize - payloadSize
		if mode&os.ModeSymlink != 0 {
			content, err := readZipFileLimitCtx(ctx, f, remainingLimit)
			if err != nil {
				return nil, err
			}
			payloadSize += int64(len(content))
			linkTarget := string(content)
			if !platform.SafeSymlinkTarget(name, linkTarget) {
				return nil, fmt.Errorf("unsafe package symlink %q -> %q", name, linkTarget)
			}
			if err := os.Symlink(linkTarget, target); err != nil {
				return nil, err
			}
		} else {
			permissions := sanitizePayloadMode(mode)
			if permissions == 0 {
				permissions = 0o644
			}
			for _, ep := range manifest.Entrypoints {
				if filepath.ToSlash(ep) == name {
					permissions |= 0o111
				}
			}
			written, err := extractZipFileStreaming(ctx, f, target, permissions, remainingLimit)
			if err != nil {
				return nil, err
			}
			payloadSize += written
		}
		files = append(files, filepath.ToSlash(name))
	}
	return files, nil
}

func PackageFileModes(raw []byte, manifest domain.PackageManifest) (map[string]uint32, error) {
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	return PackageFileModesFromZip(reader, manifest)
}

// PackageFileModesAt is PackageFileModes for a file-backed zip.
func PackageFileModesAt(r io.ReaderAt, size int64, manifest domain.PackageManifest) (map[string]uint32, error) {
	reader, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	return PackageFileModesFromZip(reader, manifest)
}

func PackageFileModesFromZip(reader *zip.Reader, manifest domain.PackageManifest) (map[string]uint32, error) {
	entrypoints := make(map[string]bool, len(manifest.Entrypoints))
	for _, entry := range manifest.Entrypoints {
		entrypoints[filepath.ToSlash(entry)] = true
	}
	modes := make(map[string]uint32)
	for _, file := range reader.File {
		name := filepath.ToSlash(file.Name)
		if !strings.HasPrefix(name, "payload/") || file.FileInfo().IsDir() {
			continue
		}
		mode := file.Mode()
		if mode&os.ModeSymlink != 0 {
			modes[name] = uint32(os.ModeSymlink)
			continue
		}
		// Mirror extraction exactly (incl. the SEC-08 clamp and the
		// entrypoint exec augmentation below) so VerifyStoredPackage
		// compares on-disk modes against what extraction wrote.
		permissions := sanitizePayloadMode(mode)
		if permissions == 0 {
			permissions = 0o644
		}
		if entrypoints[name] {
			permissions |= 0o111
		}
		modes[name] = uint32(permissions)
	}
	return modes, nil
}

func extractZipFileStreaming(ctx context.Context, f *zip.File, target string, permissions os.FileMode, limit int64) (int64, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	if limit < 0 {
		return 0, fmt.Errorf("package payload exceeds the 512 MiB expanded size limit")
	}
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	tmp, err := os.CreateTemp(filepath.Dir(target), ".extract-*")
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	// Chunked copy polling ctx (BUG-13): on cancellation the deferred
	// cleanup above closes and removes the .extract-* temp, so no
	// partial target file is left behind (rename happens only on success).
	written, err := copyWithContext(ctx, tmp, rc, limit)
	if err != nil {
		return 0, err
	}
	if written > limit {
		return 0, fmt.Errorf("package payload exceeds the 512 MiB expanded size limit")
	}
	if err := tmp.Chmod(sanitizePayloadMode(permissions)); err != nil {
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return 0, err
	}
	cleanup = false
	return written, nil
}

func ReadZipFile(f *zip.File) ([]byte, error) {
	return readZipFileLimit(f, 64<<20)
}

func readZipFileLimit(f *zip.File, maxBytes int64) ([]byte, error) {
	return readZipFileLimitCtx(context.Background(), f, maxBytes)
}

func readZipFileLimitCtx(ctx context.Context, f *zip.File, maxBytes int64) ([]byte, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var buf bytes.Buffer
	if _, err := copyWithContext(ctx, &buf, r, maxBytes); err != nil {
		return nil, err
	}
	content := buf.Bytes()
	if int64(len(content)) > maxBytes {
		return nil, fmt.Errorf("package file exceeds size limit")
	}
	return content, nil
}
func PackageHash(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func PackageDirectory(hash, name, version string) string {
	return hash + "-" + versionpkg.NormalizePackageName(name) + "-" + sanitizeVersion(version)
}
func sanitizeVersion(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, "/", "_"), "\\", "_")
}
func parseDependency(spec string) (string, string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", "", fmt.Errorf("empty dependency")
	}
	if strings.Contains(spec, "|") {
		return "", "", fmt.Errorf("dependency alternatives must be resolved as a group")
	}
	i := strings.IndexAny(spec, "<>=!~")
	if i < 0 {
		name := strings.TrimSpace(spec)
		if err := versionpkg.ValidatePackageName(name); err != nil {
			return "", "", err
		}
		return name, "", nil
	}
	name := strings.TrimSpace(spec[:i])
	constraint := strings.TrimSpace(spec[i:])
	if err := versionpkg.ValidatePackageName(name); err != nil {
		return "", "", err
	}
	if constraint == "" {
		return "", "", fmt.Errorf("missing version constraint")
	}
	if _, err := versionpkg.Satisfies("0", constraint); err != nil {
		return "", "", err
	}
	return name, constraint, nil
}

func ParseDependencyGroup(spec string) ([][2]string, error) {
	alternatives := strings.Split(spec, "|")
	result := make([][2]string, 0, len(alternatives))
	for _, alternative := range alternatives {
		name, constraint, err := parseDependency(strings.TrimSpace(alternative))
		if err != nil {
			return nil, err
		}
		result = append(result, [2]string{name, constraint})
	}
	return result, nil
}
