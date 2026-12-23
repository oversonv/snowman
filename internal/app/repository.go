package app

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/archive/spkg"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	repository "github.com/oversonv/snowman/internal/repository/spkg"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

func downloadRepositoryPackageWithContext(ctx context.Context, baseURL, packageName, version string, entry domain.RepositoryVersion, source string) (domain.PackageArtifact, error) {
	return downloadRepositoryPackageWithProgress(ctx, baseURL, packageName, version, entry, source, nil)
}

func downloadRepositoryPackage(ctx context.Context, baseURL, packageName, version string, entry domain.RepositoryVersion, source string, onProgress func(done, total int64), _ chan struct{}) (domain.PackageArtifact, error) {
	return downloadRepositoryPackageWithProgress(ctx, baseURL, packageName, version, entry, source, onProgress)
}

func downloadRepositoryPackageWithProgress(ctx context.Context, baseURL, packageName, version string, entry domain.RepositoryVersion, source string, onProgress func(done, total int64)) (domain.PackageArtifact, error) {
	path := entry.URL
	if path == "" {
		path = entry.File
	}
	if path == "" || entry.SHA256 == "" {
		return domain.PackageArtifact{}, apperrors.New("invalid_repository", "SPKG package entry requires filename and sha256")
	}
	if entry.Size > repository.MaxRepositoryPackageSize {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", "SPKG archive exceeds the 256 MiB download limit")
	}
	artifactURL, err := repository.ResolveRepositoryFile(baseURL, path)
	if err != nil {
		return domain.PackageArtifact{}, err
	}
	downloaded, err := repository.FetchToFileLimitedWithProgress(ctx, artifactURL, repository.MaxRepositoryPackageSize, func(done, total int64) {
		if onProgress != nil {
			if total <= 0 && entry.Size > 0 {
				total = entry.Size
			}
			onProgress(done, total)
		}
	})
	if err != nil {
		return domain.PackageArtifact{}, err
	}
	adopted := false
	defer func() {
		if !adopted {
			_ = os.Remove(downloaded.Path)
		}
	}()
	if entry.Size > 0 && downloaded.Size != entry.Size {
		return domain.PackageArtifact{}, apperrors.New("checksum_mismatch", gversion.FormatPackageVersion(packageName, version)+" (size mismatch)")
	}
	expected := strings.ToLower(strings.TrimSpace(entry.SHA256))
	if len(expected) != 64 {
		return domain.PackageArtifact{}, apperrors.New("invalid_repository", "sha256 must contain 64 hexadecimal characters")
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_repository", "invalid sha256")
	}
	if downloaded.SHA256Hex != expected {
		return domain.PackageArtifact{}, apperrors.New("checksum_mismatch", gversion.FormatPackageVersion(packageName, version))
	}
	header, err := readArchiveHeader(downloaded.Path)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	if !spkg.IsSpkgHeader(header) {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", "only SPKG/2 archives are supported; rebuild or republish this package as .spkg")
	}
	artifact, err := downloadSpkgPackage(ctx, downloaded.Path, expected, packageName, version, source)
	if err != nil {
		return domain.PackageArtifact{}, err
	}
	adopted = true // downloadSpkgPackage owns only its converted artifact; delete original download below.
	_ = os.Remove(downloaded.Path)
	return artifact, nil
}

// readArchiveHeader reads the archive magic used for strict SPKG-only input validation.
func readArchiveHeader(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var magic [8]byte
	n, err := f.Read(magic[:])
	if err != nil && n == 0 {
		return nil, err
	}
	return magic[:n], nil
}

func downloadSpkgPackage(ctx context.Context, downloadPath, expected, packageName, version, source string) (domain.PackageArtifact, error) {
	src, err := os.Open(downloadPath)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	defer src.Close()
	// SEC-10: re-verify the reopened temp file against the signed index digest
	// before converting it into the internal Store artifact.
	hasher := sha256.New()
	if _, err := io.Copy(hasher, src); err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	if hex.EncodeToString(hasher.Sum(nil)) != expected {
		return domain.PackageArtifact{}, apperrors.New("checksum_mismatch", gversion.FormatPackageVersion(packageName, version))
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	tmpFile, err := os.CreateTemp("", "snowman-artifact-*.zip")
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	cleanup := func() { tmpFile.Close(); os.Remove(tmpFile.Name()) }
	if err := spkg.ToZipToWriter(ctx, src, tmpFile); err != nil {
		cleanup()
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	artifact, err := finishGeneratedZipArtifact(ctx, tmpFile, expected, packageName, version, source)
	if err != nil {
		cleanup()
		return domain.PackageArtifact{}, err
	}
	return artifact, nil
}

// finishGeneratedZipArtifact inspects a just-generated temp zip from a
// SHA-verified SPKG input and closes tmpFile on success. On error the caller
// owns closing/removing tmpFile.
func finishGeneratedZipArtifact(ctx context.Context, tmpFile *os.File, expected, packageName, version, source string) (domain.PackageArtifact, error) {
	info, err := tmpFile.Stat()
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	zr, err := zip.NewReader(tmpFile, info.Size())
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	manifest, files, err := store.InspectGeneratedPackageArchiveAt(ctx, tmpFile, info.Size())
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	if gversion.NormalizePackageName(manifest.Name) != gversion.NormalizePackageName(packageName) || !gversion.Equal(manifest.Version, version) {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", "archive identity does not match repository index")
	}
	manifestHash, checksumsHash, err := packageMetadataHashesFromZip(zr)
	if err != nil {
		return domain.PackageArtifact{}, err
	}
	modes, err := store.PackageFileModesFromZip(zr, manifest)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	treeHash, err := store.TreeHashFromZip(zr, manifest)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	installedSize, err := packagePayloadSizeFromZip(zr)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	zipHasher := sha256.New()
	if _, err := io.Copy(zipHasher, tmpFile); err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	rawFileHash := hex.EncodeToString(zipHasher.Sum(nil))
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpFile.Name())
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	return domain.PackageArtifact{Manifest: manifest, RawPath: tmpFile.Name(), RawFileHash: rawFileHash, Hash: expected, TreeHash: treeHash, ManifestHash: manifestHash, ChecksumsHash: checksumsHash, Files: files, Modes: modes, Source: source, InstalledSize: installedSize}, nil
}

func packagePayloadSizeFromZip(reader *zip.Reader) (int64, error) {
	var size int64
	for _, file := range reader.File {
		if strings.HasPrefix(file.Name, "payload/") && !file.FileInfo().IsDir() {
			if file.UncompressedSize64 > uint64(domain.MaxPackagePayloadSize)-uint64(size) {
				return 0, fmt.Errorf("package payload exceeds the 512 MiB expanded size limit")
			}
			if file.UncompressedSize64 > uint64(^uint64(0)>>1)-uint64(size) {
				return 0, fmt.Errorf("package payload size overflows int64")
			}
			size += int64(file.UncompressedSize64)
		}
	}
	return size, nil
}

func packageMetadataHashesFromZip(reader *zip.Reader) (string, string, error) {
	var err error
	var manifest, checksums []byte
	for _, file := range reader.File {
		switch filepath.ToSlash(file.Name) {
		case "package.toml":
			manifest, err = store.ReadZipFile(file)
		case "checksums.sha256":
			checksums, err = store.ReadZipFile(file)
		}
		if err != nil {
			return "", "", err
		}
	}
	if manifest == nil || checksums == nil {
		return "", "", fmt.Errorf("package metadata files are missing")
	}
	manifestSum := sha256.Sum256(manifest)
	checksumsSum := sha256.Sum256(checksums)
	return hex.EncodeToString(manifestSum[:]), hex.EncodeToString(checksumsSum[:]), nil
}

func SearchRepositoryPackagesWithOptions(ctx context.Context, settings domain.Settings, db domain.Database, query string, installedOnly bool, cacheOpts repository.CacheOptions) ([]domain.SearchResult, error) {
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(terms) == 0 && !installedOnly {
		return nil, apperrors.New("missing_args", "search query cannot be empty")
	}
	installed := store.PackagesForProfile(db, settings.ProfileName)
	if installedOnly {
		results := make([]domain.SearchResult, 0, len(installed))
		keys := make([]string, 0, len(installed))
		for key := range installed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			pkg := installed[key]
			haystack := strings.ToLower(pkg.Name + "\n" + pkg.Description)
			matched := true
			for _, term := range terms {
				if !strings.Contains(haystack, term) {
					matched = false
					break
				}
			}
			if matched {
				results = append(results, domain.SearchResult{Channel: pkg.Source, Name: pkg.Name, Version: pkg.Version, Description: strings.TrimSpace(strings.SplitN(pkg.Description, "\n", 2)[0]), Installed: true})
			}
		}
		return results, nil
	}
	cache := map[string]domain.RepositoryIndex{}
	results := []domain.SearchResult{}
	var lastErr error
	sawValidIndex := false
	for _, ch := range settings.Channels {
		index, err := repositoryLoader.LoadIndexCached(ctx, ch, cacheOpts, cache)
		if err != nil {
			lastErr = err
			continue
		}
		sawValidIndex = true
		for key, versions := range index.Packages {
			entry, ver, ok := repository.LatestRepositoryVersion(versions)
			if !ok {
				continue
			}
			displayName := entry.Package
			if displayName == "" {
				displayName = key
			}
			_, isInstalled := installed[key]
			if installedOnly && !isInstalled {
				continue
			}
			haystack := strings.ToLower(displayName + "\n" + entry.Description)
			matched := true
			for _, term := range terms {
				if !strings.Contains(haystack, term) {
					matched = false
					break
				}
			}
			if matched {
				firstLineDesc := strings.SplitN(entry.Description, "\n", 2)[0]
				results = append(results, domain.SearchResult{
					Channel:     ch.Name,
					Name:        displayName,
					Version:     ver,
					Description: strings.TrimSpace(firstLineDesc),
					Installed:   isInstalled,
				})
			}
		}
	}
	if lastErr != nil && !sawValidIndex {
		return nil, lastErr
	}
	needle := ""
	if len(terms) > 0 {
		needle = terms[0]
	}
	sort.Slice(results, func(i, j int) bool {
		iExact := strings.EqualFold(results[i].Name, needle)
		jExact := strings.EqualFold(results[j].Name, needle)
		if iExact != jExact {
			return iExact
		}
		if results[i].Name != results[j].Name {
			return results[i].Name < results[j].Name
		}
		return results[i].Channel < results[j].Channel
	})
	return results, nil
}

func inspectInstalledPackage(settings domain.Settings, packages map[string]domain.InstalledPackage, pkg domain.InstalledPackage) domain.PackageInfo {
	return domain.PackageInfo{Channel: pkg.Source, Name: pkg.Name, Version: pkg.Version, Architecture: pkg.Architecture, Size: pkg.Size, Dependencies: strings.Join(pkg.Dependencies, ", "), Description: pkg.Description, InstalledVersion: pkg.Version, MaintainerScripts: append([]string(nil), pkg.MaintainerScripts...)}
}

func InspectRepositoryPackageWithOptions(ctx context.Context, settings domain.Settings, db domain.Database, spec string, cacheOpts repository.CacheOptions) (domain.PackageInfo, error) {
	repo, name, version, err := gversion.ParseInstallSpec(spec)
	if err != nil {
		return domain.PackageInfo{}, err
	}
	// PERF-10 (local reuse only): db is not passed to, or mutated by,
	// any callee below, so one PackagesForProfile build serves both
	// the installed-package shortcut and the installedVer lookup
	// instead of rebuilding it 2x per call.
	installed := store.PackagesForProfile(db, settings.ProfileName)
	if repo == "" {
		if pkg, ok := installed[gversion.NormalizePackageName(name)]; ok && (version == "" || strings.EqualFold(version, "latest") || gversion.Equal(pkg.Version, version)) {
			return inspectInstalledPackage(settings, installed, pkg), nil
		}
	}
	cache := map[string]domain.RepositoryIndex{}
	chName, _, resolvedVer, entry, err := repositoryLoader.FindVersionCached(ctx, settings, name, version, repo, cacheOpts, cache)
	if err != nil {
		return domain.PackageInfo{}, err
	}
	key := gversion.NormalizePackageName(name)
	available := []string{}
	if ch, ok := repository.RepositoryChannel(settings, chName); ok {
		if idx, idxErr := repositoryLoader.LoadIndexCached(ctx, ch, cacheOpts, cache); idxErr == nil {
			for v := range idx.Packages[key] {
				available = append(available, v)
			}
			sort.Strings(available)
		}
	}
	displayName := entry.Package
	if displayName == "" {
		displayName = name
	}
	installedVer := ""
	var maintainerScripts []string
	if pkg, ok := installed[key]; ok {
		installedVer = pkg.Version
		// Index entries carry no maintainer scripts; only the
		// installed record at exactly the resolved version knows
		// them. Any other version reports none rather than
		// paraphrasing a different package's scripts.
		if gversion.Equal(pkg.Version, resolvedVer) {
			maintainerScripts = append([]string(nil), pkg.MaintainerScripts...)
		}
	}
	return domain.PackageInfo{
		Channel:           chName,
		Name:              displayName,
		Version:           resolvedVer,
		Architecture:      entry.Architecture,
		Size:              entry.Size,
		Dependencies:      entry.Dependencies,
		Description:       entry.Description,
		InstalledVersion:  installedVer,
		AvailableVersions: available,
		MaintainerScripts: maintainerScripts,
	}, nil
}
