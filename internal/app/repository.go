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

	"github.com/oversonv/snowman/internal/archive/deb"
	"github.com/oversonv/snowman/internal/archive/spkg"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/repository/apt"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

func downloadRepositoryPackageWithContext(ctx context.Context, baseURL, packageName, version string, entry domain.RepositoryVersion, source string) (domain.PackageArtifact, error) {
	return downloadRepositoryPackageWithProgress(ctx, baseURL, packageName, version, entry, source, nil)
}

func downloadRepositoryPackageWithProgress(ctx context.Context, baseURL, packageName, version string, entry domain.RepositoryVersion, source string, onProgress func(done, total int64)) (domain.PackageArtifact, error) {
	return downloadRepositoryPackage(ctx, baseURL, packageName, version, entry, source, onProgress, nil)
}

// convertDebToZip runs the deb conversion under debConvertSem (when
// non-nil): it reads the downloaded deb, re-verifies its digest (SEC-10),
// and streams the converted zip to tmpFile. The semaphore token is held
// only for this conversion; the release is deferred immediately after a
// successful acquire (C-4) so a panic inside the conversion cannot leave
// the token held and deadlock sibling workers — the caller's inspect tail
// runs after the token is released, exactly as with the manual releases
// this replaces.
func convertDebToZip(ctx context.Context, downloadedPath, expected, packageName, version string, tmpFile *os.File, debConvertSem chan struct{}) error {
	if debConvertSem != nil {
		select {
		case debConvertSem <- struct{}{}:
			defer func() { <-debConvertSem }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	raw, readErr := os.ReadFile(downloadedPath)
	if readErr != nil {
		return apperrors.New("io_error", readErr.Error())
	}
	// SEC-10: the download temp is reopened by path here, after the
	// streaming digest check in the fetcher. Re-verify the in-memory
	// bytes against the index digest so a swap of the temp file
	// between fetch and conversion cannot substitute an unverified
	// deb (the bytes are already resident; hashing them is one pass).
	if rawSum := sha256.Sum256(raw); hex.EncodeToString(rawSum[:]) != expected {
		return apperrors.New("checksum_mismatch", gversion.FormatPackageVersion(packageName, version))
	}
	if convertErr := deb.ToZipToWriter(ctx, raw, tmpFile); convertErr != nil {
		return apperrors.New("invalid_package", convertErr.Error())
	}
	return nil
}

// downloadRepositoryPackage downloads to a temp file (streaming hash, never
// whole-package RAM: PERF-03) and verifies it against the index entry.
// debConvertSem, when non-nil, bounds deb conversion to one package in RAM
// at a time across parallel download workers: the deb converter API takes
// []byte, so the single deb being converted (≤256 MiB cap) may briefly sit
// in RAM while its converted zip streams to disk, but waiting workers hold
// only their on-disk download temps. Ownership of the download temp file:
// removed here on every error and after deb conversion; on the zip-success
// path it is adopted as the artifact's RawPath, transferring ownership to
// the plan lifecycle (cleanupPlanArtifactTemps / removeArtifactRawPath).
func downloadRepositoryPackage(ctx context.Context, baseURL, packageName, version string, entry domain.RepositoryVersion, source string, onProgress func(done, total int64), debConvertSem chan struct{}) (domain.PackageArtifact, error) {
	path := entry.URL
	if path == "" {
		path = entry.File
	}
	if path == "" || entry.SHA256 == "" {
		return domain.PackageArtifact{}, apperrors.New("invalid_repository", "package entry requires url/file and sha256")
	}
	if entry.Size > apt.MaxRepositoryPackageSize {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", "package archive exceeds the 256 MiB download limit")
	}
	artifactURL, err := apt.ResolveRepositoryFile(baseURL, path)
	if err != nil {
		return domain.PackageArtifact{}, err
	}
	downloaded, err := apt.FetchToFileLimitedWithProgress(ctx, artifactURL, apt.MaxRepositoryPackageSize, func(done, total int64) {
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
			os.Remove(downloaded.Path)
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
	// Verified: sha256(downloaded bytes) == expected (computed while
	// streaming to disk). Both artifact branches below reuse expected as
	// Hash instead of recomputing PackageHash over the bytes (PERF-04).
	header, err := readArchiveHeader(downloaded.Path)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	isDeb := string(header) == "!<arch>\n"
	if spkg.IsSpkgHeader(header) {
		return downloadSpkgPackage(ctx, downloaded.Path, expected, entry, packageName, version, source)
	}
	if isDeb {
		// Stream the conversion straight to a temp file: neither the
		// converted zip nor the decompressed tar ever sits in memory.
		// The converter API takes the deb as []byte, so serialize
		// conversions when a semaphore is supplied (parallel workers):
		// at most one deb (≤256 MiB download cap) is resident, other
		// workers wait holding only their on-disk download temps.
		tmpFile, err := os.CreateTemp("", "snowman-artifact-*.zip")
		if err != nil {
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		cleanup := func() { tmpFile.Close(); os.Remove(tmpFile.Name()) }
		if err := convertDebToZip(ctx, downloaded.Path, expected, packageName, version, tmpFile, debConvertSem); err != nil {
			cleanup()
			return domain.PackageArtifact{}, err
		}
		info, err := tmpFile.Stat()
		if err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		zr, err := zip.NewReader(tmpFile, info.Size())
		if err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
		}
		// The zip was just generated in-process by ToZipToWriter from the
		// SHA-verified deb above; use the generated-archive inspect, which
		// keeps all structural checks but skips re-hashing payload files
		// whose digests conversion already computed (PERF-04).
		manifest, files, err := store.InspectGeneratedPackageArchiveAt(ctx, tmpFile, info.Size())
		if err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
		}
		identityMatches := gversion.Equal(manifest.Version, version)
		if entry.Debian {
			if cmp, compareErr := gversion.CompareDebian(manifest.Version, version); compareErr == nil {
				identityMatches = cmp == 0
			} else {
				identityMatches = false
			}
		}
		if gversion.NormalizePackageName(manifest.Name) != gversion.NormalizePackageName(packageName) || !identityMatches {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("invalid_package", "archive identity does not match repository index")
		}
		manifestHash, checksumsHash, err := packageMetadataHashesFromZip(zr)
		if err != nil {
			cleanup()
			return domain.PackageArtifact{}, err
		}
		modes, err := store.PackageFileModesFromZip(zr, manifest)
		if err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
		}
		treeHash, err := store.TreeHashFromZip(zr, manifest)
		if err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
		}
		installedSize, err := packagePayloadSizeFromZip(zr)
		if err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
		}
		// SEC-10: Hash above is the digest of the downloaded .deb, not of
		// this generated zip. Capture the zip's own digest (one streaming
		// pass over the still-open fd) so extraction can re-verify the
		// exact bytes that were inspected, on the fd it opens.
		if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		zipHasher := sha256.New()
		if _, err := io.Copy(zipHasher, tmpFile); err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		rawFileHash := hex.EncodeToString(zipHasher.Sum(nil))
		if err := tmpFile.Close(); err != nil {
			os.Remove(tmpFile.Name())
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		return domain.PackageArtifact{Manifest: manifest, RawPath: tmpFile.Name(), RawFileHash: rawFileHash, Hash: expected, TreeHash: treeHash, ManifestHash: manifestHash, ChecksumsHash: checksumsHash, Files: files, Modes: modes, Source: source, InstalledSize: installedSize}, nil
	}
	// Non-deb path: inspect and metadata-read straight from the download
	// temp file via ReaderAt — never RAM (PERF-03). On success the temp
	// file is adopted as the artifact's RawPath (ownership transfers to
	// the plan lifecycle); on any error the deferred cleanup above
	// removes it.
	downloadFile, err := os.Open(downloaded.Path)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	defer downloadFile.Close()
	manifest, files, err := store.InspectPackageArchiveAt(ctx, downloadFile, downloaded.Size)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	identityMatches := gversion.Equal(manifest.Version, version)
	if entry.Debian {
		if cmp, compareErr := gversion.CompareDebian(manifest.Version, version); compareErr == nil {
			identityMatches = cmp == 0
		} else {
			identityMatches = false
		}
	}
	if gversion.NormalizePackageName(manifest.Name) != gversion.NormalizePackageName(packageName) || !identityMatches {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", "archive identity does not match repository index")
	}
	zr, err := zip.NewReader(downloadFile, downloaded.Size)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	manifestHash, checksumsHash, err := packageMetadataHashesFromZip(zr)
	if err != nil {
		return domain.PackageArtifact{}, err
	}
	modes, err := store.PackageFileModesAt(downloadFile, downloaded.Size, manifest)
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
	// SEC-10: for the zip branch expected IS sha256 of the artifact bytes
	// (verified streaming during fetch), so it doubles as RawFileHash at
	// no extra pass — and extraction re-verification against it also
	// catches a swap between fetch-close and the inspect-open above.
	artifact := domain.PackageArtifact{Manifest: manifest, RawPath: downloaded.Path, RawFileHash: expected, Hash: expected, TreeHash: treeHash, ManifestHash: manifestHash, ChecksumsHash: checksumsHash, Files: files, Modes: modes, Source: source, InstalledSize: installedSize}
	adopted = true
	return artifact, nil
}

// readArchiveHeader reads up to the first 8 bytes of a file for
// one-shot format detection (deb ar signature / zstd magic).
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

// downloadSpkgPackage streams a downloaded .spkg temp file through
// spkg.ToZipToWriter into a temp zip file, then runs the generated-
// archive tail mirroring the deb arm: Hash is the index SHA256 of the
// .spkg, RawFileHash is the sha256 of the generated temp zip (SEC-10).
// The download temp is removed by the caller's deferred cleanup; the
// temp zip is removed on every error path here.
func downloadSpkgPackage(ctx context.Context, downloadPath, expected string, entry domain.RepositoryVersion, packageName, version, source string) (domain.PackageArtifact, error) {
	src, err := os.Open(downloadPath)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
	}
	defer src.Close()
	// SEC-10: re-verify the reopened temp file against the index digest
	// (streaming) before converting, mirroring the deb arm.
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
	artifact, err := finishGeneratedZipArtifact(ctx, tmpFile, expected, entry, packageName, version, source)
	if err != nil {
		cleanup()
		return domain.PackageArtifact{}, err
	}
	return artifact, nil
}

// finishGeneratedZipArtifact inspects a just-generated temp zip (from
// deb/spkg conversion of SHA-verified input), closing tmpFile on
// success. It is the spkg arm's tail helper; the deb arm keeps its
// inline tail unchanged. On error the caller owns closing/removing
// tmpFile.
func finishGeneratedZipArtifact(ctx context.Context, tmpFile *os.File, expected string, entry domain.RepositoryVersion, packageName, version, source string) (domain.PackageArtifact, error) {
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
	identityMatches := gversion.Equal(manifest.Version, version)
	if entry.Debian {
		if cmp, compareErr := gversion.CompareDebian(manifest.Version, version); compareErr == nil {
			identityMatches = cmp == 0
		} else {
			identityMatches = false
		}
	}
	if gversion.NormalizePackageName(manifest.Name) != gversion.NormalizePackageName(packageName) || !identityMatches {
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

func SearchRepositoryPackagesWithOptions(ctx context.Context, settings domain.Settings, db domain.Database, query string, installedOnly bool, cacheOpts apt.CacheOptions) ([]domain.SearchResult, error) {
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
			entry, ver, ok := apt.LatestRepositoryVersion(versions)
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
	hostDeps := []string{}
	for _, group := range pkg.Dependencies {
		alts, err := store.ParseDependencyGroup(group)
		if err != nil {
			continue
		}
		satisfiedByProfile := false
		for _, alt := range alts {
			if candidate, ok := packages[gversion.NormalizePackageName(alt[0])]; ok {
				if sat, _ := gversion.Satisfies(candidate.Version, alt[1]); sat {
					satisfiedByProfile = true
					break
				}
			}
		}
		if satisfiedByProfile {
			continue
		}
		for _, alt := range alts {
			if version, ok := SystemPackageVersion(alt[0]); ok {
				if sat, _ := gversion.Satisfies(version, alt[1]); sat {
					hostDeps = append(hostDeps, gversion.FormatPackageVersion(alt[0], version))
					break
				}
			}
		}
	}
	sort.Strings(hostDeps)
	return domain.PackageInfo{Channel: pkg.Source, Name: pkg.Name, Version: pkg.Version, Architecture: pkg.Architecture, Size: pkg.Size, Dependencies: strings.Join(pkg.Dependencies, ", "), HostDependencies: hostDeps, Provides: pkg.Provides, Description: pkg.Description, InstalledVersion: pkg.Version}
}

func InspectRepositoryPackageWithOptions(ctx context.Context, settings domain.Settings, db domain.Database, spec string, cacheOpts apt.CacheOptions) (domain.PackageInfo, error) {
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
	if ch, ok := apt.RepositoryChannel(settings, chName); ok {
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
	if pkg, ok := installed[key]; ok {
		installedVer = pkg.Version
	}
	var hostDeps []string
	if entry.Dependencies != "" {
		if depGroups, depErr := deb.ParseDependencies(entry.Dependencies); depErr == nil {
			for _, depGroup := range depGroups {
				if alts, altErr := store.ParseDependencyGroup(depGroup); altErr == nil {
					for _, alt := range alts {
						if hostVer, ok := SystemPackageVersion(alt[0]); ok {
							if sat, satErr := gversion.Satisfies(hostVer, alt[1]); satErr == nil && sat {
								hostDeps = append(hostDeps, gversion.FormatPackageVersion(alt[0], hostVer))
								break
							}
						}
					}
				}
			}
		}
	}
	return domain.PackageInfo{
		Channel:           chName,
		Name:              displayName,
		Version:           resolvedVer,
		Architecture:      entry.Architecture,
		Size:              entry.Size,
		Dependencies:      entry.Dependencies,
		HostDependencies:  hostDeps,
		Provides:          entry.Provides,
		Description:       entry.Description,
		InstalledVersion:  installedVer,
		AvailableVersions: available,
	}, nil
}
