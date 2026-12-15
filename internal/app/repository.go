package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/archive/deb"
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
	raw, err := apt.FetchBytesLimitedWithProgress(ctx, artifactURL, apt.MaxRepositoryPackageSize, func(done, total int64) {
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
	if entry.Size > 0 && int64(len(raw)) != entry.Size {
		return domain.PackageArtifact{}, apperrors.New("checksum_mismatch", gversion.FormatPackageVersion(packageName, version)+" (size mismatch)")
	}
	expected := strings.ToLower(strings.TrimSpace(entry.SHA256))
	if len(expected) != 64 {
		return domain.PackageArtifact{}, apperrors.New("invalid_repository", "sha256 must contain 64 hexadecimal characters")
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_repository", "invalid sha256")
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != expected {
		return domain.PackageArtifact{}, apperrors.New("checksum_mismatch", gversion.FormatPackageVersion(packageName, version))
	}
	// Verified: sha256(raw) == expected. Both artifact branches below reuse
	// expected as Hash instead of recomputing PackageHash(raw) (PERF-04).
	if bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		// Stream the conversion straight to a temp file: neither the
		// converted zip nor the decompressed tar ever sits in memory.
		tmpFile, err := os.CreateTemp("", "snowman-artifact-*.zip")
		if err != nil {
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		cleanup := func() { tmpFile.Close(); os.Remove(tmpFile.Name()) }
		if err := deb.ToZipToWriter(ctx, raw, tmpFile); err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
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
		installedSize, err := packagePayloadSizeFromZip(zr)
		if err != nil {
			cleanup()
			return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
		}
		if err := tmpFile.Close(); err != nil {
			os.Remove(tmpFile.Name())
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		return domain.PackageArtifact{Manifest: manifest, RawPath: tmpFile.Name(), Hash: expected, ManifestHash: manifestHash, ChecksumsHash: checksumsHash, Files: files, Modes: modes, Source: source, InstalledSize: installedSize}, nil
	}
	storeRaw := raw
	manifest, files, err := store.InspectPackageArchive(ctx, storeRaw)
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
	manifestHash, checksumsHash, err := packageMetadataHashes(ctx, storeRaw)
	if err != nil {
		return domain.PackageArtifact{}, err
	}
	modes, err := store.PackageFileModes(storeRaw, manifest)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	installedSize, err := packagePayloadSize(storeRaw)
	if err != nil {
		return domain.PackageArtifact{}, apperrors.New("invalid_package", err.Error())
	}
	artifact := domain.PackageArtifact{Manifest: manifest, Raw: storeRaw, Hash: expected, ManifestHash: manifestHash, ChecksumsHash: checksumsHash, Files: files, Modes: modes, Source: source, InstalledSize: installedSize}
	if len(storeRaw) > 16<<20 {
		tmpFile, err := os.CreateTemp("", "snowman-artifact-*.zip")
		if err != nil {
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		if _, err := tmpFile.Write(storeRaw); err != nil {
			tmpFile.Close()
			os.Remove(tmpFile.Name())
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		if err := tmpFile.Close(); err != nil {
			os.Remove(tmpFile.Name())
			return domain.PackageArtifact{}, apperrors.New("io_error", err.Error())
		}
		artifact.Raw = nil
		artifact.RawPath = tmpFile.Name()
	}
	return artifact, nil
}

func packagePayloadSize(raw []byte) (int64, error) {
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return 0, err
	}
	return packagePayloadSizeFromZip(reader)
}

func packagePayloadSizeFromZip(reader *zip.Reader) (int64, error) {
	var size int64
	for _, file := range reader.File {
		if strings.HasPrefix(file.Name, "payload/") && !file.FileInfo().IsDir() {
			if file.UncompressedSize64 > uint64(apt.MaxPackagePayloadSize)-uint64(size) {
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

func packageMetadataHashes(ctx context.Context, raw []byte) (string, string, error) {
	if bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		converted, err := deb.ToZip(ctx, raw)
		if err != nil {
			return "", "", err
		}
		raw = converted
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", "", err
	}
	return packageMetadataHashesFromZip(reader)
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
		index, err := apt.LoadRepositoryIndexCached(ctx, ch, cacheOpts, cache)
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
	if repo == "" {
		if pkg, ok := store.PackagesForProfile(db, settings.ProfileName)[gversion.NormalizePackageName(name)]; ok && (version == "" || strings.EqualFold(version, "latest") || gversion.Equal(pkg.Version, version)) {
			return inspectInstalledPackage(settings, store.PackagesForProfile(db, settings.ProfileName), pkg), nil
		}
	}
	cache := map[string]domain.RepositoryIndex{}
	chName, _, resolvedVer, entry, err := apt.FindRepositoryVersionCached(ctx, settings, name, version, repo, cacheOpts, cache)
	if err != nil {
		return domain.PackageInfo{}, err
	}
	key := gversion.NormalizePackageName(name)
	available := []string{}
	if ch, ok := apt.RepositoryChannel(settings, chName); ok {
		if idx, idxErr := apt.LoadRepositoryIndexCached(ctx, ch, cacheOpts, cache); idxErr == nil {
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
	if pkg, ok := store.PackagesForProfile(db, settings.ProfileName)[key]; ok {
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
