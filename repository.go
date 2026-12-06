package snowman

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

type RepositoryVersion struct {
	URL          string `json:"url"`
	File         string `json:"file"`
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size,omitempty"`
	Package      string `json:"package,omitempty"`
	Version      string `json:"version,omitempty"`
	Architecture string `json:"architecture,omitempty"`
	Dependencies string `json:"dependencies,omitempty"`
	Conflicts    string `json:"conflicts,omitempty"`
	Description  string `json:"description,omitempty"`
	Provides     string `json:"provides,omitempty"`
	Debian       bool   `json:"debian,omitempty"`
}

type RepositoryIndex struct {
	Packages map[string]map[string]RepositoryVersion `json:"-"`
	Provides map[string][]string                     `json:"-"`
	Debian   bool                                    `json:"-"`
}

const (
	maxRepositoryPackageSize = int64(256 << 20)
	maxPackagePayloadSize    = int64(512 << 20)
)

var defaultFallbackDNSServers = []string{
	"8.8.8.8:53",
	"1.1.1.1:53",
	"8.8.4.4:53",
	"9.9.9.9:53",
}

var repositoryHTTPClient = &http.Client{
	Timeout:   60 * time.Second,
	Transport: newRepositoryHTTPTransport(),
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		previous := via[len(via)-1].URL
		if !strings.EqualFold(previous.Host, req.URL.Host) {
			return fmt.Errorf("cross-origin repository redirect was rejected")
		}
		if previous.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("HTTPS downgrade redirect was rejected")
		}
		return nil
	},
}

func newRepositoryHTTPTransport() *http.Transport {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Resolver:  newRepositoryDNSResolver(),
	}
	transport.DialContext = dialer.DialContext
	return transport
}

func newRepositoryDNSResolver() *net.Resolver {
	return newDNSResolverWithConfig("/etc/resolv.conf", termuxResolvConfPaths(os.Getenv("PREFIX")), runtimeGOOS)
}

func newDNSResolverWithConfig(systemResolvConf string, candidateResolvConfs []string, goos string) *net.Resolver {
	var dialer net.Dialer
	var counter uint64
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			target := address
			if !isReadableFile(systemResolvConf) {
				if servers := resolveFallbackDNSServers(candidateResolvConfs, goos); len(servers) > 0 {
					idx := atomic.AddUint64(&counter, 1) - 1
					target = servers[int(idx%uint64(len(servers)))]
				}
			}
			return dialer.DialContext(ctx, network, target)
		},
	}
}

func termuxResolvConfPaths(prefix string) []string {
	var paths []string
	if filepath.IsAbs(prefix) {
		paths = append(paths, filepath.Join(filepath.Clean(prefix), "etc", "resolv.conf"))
	}
	const defaultTermuxResolvConf = "/data/data/com.termux/files/usr/etc/resolv.conf"
	if len(paths) == 0 || paths[0] != defaultTermuxResolvConf {
		paths = append(paths, defaultTermuxResolvConf)
	}
	return paths
}

func isReadableFile(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func resolveFallbackDNSServers(candidateResolvConfs []string, goos string) []string {
	for _, path := range candidateResolvConfs {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if servers := parseResolvConfNameservers(string(data)); len(servers) > 0 {
			return servers
		}
	}
	if goos == "android" || len(candidateResolvConfs) > 0 {
		return append([]string(nil), defaultFallbackDNSServers...)
	}
	return nil
}

func parseResolvConfNameservers(content string) []string {
	var servers []string
	seen := make(map[string]struct{})
	for _, rawLine := range strings.Split(content, "\n") {
		line := rawLine
		if idx := strings.IndexAny(line, "#;"); idx >= 0 {
			line = line[:idx]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		ip := net.ParseIP(fields[1])
		if ip == nil {
			continue
		}
		hostPort := net.JoinHostPort(fields[1], "53")
		if _, exists := seen[hostPort]; exists {
			continue
		}
		seen[hostPort] = struct{}{}
		servers = append(servers, hostPort)
	}
	return servers
}

func fetchBytesLimited(rawURL string, maxBytes int64) ([]byte, error) {
	return fetchBytesLimitedWithContext(currentCLIContext(), rawURL, maxBytes)
}

func fetchBytesLimitedWithContext(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxBytes <= 0 {
		return nil, appError("request_error", "invalid response size limit")
	}
	origin, err := url.Parse(rawURL)
	if err != nil || origin.Host == "" || (origin.Scheme != "http" && origin.Scheme != "https") {
		return nil, appError("request_error", "invalid HTTP(S) URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, appError("request_error", err.Error())
	}
	req.Header.Set("User-Agent", "Snowman/0.2 (+Debian APT repository client)")
	resp, err := repositoryHTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		return nil, appError("request_error", err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, appError("not_found", rawURL)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, appError("http_error", fmt.Sprintf("HTTP %d for %s", resp.StatusCode, rawURL))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, appError("request_error", err.Error())
	}
	if int64(len(data)) > maxBytes {
		return nil, appError("request_error", "response exceeds size limit")
	}
	return data, nil
}

const repositoryCacheTTL = 15 * time.Minute

type cliRepoCacheConfig struct {
	cacheDir     string
	forceRefresh bool
}

type cliRepoCacheKey struct{}

type cachedRepositoryIndex struct {
	ChannelURL string                                  `json:"channel_url"`
	Keyring    string                                  `json:"keyring,omitempty"`
	FetchedAt  time.Time                               `json:"fetched_at"`
	Debian     bool                                    `json:"debian"`
	Packages   map[string]map[string]RepositoryVersion `json:"packages"`
}

func buildProvidesIndex(index *RepositoryIndex) {
	if index == nil {
		return
	}
	provides := map[string][]string{}
	seen := map[string]map[string]bool{}
	for pkgKey, versions := range index.Packages {
		for _, entry := range versions {
			if strings.TrimSpace(entry.Provides) == "" {
				continue
			}
			for _, raw := range strings.Split(entry.Provides, ",") {
				token := strings.TrimSpace(raw)
				if token == "" {
					continue
				}
				if idx := strings.IndexAny(token, " ("); idx >= 0 {
					token = token[:idx]
				}
				vKey := normalizePackageName(token)
				if vKey == "" || vKey == pkgKey {
					continue
				}
				if seen[vKey] == nil {
					seen[vKey] = map[string]bool{}
				}
				if !seen[vKey][pkgKey] {
					seen[vKey][pkgKey] = true
					provides[vKey] = append(provides[vKey], pkgKey)
				}
			}
		}
	}
	for vKey := range provides {
		sort.Strings(provides[vKey])
	}
	index.Provides = provides
}

func repositoryDiskCachePath(cacheDir string, channel Channel) string {
	sum := sha256.Sum256([]byte(repositoryIndexCacheKey(channel)))
	return filepath.Join(cacheDir, hex.EncodeToString(sum[:16])+".json")
}

func loadRepositoryIndexFromDiskCache(cacheDir string, channel Channel) (RepositoryIndex, bool) {
	if cacheDir == "" {
		return RepositoryIndex{}, false
	}
	raw, err := os.ReadFile(repositoryDiskCachePath(cacheDir, channel))
	if err != nil {
		return RepositoryIndex{}, false
	}
	var cached cachedRepositoryIndex
	if err := json.Unmarshal(raw, &cached); err != nil {
		return RepositoryIndex{}, false
	}
	if cached.ChannelURL != channel.URL || cached.Keyring != aptChannelKeyringPath(channel) || time.Since(cached.FetchedAt) > repositoryCacheTTL {
		return RepositoryIndex{}, false
	}
	index := RepositoryIndex{
		Packages: cached.Packages,
		Debian:   cached.Debian,
	}
	if index.Packages == nil {
		index.Packages = map[string]map[string]RepositoryVersion{}
	}
	buildProvidesIndex(&index)
	return index, true
}

func saveRepositoryIndexToDiskCache(cacheDir string, channel Channel, index RepositoryIndex) {
	if cacheDir == "" {
		return
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return
	}
	payload, err := json.Marshal(cachedRepositoryIndex{
		ChannelURL: channel.URL,
		Keyring:    aptChannelKeyringPath(channel),
		FetchedAt:  time.Now().UTC(),
		Debian:     index.Debian,
		Packages:   index.Packages,
	})
	if err != nil {
		return
	}
	_ = atomicWriteFile(repositoryDiskCachePath(cacheDir, channel), payload, 0o644)
}

func loadRepositoryIndex(channel Channel) (RepositoryIndex, error) {
	cfg, _ := currentCLIContext().Value(cliRepoCacheKey{}).(cliRepoCacheConfig)
	if cfg.cacheDir != "" && !cfg.forceRefresh {
		if index, ok := loadRepositoryIndexFromDiskCache(cfg.cacheDir, channel); ok {
			return index, nil
		}
	}
	index, err := loadAPTRepositoryIndex(channel)
	if err != nil {
		return RepositoryIndex{}, err
	}
	if cfg.cacheDir != "" && !currentPlanControl().dryRun {
		saveRepositoryIndexToDiskCache(cfg.cacheDir, channel, index)
	}
	return index, nil
}

func resolveRepositoryFile(baseURL, file string) (string, error) {
	base, err := url.Parse(strings.TrimRight(baseURL, "/") + "/")
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return "", appError("invalid_repository", "invalid repository base URL")
	}
	ref, err := url.Parse(strings.TrimSpace(file))
	if err != nil || ref.IsAbs() || ref.Host != "" || ref.User != nil || ref.RawQuery != "" || ref.Fragment != "" || strings.Contains(ref.Path, "%") || !validRepositoryRelativePath(ref.Path) {
		return "", appError("invalid_repository", "package filename must be a safe repository-relative path")
	}
	resolved := base.ResolveReference(ref)
	if !strings.EqualFold(resolved.Host, base.Host) || resolved.Scheme != base.Scheme || !strings.HasPrefix(resolved.Path, base.Path) {
		return "", appError("invalid_repository", "package URL must remain inside the repository origin and path")
	}
	return resolved.String(), nil
}

func downloadRepositoryPackage(baseURL, packageName, version string, entry RepositoryVersion, source string) (PackageArtifact, error) {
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
	raw, err := fetchBytesLimited(artifactURL, maxRepositoryPackageSize)
	if err != nil {
		return PackageArtifact{}, err
	}
	if entry.Size > 0 && int64(len(raw)) != entry.Size {
		return PackageArtifact{}, appError("checksum_mismatch", packageName+"=="+version+" (size mismatch)")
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
		return PackageArtifact{}, appError("checksum_mismatch", packageName+"=="+version)
	}
	storeRaw := raw
	if bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		storeRaw, err = debToZip(raw)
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
	for _, ch := range settings.Channels {
		if ch.Name == name {
			return ch, true
		}
	}
	return Channel{}, false
}

func repositoryIndexCacheKey(channel Channel) string {
	channel = defaultAPTChannel(channel)
	return strings.Join([]string{channel.Name, channel.URL, channel.Distribution, channel.Component, channel.Architecture, aptChannelKeyringPath(channel)}, "\x00")
}

func loadRepositoryIndexCached(channel Channel, cache map[string]RepositoryIndex) (RepositoryIndex, error) {
	if cache != nil {
		key := repositoryIndexCacheKey(channel)
		if index, exists := cache[key]; exists {
			return index, nil
		}
		index, err := loadRepositoryIndex(channel)
		if err != nil {
			return RepositoryIndex{}, err
		}
		cache[key] = index
		return index, nil
	}
	return loadRepositoryIndex(channel)
}

func findRepositoryVersionCached(settings Settings, requestedName, version, preferred string, cache map[string]RepositoryIndex) (string, Channel, string, RepositoryVersion, error) {
	ordered := orderedChannels(settings, preferred)
	var lastErr error
	sawValidIndex := false
	availableVersions := []string{}
	for _, ch := range ordered {
		index, err := loadRepositoryIndexCached(ch, cache)
		if err != nil {
			lastErr = err
			continue
		}
		sawValidIndex = true
		versions := index.Packages[normalizePackageName(requestedName)]
		for ver := range versions {
			availableVersions = append(availableVersions, ver)
		}
		var entry RepositoryVersion
		var candidate string
		var ok bool
		if strings.EqualFold(version, "latest") {
			entry, candidate, ok = latestRepositoryVersion(versions)
		} else {
			entry, candidate, ok = lookupRepositoryVersion(versions, version)
		}
		if ok {
			return ch.Name, ch, candidate, entry, nil
		}
	}
	if lastErr != nil && !sawValidIndex {
		return "", Channel{}, "", RepositoryVersion{}, lastErr
	}
	detail := requestedName + " " + version
	if len(availableVersions) > 0 {
		sortStrings(availableVersions)
		if len(availableVersions) > 5 {
			availableVersions = availableVersions[len(availableVersions)-5:]
		}
		detail += "; available: " + strings.Join(availableVersions, ", ")
	} else {
		detail += "; package not found in configured channels"
	}
	return "", Channel{}, "", RepositoryVersion{}, appError("version_not_found", detail)
}

func lookupRepositoryVersion(versions map[string]RepositoryVersion, wanted string) (RepositoryVersion, string, bool) {
	if entry, ok := versions[wanted]; ok {
		return entry, wanted, true
	}
	candidates := make([]string, 0, len(versions))
	for candidate := range versions {
		candidates = append(candidates, candidate)
	}
	sortStrings(candidates)
	for _, candidate := range candidates {
		if versionsEqual(candidate, wanted) {
			return versions[candidate], candidate, true
		}
	}
	return RepositoryVersion{}, "", false
}

func latestRepositoryVersion(versions map[string]RepositoryVersion) (RepositoryVersion, string, bool) {
	if len(versions) == 0 {
		return RepositoryVersion{}, "", false
	}
	versionNames := make([]string, 0, len(versions))
	for version := range versions {
		versionNames = append(versionNames, version)
	}
	best := versionNames[0]
	for _, candidate := range versionNames[1:] {
		var cmp int
		var err error
		if versions[candidate].Debian || versions[best].Debian {
			cmp, err = compareDebianVersions(candidate, best)
		} else {
			cmp, err = compareVersions(candidate, best)
		}
		if err == nil && cmp > 0 {
			best = candidate
		}
	}
	return versions[best], best, true
}

func orderedChannels(settings Settings, preferred string) []Channel {
	ordered := make([]Channel, 0, len(settings.Channels))
	if preferred != "" {
		if ch, ok := repositoryChannel(settings, preferred); ok {
			ordered = append(ordered, ch)
		}
	}
	for _, ch := range settings.Channels {
		if ch.Name != preferred {
			ordered = append(ordered, ch)
		}
	}
	return ordered
}

func selectRepositoryVersion(settings Settings, name, constraint, preferred string) (string, Channel, string, RepositoryVersion, error) {
	return selectRepositoryVersionCached(settings, name, constraint, preferred, nil)
}

func selectRepositoryVersionCached(settings Settings, name, constraint, preferred string, cache map[string]RepositoryIndex) (string, Channel, string, RepositoryVersion, error) {
	type candidate struct {
		repo    string
		channel Channel
		version string
		entry   RepositoryVersion
	}
	var stable, prerelease []candidate
	var lastErr error
	sawValidIndex := false
	for _, ch := range orderedChannels(settings, preferred) {
		index, err := loadRepositoryIndexCached(ch, cache)
		if err != nil {
			lastErr = err
			continue
		}
		sawValidIndex = true
		versions := index.Packages[normalizePackageName(name)]
		if len(versions) == 0 && len(index.Provides) > 0 {
			if providers := index.Provides[normalizePackageName(name)]; len(providers) > 0 {
				versions = index.Packages[providers[0]]
			}
		}
		versionNames := make([]string, 0, len(versions))
		for version := range versions {
			versionNames = append(versionNames, version)
		}
		sortStrings(versionNames)
		for _, version := range versionNames {
			ok, err := versionSatisfies(version, constraint)
			if err != nil || !ok {
				continue
			}
			item := candidate{repo: ch.Name, channel: ch, version: version, entry: versions[version]}
			if !item.entry.Debian && isPEP440Prerelease(version) {
				prerelease = append(prerelease, item)
			} else {
				stable = append(stable, item)
			}
		}
	}
	candidates := stable
	if specifierRequestsPrerelease(constraint) {
		candidates = append(append([]candidate{}, stable...), prerelease...)
	} else if len(candidates) == 0 {
		candidates = prerelease
	}
	if len(candidates) == 0 {
		if lastErr != nil && !sawValidIndex {
			return "", Channel{}, "", RepositoryVersion{}, lastErr
		}
		return "", Channel{}, "", RepositoryVersion{}, appError("dependency_not_found", name+constraint)
	}
	selected := candidates[0]
	for _, item := range candidates[1:] {
		var cmp int
		var err error
		if item.entry.Debian || selected.entry.Debian {
			cmp, err = compareDebianVersions(item.version, selected.version)
		} else {
			cmp, err = compareVersions(item.version, selected.version)
		}
		if err == nil && cmp > 0 {
			selected = item
		}
	}
	return selected.repo, selected.channel, selected.version, selected.entry, nil
}

func specifierRequestsPrerelease(constraints string) bool {
	for _, part := range strings.Split(constraints, ",") {
		part = strings.TrimSpace(part)
		for _, op := range []string{">=", "<=", "===", "==", "!=", "~=", ">>", "<<", ">", "<"} {
			if strings.HasPrefix(part, op) {
				wanted := strings.TrimSpace(strings.TrimPrefix(part, op))
				if parsed := parsePEP440(wanted); parsed.valid && (parsed.preRank < 3 || parsed.dev != nil) {
					return true
				}
				break
			}
		}
	}
	return false
}

func versionSatisfies(version, constraints string) (bool, error) {
	if strings.TrimSpace(constraints) == "" {
		return true, nil
	}
	for _, part := range strings.Split(constraints, ",") {
		part = strings.TrimSpace(part)
		op := ""
		for _, candidate := range []string{">=", "<=", "===", "==", "!=", "~=", ">>", "<<", ">", "<"} {
			if strings.HasPrefix(part, candidate) {
				op = candidate
				break
			}
		}
		if op == "" {
			return false, fmt.Errorf("unsupported version constraint %q", part)
		}
		wanted := strings.TrimSpace(strings.TrimPrefix(part, op))
		if wanted == "" {
			return false, fmt.Errorf("missing version in constraint %q", part)
		}
		if op == "===" {
			if !strings.EqualFold(version, wanted) {
				return false, nil
			}
			continue
		}

		if strings.HasSuffix(wanted, ".*") {
			if op != "==" && op != "!=" {
				return false, fmt.Errorf("wildcard versions are only valid with == and !=")
			}
			prefix := parsePEP440(strings.TrimSuffix(wanted, ".*"))
			if !prefix.valid || prefix.preRank != 3 || prefix.post != nil || prefix.dev != nil || len(prefix.local) != 0 {
				return false, fmt.Errorf("invalid PEP 440 wildcard version %q", wanted)
			}
			matched, err := versionMatchesReleasePrefix(version, prefix, len(prefix.release))
			if err != nil {
				return false, err
			}
			if op == "!=" {
				matched = !matched
			}
			if !matched {
				return false, nil
			}
			continue
		}

		candidateVersion := parsePEP440(version)
		wantedVersion := parsePEP440(wanted)
		if !candidateVersion.valid || !wantedVersion.valid || strings.ContainsAny(version+wanted, ":~-") || op == ">>" || op == "<<" {
			return compareVersionConstraint(version, wanted, op)
		}
		if op != "==" && op != "!=" && len(wantedVersion.local) != 0 {
			return false, fmt.Errorf("local versions are not valid with %s", op)
		}
		if len(wantedVersion.local) == 0 {
			candidateVersion.local = nil
		}
		cmp := compareParsedPEP440(candidateVersion, wantedVersion)
		pass := false
		switch op {
		case "==", "=":
			pass = cmp == 0
		case "!=":
			pass = cmp != 0
		case ">=":
			pass = cmp >= 0
		case "<=":
			pass = cmp <= 0
		case ">", ">>":
			pass = cmp > 0
			if pass && candidateVersion.post != nil && wantedVersion.post == nil && sameRelease(candidateVersion, wantedVersion) && candidateVersion.preRank == wantedVersion.preRank && compareNumericStrings(candidateVersion.preNum, wantedVersion.preNum) == 0 {
				pass = false
			}
		case "<", "<<":
			pass = cmp < 0
			if pass && (candidateVersion.preRank < 3 || candidateVersion.dev != nil) && wantedVersion.preRank == 3 && wantedVersion.dev == nil && sameRelease(candidateVersion, wantedVersion) {
				pass = false
			}
		case "~=":
			if len(wantedVersion.release) < 2 {
				return false, fmt.Errorf("~= requires at least two release components")
			}
			if cmp >= 0 {
				var err error
				pass, err = versionMatchesReleasePrefix(version, wantedVersion, len(wantedVersion.release)-1)
				if err != nil {
					return false, err
				}
			}
		}
		if !pass {
			return false, nil
		}
	}
	return true, nil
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

type SearchResult struct {
	Channel     string `json:"channel"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	Installed   bool   `json:"installed"`
}

type PackageInfo struct {
	Channel           string   `json:"channel"`
	Name              string   `json:"name"`
	Version           string   `json:"version"`
	Architecture      string   `json:"architecture"`
	Size              int64    `json:"size"`
	Dependencies      string   `json:"dependencies,omitempty"`
	HostDependencies  []string `json:"host_dependencies,omitempty"`
	Provides          string   `json:"provides,omitempty"`
	Description       string   `json:"description,omitempty"`
	InstalledVersion  string   `json:"installed_version,omitempty"`
	AvailableVersions []string `json:"available_versions,omitempty"`
}

func searchRepositoryPackages(settings Settings, db Database, query string, installedOnly bool) ([]SearchResult, error) {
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
		index, err := loadRepositoryIndexCached(ch, cache)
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
					hostDeps = append(hostDeps, alt[0]+"=="+version)
					break
				}
			}
		}
	}
	sort.Strings(hostDeps)
	return PackageInfo{Channel: pkg.Source, Name: pkg.Name, Version: pkg.Version, Architecture: pkg.Architecture, Size: pkg.Size, Dependencies: strings.Join(pkg.Dependencies, ", "), HostDependencies: hostDeps, Provides: pkg.Provides, Description: pkg.Description, InstalledVersion: pkg.Version}
}

func inspectRepositoryPackage(settings Settings, db Database, spec string) (PackageInfo, error) {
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
	chName, _, resolvedVer, entry, err := findRepositoryVersionCached(settings, name, version, repo, cache)
	if err != nil {
		return PackageInfo{}, err
	}
	key := normalizePackageName(name)
	available := []string{}
	if ch, ok := repositoryChannel(settings, chName); ok {
		if idx, idxErr := loadRepositoryIndexCached(ch, cache); idxErr == nil {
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
								hostDeps = append(hostDeps, alt[0]+"=="+hostVer)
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
