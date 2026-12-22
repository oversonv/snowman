package store

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
)

// Content addressing (B7): a stored artifact's Dir is derived from the
// hash of its payload+maintainer trees, not from the source archive.
// See TreeHashEntries for the composition. The source hash stays on the
// record (InstalledPackage.Hash) purely as provenance.

// TreeHashEntry is one file (or symlink) of a payload/maintainer tree as
// fed into the tree hash: relative slash path, effective mode (payload
// modes are the extraction-sanitized modes from PackageFileModesFromZip;
// maintainer files are written 0o755), and the sha256 hex digest of the
// file contents — or of the symlink target string for symlinks.
type TreeHashEntry struct {
	Path    string
	Mode    uint32
	Symlink bool
	Digest  string
}

// TreeHashEntries composes the tree hash over entries (sorted by path):
// for each entry, path, kind, mode and content digest are length-framed
// into a single sha256 stream. mtimes are deliberately excluded — the
// same Dir must result from identical contents+modes+links regardless of
// when the archive was built or extracted.
func TreeHashEntries(entries []TreeHashEntry) string {
	sorted := append([]TreeHashEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	h := sha256.New()
	for _, e := range sorted {
		kind := "f"
		mode := strconv.FormatUint(uint64(e.Mode), 8)
		if e.Symlink {
			kind = "l"
			mode = "symlink"
		}
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00", e.Path, kind, mode, e.Digest)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// TreeHashFromZip computes the tree hash from a verified internal zip
// (payload/ + maintainer/ members). Payload content digests are taken
// from the archive's checksums.sha256 records instead of re-reading the
// payload bytes (PERF-04: generated archives already hashed them during
// conversion; externally supplied archives were checksum-verified during
// inspect). Maintainer contents are small and are read and hashed here.
// Package/mode semantics mirror extraction via PackageFileModesFromZip.
func TreeHashFromZip(reader *zip.Reader, manifest domain.PackageManifest) (string, error) {
	modes, err := PackageFileModesFromZip(reader, manifest)
	if err != nil {
		return "", err
	}
	var checksums []byte
	for _, f := range reader.File {
		if filepath.ToSlash(f.Name) == "checksums.sha256" && !f.FileInfo().IsDir() {
			checksums, err = readZipFileLimitCtx(context.Background(), f, 64<<20)
			if err != nil {
				return "", err
			}
		}
	}
	digests := map[string]string{}
	for _, line := range strings.Split(string(checksums), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) != 2 {
			return "", fmt.Errorf("invalid checksums.sha256 entry")
		}
		digests[filepath.ToSlash(strings.TrimPrefix(parts[1], "*"))] = strings.ToLower(strings.TrimPrefix(parts[0], "*"))
	}
	entries := []TreeHashEntry{}
	for path, mode := range modes {
		digest, ok := digests[path]
		if !ok {
			return "", fmt.Errorf("missing checksum for %s", path)
		}
		entries = append(entries, TreeHashEntry{
			Path:    path,
			Mode:    mode,
			Symlink: mode&uint32(os.ModeSymlink) != 0,
			Digest:  digest,
		})
	}
	for _, f := range reader.File {
		name := filepath.ToSlash(f.Name)
		if !strings.HasPrefix(name, "maintainer/") || f.FileInfo().IsDir() {
			continue
		}
		content, err := readZipFileLimitCtx(context.Background(), f, 256<<10)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(content)
		entries = append(entries, TreeHashEntry{
			Path:   name,
			Mode:   0o755,
			Digest: hex.EncodeToString(sum[:]),
		})
	}
	return TreeHashEntries(entries), nil
}

// TreeHashFromDir recomputes the tree hash over an extracted artifact
// directory (payload/ and maintainer/ subtrees; either may be absent for
// empty trees). This is the verify-time counterpart of TreeHashFromZip:
// modes are the on-disk modes extraction wrote, digests are recomputed
// from contents (symlink targets hashed as strings).
func TreeHashFromDir(root string) (string, error) {
	entries := []TreeHashEntry{}
	for _, subtree := range []string{"payload", "maintainer"} {
		base := filepath.Join(root, subtree)
		info, err := os.Lstat(base)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("stored %s path is not a real directory", subtree)
		}
		walkErr := filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == base || entry.IsDir() {
				return nil
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			relSlash := filepath.ToSlash(rel)
			fileInfo, lstErr := os.Lstat(path)
			if lstErr != nil {
				return lstErr
			}
			if fileInfo.Mode()&os.ModeSymlink != 0 {
				target, readErr := os.Readlink(path)
				if readErr != nil {
					return readErr
				}
				if !platform.SafeSymlinkTarget(relSlash, target) {
					return fmt.Errorf("stored payload contains an unsafe symlink: %s", relSlash)
				}
				sum := sha256.Sum256([]byte(target))
				entries = append(entries, TreeHashEntry{
					Path:    relSlash,
					Symlink: true,
					Digest:  hex.EncodeToString(sum[:]),
				})
				return nil
			}
			if !fileInfo.Mode().IsRegular() {
				return fmt.Errorf("stored tree contains an unsupported file type: %s", relSlash)
			}
			digest, hashErr := hashFileSHA256(path)
			if hashErr != nil {
				return hashErr
			}
			entries = append(entries, TreeHashEntry{
				Path:   relSlash,
				Mode:   uint32(fileInfo.Mode().Perm()),
				Digest: digest,
			})
			return nil
		})
		if walkErr != nil {
			return "", walkErr
		}
	}
	return TreeHashEntries(entries), nil
}
