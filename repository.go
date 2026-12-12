package snowman

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/repository/apt"
)

type (
	ChannelStatus     = domain.ChannelStatus
	RepositoryVersion = domain.RepositoryVersion
	RepositoryIndex   = domain.RepositoryIndex
	SearchResult      = domain.SearchResult
	PackageInfo       = domain.PackageInfo
)

func fetchChannelStatus(channel Channel) (ChannelStatus, error) {
	return apt.FetchChannelStatus(currentCLIContext(), channel)
}

const (
	maxRepositoryPackageSize = apt.MaxRepositoryPackageSize
	maxPackagePayloadSize    = apt.MaxPackagePayloadSize
	repositoryCacheTTL       = apt.RepositoryCacheTTL
)

func loadRepositoryIndex(channel Channel) (RepositoryIndex, error) {
	return apt.LoadRepositoryIndex(currentCLIContext(), channel, apt.CacheOptions{})
}

func fetchBytesLimited(rawURL string, maxBytes int64) ([]byte, error) {
	return apt.FetchBytesLimited(currentCLIContext(), rawURL, maxBytes)
}

func fetchBytesLimitedWithContext(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	return apt.FetchBytesLimited(ctx, rawURL, maxBytes)
}

func buildProvidesIndex(index *RepositoryIndex) {
	apt.BuildProvidesIndex(index)
}

func loadRepositoryIndexFromDiskCache(cacheDir string, channel Channel) (RepositoryIndex, bool) {
	return apt.LoadRepositoryIndexFromDiskCache(cacheDir, channel)
}

func saveRepositoryIndexToDiskCache(cacheDir string, channel Channel, index RepositoryIndex) {
	apt.SaveRepositoryIndexToDiskCache(cacheDir, channel, index)
}

func resolveRepositoryFile(baseURL, file string) (string, error) {
	return apt.ResolveRepositoryFile(baseURL, file)
}

func downloadRepositoryPackage(baseURL, packageName, version string, entry RepositoryVersion, source string) (PackageArtifact, error) {
	return downloadRepositoryPackageWithContext(context.Background(), baseURL, packageName, version, entry, source)
}

func downloadRepositoryPackageWithContext(ctx context.Context, baseURL, packageName, version string, entry RepositoryVersion, source string) (PackageArtifact, error) {
	return downloadRepositoryPackageWithProgress(ctx, baseURL, packageName, version, entry, source, nil)
}

func downloadRepositoryPackageWithProgress(ctx context.Context, baseURL, packageName, version string, entry RepositoryVersion, source string, onProgress func(done, total int64)) (PackageArtifact, error) {
	path := entry.URL
	if path == "" {
		path = entry.File
	}
	if path == "" || entry.SHA256 == "" {
		return PackageArtifact{}, appError("invalid_repository", "package entry requires url/file and sha256")
	}
	if entry.Size > maxRepositoryPackageSize {
		return PackageArtifact{}, appError("invalid_package", "package archive exceeds the 256 MiB download limit")
	}
	artifactURL, err := resolveRepositoryFile(baseURL, path)
	if err != nil {
		return PackageArtifact{}, err
	}
	raw, err := apt.FetchBytesLimitedWithProgress(ctx, artifactURL, maxRepositoryPackageSize, func(done, total int64) {
		if onProgress != nil {
			if total <= 0 && entry.Size > 0 {
				total = entry.Size
			}
			onProgress(done, total)
		}
	})
	if err != nil {
		return PackageArtifact{}, err
	}
	if entry.Size > 0 && int64(len(raw)) != entry.Size {
		return PackageArtifact{}, appError("checksum_mismatch", formatPackageVersion(packageName, version)+" (size mismatch)")
	}
	expected := strings.ToLower(strings.TrimSpace(entry.SHA256))
	if len(expected) != 64 {
		return PackageArtifact{}, appError("invalid_repository", "sha256 must contain 64 hexadecimal characters")
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return PackageArtifact{}, appError("invalid_repository", "invalid sha256")
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != expected {
		return PackageArtifact{}, appError("checksum_mismatch", formatPackageVersion(packageName, version))
	}
	storeRaw := raw
	if bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		storeRaw, err = debToZipWithContext(ctx, raw)
		if err != nil {
			return PackageArtifact{}, appError("invalid_package", err.Error())
		}
	}
	manifest, files, err := inspectPackageArchive(storeRaw)
	if err != nil {
		return PackageArtifact{}, appError("invalid_package", err.Error())
	}
	identityMatches := versionsEqual(manifest.Version, version)
	if entry.Debian {
		if cmp, compareErr := compareDebianVersions(manifest.Version, version); compareErr == nil {
			identityMatches = cmp == 0
		} else {
			identityMatches = false
		}
	}
	if normalizePackageName(manifest.Name) != normalizePackageName(packageName) || !identityMatches {
		return PackageArtifact{}, appError("invalid_package", "archive identity does not match repository index")
	}
	manifestHash, checksumsHash, err := packageMetadataHashes(storeRaw)
	if err != nil {
		return PackageArtifact{}, err
	}
	modes, err := packageFileModes(storeRaw, manifest)
	if err != nil {
		return PackageArtifact{}, appError("invalid_package", err.Error())
	}
	installedSize, err := packagePayloadSize(storeRaw)
	if err != nil {
		return PackageArtifact{}, appError("invalid_package", err.Error())
	}
	return PackageArtifact{Manifest: manifest, Raw: storeRaw, Hash: packageHash(raw), ManifestHash: manifestHash, ChecksumsHash: checksumsHash, Files: files, Modes: modes, Source: source, InstalledSize: installedSize}, nil
}

func packagePayloadSize(raw []byte) (int64, error) {
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return 0, err
	}
	var size int64
	for _, file := range reader.File {
		if strings.HasPrefix(file.Name, "payload/") && !file.FileInfo().IsDir() {
			if file.UncompressedSize64 > uint64(maxPackagePayloadSize)-uint64(size) {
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

func repositoryChannel(settings Settings, name string) (Channel, bool) {
	return apt.RepositoryChannel(settings, name)
}

func repositoryIndexCacheKey(channel Channel) string {
	return apt.RepositoryIndexCacheKey(channel)
}

func loadRepositoryIndexCached(channel Channel, cache map[string]RepositoryIndex) (RepositoryIndex, error) {
	return apt.LoadRepositoryIndexCached(currentCLIContext(), channel, apt.CacheOptions{}, cache)
}

func findRepositoryVersionCached(settings Settings, requestedName, version, preferred string, cache map[string]RepositoryIndex) (string, Channel, string, RepositoryVersion, error) {
	return apt.FindRepositoryVersionCached(currentCLIContext(), settings, requestedName, version, preferred, apt.CacheOptions{}, cache)
}

func lookupRepositoryVersion(versions map[string]RepositoryVersion, wanted string) (RepositoryVersion, string, bool) {
	return apt.LookupRepositoryVersion(versions, wanted)
}

func latestRepositoryVersion(versions map[string]RepositoryVersion) (RepositoryVersion, string, bool) {
	return apt.LatestRepositoryVersion(versions)
}

func orderedChannels(settings Settings, preferred string) []Channel {
	return apt.OrderedChannels(settings, preferred)
}

func selectRepositoryVersion(settings Settings, name, constraint, preferred string) (string, Channel, string, RepositoryVersion, error) {
	return selectRepositoryVersionCached(settings, name, constraint, preferred, nil)
}

func selectRepositoryVersionCached(settings Settings, name, constraint, preferred string, cache map[string]RepositoryIndex) (string, Channel, string, RepositoryVersion, error) {
	return apt.SelectRepositoryVersionCached(currentCLIContext(), settings, name, constraint, preferred, apt.CacheOptions{}, cache)
}

func packageMetadataHashes(raw []byte) (string, string, error) {
	if bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		converted, err := debToZip(raw)
		if err != nil {
			return "", "", err
		}
		raw = converted
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", "", err
	}
	var manifest, checksums []byte
	for _, file := range reader.File {
		switch filepath.ToSlash(file.Name) {
		case "package.toml":
			manifest, err = readZipFile(file)
		case "checksums.sha256":
			checksums, err = readZipFile(file)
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

func searchRepositoryPackages(settings Settings, db Database, query string, installedOnly bool) ([]SearchResult, error) {
	return searchRepositoryPackagesWithOptions(currentCLIContext(), settings, db, query, installedOnly, apt.CacheOptions{})
}

func searchRepositoryPackagesWithOptions(ctx context.Context, settings Settings, db Database, query string, installedOnly bool, cacheOpts apt.CacheOptions) ([]SearchResult, error) {
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(terms) == 0 && !installedOnly {
		return nil, appError("missing_args", "search query cannot be empty")
	}
	installed := packagesForProfile(db, settings.ProfileName)
	if installedOnly {
		results := make([]SearchResult, 0, len(installed))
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
				results = append(results, SearchResult{Channel: pkg.Source, Name: pkg.Name, Version: pkg.Version, Description: strings.TrimSpace(strings.SplitN(pkg.Description, "\n", 2)[0]), Installed: true})
			}
		}
		return results, nil
	}
	cache := map[string]RepositoryIndex{}
	results := []SearchResult{}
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
			entry, ver, ok := latestRepositoryVersion(versions)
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
				results = append(results, SearchResult{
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

func inspectInstalledPackage(settings Settings, packages map[string]InstalledPackage, pkg InstalledPackage) PackageInfo {
	hostDeps := []string{}
	for _, group := range pkg.Dependencies {
		alts, err := parseDependencyGroup(group)
		if err != nil {
			continue
		}
		satisfiedByProfile := false
		for _, alt := range alts {
			if candidate, ok := packages[normalizePackageName(alt[0])]; ok {
				if sat, _ := versionSatisfies(candidate.Version, alt[1]); sat {
					satisfiedByProfile = true
					break
				}
			}
		}
		if satisfiedByProfile {
			continue
		}
		for _, alt := range alts {
			if version, ok := systemPackageVersion(alt[0]); ok {
				if sat, _ := versionSatisfies(version, alt[1]); sat {
					hostDeps = append(hostDeps, formatPackageVersion(alt[0], version))
					break
				}
			}
		}
	}
	sort.Strings(hostDeps)
	return PackageInfo{Channel: pkg.Source, Name: pkg.Name, Version: pkg.Version, Architecture: pkg.Architecture, Size: pkg.Size, Dependencies: strings.Join(pkg.Dependencies, ", "), HostDependencies: hostDeps, Provides: pkg.Provides, Description: pkg.Description, InstalledVersion: pkg.Version}
}

func inspectRepositoryPackage(settings Settings, db Database, spec string) (PackageInfo, error) {
	return inspectRepositoryPackageWithOptions(currentCLIContext(), settings, db, spec, apt.CacheOptions{})
}

func inspectRepositoryPackageWithOptions(ctx context.Context, settings Settings, db Database, spec string, cacheOpts apt.CacheOptions) (PackageInfo, error) {
	repo, name, version, err := parseInstallSpec(spec)
	if err != nil {
		return PackageInfo{}, err
	}
	if repo == "" {
		if pkg, ok := packagesForProfile(db, settings.ProfileName)[normalizePackageName(name)]; ok && (version == "" || strings.EqualFold(version, "latest") || versionsEqual(pkg.Version, version)) {
			return inspectInstalledPackage(settings, packagesForProfile(db, settings.ProfileName), pkg), nil
		}
	}
	cache := map[string]RepositoryIndex{}
	chName, _, resolvedVer, entry, err := apt.FindRepositoryVersionCached(ctx, settings, name, version, repo, cacheOpts, cache)
	if err != nil {
		return PackageInfo{}, err
	}
	key := normalizePackageName(name)
	available := []string{}
	if ch, ok := repositoryChannel(settings, chName); ok {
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
	if pkg, ok := packagesForProfile(db, settings.ProfileName)[key]; ok {
		installedVer = pkg.Version
	}
	var hostDeps []string
	if entry.Dependencies != "" {
		if depGroups, depErr := parseDebDependencies(entry.Dependencies); depErr == nil {
			for _, depGroup := range depGroups {
				if alts, altErr := parseDependencyGroup(depGroup); altErr == nil {
					for _, alt := range alts {
						if hostVer, ok := systemPackageVersion(alt[0]); ok {
							if sat, satErr := versionSatisfies(hostVer, alt[1]); satErr == nil && sat {
								hostDeps = append(hostDeps, formatPackageVersion(alt[0], hostVer))
								break
							}
						}
					}
				}
			}
		}
	}
	return PackageInfo{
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
