package spkg

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/version"
)

const (
	MaxRepositoryPackageSize = int64(256 << 20)
	RepositoryCacheTTL       = 15 * time.Minute
)

// CacheOptions controls signed SPKG index caching.
type CacheOptions struct {
	CacheDir     string
	ForceRefresh bool
	DryRun       bool
}

func repositoryCacheBase64Len(n int64) int64 { return (n + 2) / 3 * 4 }

func readCappedCacheFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, apperrors.New("io_error", err.Error())
	}
	defer f.Close()
	payload, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, apperrors.New("io_error", err.Error())
	}
	if int64(len(payload)) > maxBytes {
		return nil, apperrors.New("io_error", "repository cache file exceeds size limit")
	}
	return payload, nil
}

func decodeRelativePathSegments(value string) ([]string, error) {
	if value == "" || strings.Contains(value, "\\") || strings.HasPrefix(value, "/") {
		return nil, fmt.Errorf("unsafe relative path")
	}
	rawSegments := strings.Split(value, "/")
	segments := make([]string, 0, len(rawSegments))
	for _, raw := range rawSegments {
		seg, err := url.PathUnescape(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid percent-encoding in path segment %q", raw)
		}
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "/\\") {
			return nil, fmt.Errorf("unsafe path segment %q", raw)
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("control character in path segment %q", raw)
			}
		}
		segments = append(segments, seg)
	}
	return segments, nil
}

func ResolveRepositoryFile(baseURL, file string) (string, error) {
	base, err := url.Parse(strings.TrimRight(baseURL, "/") + "/")
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return "", apperrors.New("invalid_repository", "invalid repository base URL")
	}
	trimmed := strings.TrimSpace(file)
	// Reject absolute URLs, scheme-relative refs, and query/fragment
	// smuggling on the raw string before segment decoding.
	if err := func() error {
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			return fmt.Errorf("unsafe")
		}
		parsed, parseErr := url.Parse(trimmed)
		if parseErr != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Scheme != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
			return fmt.Errorf("unsafe")
		}
		return nil
	}(); err != nil {
		return "", apperrors.New("invalid_repository", "package filename must be a safe repository-relative path")
	}
	segments, segErr := decodeRelativePathSegments(trimmed)
	if segErr != nil {
		return "", apperrors.New("invalid_repository", "package filename must be a safe repository-relative path")
	}
	escaped := make([]string, len(segments))
	for i, seg := range segments {
		escaped[i] = url.PathEscape(seg)
	}
	ref := &url.URL{Path: strings.Join(segments, "/"), RawPath: strings.Join(escaped, "/")}
	resolved := base.ResolveReference(ref)
	if !strings.EqualFold(resolved.Host, base.Host) || resolved.Scheme != base.Scheme || !strings.HasPrefix(resolved.Path, base.Path) {
		return "", apperrors.New("invalid_repository", "package URL must remain inside the repository origin and path")
	}
	return resolved.String(), nil
}

func RepositoryChannel(settings domain.Settings, name string) (domain.Channel, bool) {
	for _, ch := range settings.Channels {
		if ch.Name == name {
			return ch, true
		}
	}
	return domain.Channel{}, false
}

// RepositoryIndexCacheKey computes the stable cache identity for a channel.
func RepositoryIndexCacheKey(channel domain.Channel) string {
	return strings.Join([]string{channel.Name, channel.URL, ChannelKeyringPath(channel)}, "\x00")
}

// LoadRepositoryIndexCached uses the per-invocation index map when supplied.
func LoadRepositoryIndexCached(ctx context.Context, channel domain.Channel, opts CacheOptions, cache map[string]domain.RepositoryIndex) (domain.RepositoryIndex, error) {
	key := RepositoryIndexCacheKey(channel)
	if cache != nil {
		if index, ok := cache[key]; ok {
			return index, nil
		}
		index, err := LoadSnowpkgIndexWithOptions(ctx, channel, opts)
		if err != nil {
			return domain.RepositoryIndex{}, err
		}
		cache[key] = index
		return index, nil
	}
	return LoadSnowpkgIndexWithOptions(ctx, channel, opts)
}

// LoadRepositoryIndex is the SPKG-only channel index loader.
func LoadRepositoryIndex(ctx context.Context, channel domain.Channel, opts CacheOptions) (domain.RepositoryIndex, error) {
	return LoadSnowpkgIndexWithOptions(ctx, channel, opts)
}

// OrderedChannels returns configured channels with the explicitly preferred one first.
func OrderedChannels(settings domain.Settings, preferred string) []domain.Channel {
	ordered := make([]domain.Channel, 0, len(settings.Channels))
	if preferred != "" {
		if ch, ok := RepositoryChannel(settings, preferred); ok {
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

// LookupRepositoryVersion finds an exact or version-equivalent SPKG entry.
func LookupRepositoryVersion(versions map[string]domain.RepositoryVersion, wanted string) (domain.RepositoryVersion, string, bool) {
	if entry, ok := versions[wanted]; ok {
		return entry, wanted, true
	}
	keys := make([]string, 0, len(versions))
	for key := range versions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if version.Equal(key, wanted) {
			return versions[key], key, true
		}
	}
	return domain.RepositoryVersion{}, "", false
}

// LatestRepositoryVersion returns the highest version using Snowman's version ordering.
func LatestRepositoryVersion(versions map[string]domain.RepositoryVersion) (domain.RepositoryVersion, string, bool) {
	if len(versions) == 0 {
		return domain.RepositoryVersion{}, "", false
	}
	keys := make([]string, 0, len(versions))
	for key := range versions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	best := keys[0]
	for _, candidate := range keys[1:] {
		if cmp, err := version.Compare(candidate, best); err == nil && cmp > 0 {
			best = candidate
		}
	}
	return versions[best], best, true
}

// FindRepositoryVersionCached resolves an exact version or latest across channels.
func FindRepositoryVersionCached(ctx context.Context, settings domain.Settings, requestedName, wantedVersion, preferred string, opts CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	ordered := OrderedChannels(settings, preferred)
	if preferred != "" {
		if ch, ok := RepositoryChannel(settings, preferred); !ok {
			return "", domain.Channel{}, "", domain.RepositoryVersion{}, apperrors.New("channel_not_found", preferred)
		} else {
			ordered = []domain.Channel{ch}
		}
	}
	var lastErr error
	sawIndex, sawPackage := false, false
	available := []string{}
	key := version.NormalizePackageName(requestedName)
	for _, ch := range ordered {
		index, err := LoadRepositoryIndexCached(ctx, ch, opts, cache)
		if err != nil {
			lastErr = err
			continue
		}
		sawIndex = true
		versions := index.Packages[key]
		if len(versions) > 0 {
			sawPackage = true
		}
		for ver := range versions {
			available = append(available, ver)
		}
		var entry domain.RepositoryVersion
		var resolved string
		var found bool
		if strings.EqualFold(wantedVersion, "latest") {
			entry, resolved, found = LatestRepositoryVersion(versions)
		} else {
			entry, resolved, found = LookupRepositoryVersion(versions, wantedVersion)
		}
		if found {
			return ch.Name, ch, resolved, entry, nil
		}
	}
	if lastErr != nil && !sawIndex {
		return "", domain.Channel{}, "", domain.RepositoryVersion{}, lastErr
	}
	detail := requestedName + " " + wantedVersion
	if !sawPackage {
		return "", domain.Channel{}, "", domain.RepositoryVersion{}, apperrors.New("package_not_found", requestedName)
	}
	sort.Strings(available)
	deduped := available[:0]
	for i, v := range available {
		if i == 0 || v != available[i-1] {
			deduped = append(deduped, v)
		}
	}
	available = deduped
	if len(available) > 5 {
		available = available[len(available)-5:]
	}
	if len(available) > 0 {
		detail += "; available: " + strings.Join(available, ", ")
	}
	return "", domain.Channel{}, "", domain.RepositoryVersion{}, apperrors.New("version_not_found", detail)
}

// SelectRepositoryVersionCached resolves the version satisfying a
// constraint using a TOTAL deterministic order (Phase 7, B8), so the
// result never depends on Go map iteration order or index layout:
//
//  1. Channel rank per OrderedChannels(settings, preferred): the
//     preferred channel (explicit channel pin / qualified-spec pin /
//     requirer's or installed package's Source, as supplied by the
//     caller) first, then configured channel order. Callers apply
//     explicit command-line pins and installed-source preference
//     BEFORE this selection (see app.resolveDependencyGroup), so this
//     rank is the channel-preference input that remains here.
//  2. Highest version satisfying the constraint (version.Compare).
//  3. Provider package name (normalized), then channel name, then
//     version string, then entry file — tie-breaks that only matter
//     for virtual entries (index key != entry.Package) or duplicate
//     channel names; they make the order total.
//
// SPKG/2 index and manifest entries carry no Provides list (the
// snowpkgEntry schema has no providers field), so virtual provision
// is expressed only by an index key whose entry.Package names the
// real provider; step 3 keeps that provider choice deterministic.
func SelectRepositoryVersionCached(ctx context.Context, settings domain.Settings, name, constraint, preferred string, opts CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	type candidate struct {
		repo     string
		channel  domain.Channel
		rank     int
		ver      string
		entry    domain.RepositoryVersion
		provider string
	}
	candidates := []candidate{}
	var lastErr error
	sawIndex := false
	key := version.NormalizePackageName(name)
	for rank, ch := range OrderedChannels(settings, preferred) {
		index, err := LoadRepositoryIndexCached(ctx, ch, opts, cache)
		if err != nil {
			lastErr = err
			continue
		}
		sawIndex = true
		versions := index.Packages[key]
		vers := make([]string, 0, len(versions))
		for ver := range versions {
			vers = append(vers, ver)
		}
		sort.Strings(vers)
		for _, ver := range vers {
			entry := versions[ver]
			ok, checkErr := version.Satisfies(ver, constraint)
			if checkErr == nil && ok {
				provider := entry.Package
				if provider == "" {
					provider = name
				}
				candidates = append(candidates, candidate{repo: ch.Name, channel: ch, rank: rank, ver: ver, entry: entry, provider: version.NormalizePackageName(provider)})
			}
		}
	}
	if len(candidates) == 0 {
		if lastErr != nil && !sawIndex {
			return "", domain.Channel{}, "", domain.RepositoryVersion{}, lastErr
		}
		return "", domain.Channel{}, "", domain.RepositoryVersion{}, apperrors.New("dependency_not_found", name+constraint)
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if cmp, err := version.Compare(a.ver, b.ver); err == nil && cmp != 0 {
			return cmp > 0
		}
		if a.provider != b.provider {
			return a.provider < b.provider
		}
		if a.repo != b.repo {
			return a.repo < b.repo
		}
		if a.ver != b.ver {
			return a.ver < b.ver
		}
		return a.entry.File < b.entry.File
	})
	best := candidates[0]
	return best.repo, best.channel, best.ver, best.entry, nil
}
