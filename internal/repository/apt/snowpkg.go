package apt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/console"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	versionpkg "github.com/oversonv/snowman/internal/version"
)

type snowpkgIndex struct {
	Format   int            `json:"format"`
	Channel  string         `json:"channel"`
	Packages []snowpkgEntry `json:"packages"`
}

type snowpkgEntry struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	Architecture string `json:"architecture"`
	// Platform is the optional GOOS ("android"/"linux") stamped by the
	// repacker. Absent in legacy indexes (backcompat: treated as
	// matching any runtime, as before platform filtering existed).
	Platform          string   `json:"platform,omitempty"`
	License           string   `json:"license"`
	Filename          string   `json:"filename"`
	SHA256            string   `json:"sha256"`
	Size              int64    `json:"size"`
	Dependencies      []string `json:"dependencies"`
	Entrypoints       []string `json:"entrypoints"`
	MaintainerScripts []string `json:"maintainer_scripts"`
}

// IsSnowpkgChannel reports whether a channel uses the snowpkg JSON
// index format (explicit Format "spkg", the current default channel
// name "spkg", or the historical default channel name "snowpkg" — the
// legacy name still dispatches for untouched legacy entries and
// manually added ones).
func IsSnowpkgChannel(channel domain.Channel) bool {
	name := strings.TrimSpace(channel.Name)
	return channel.Format == "spkg" ||
		strings.EqualFold(name, "spkg") ||
		strings.EqualFold(name, "snowpkg")
}

const (
	maxSnowpkgIndexBytes = int64(32 << 20)
	maxSnowpkgSigBytes   = int64(1 << 20)
)

// maxSnowpkgCacheFileBytes bounds the snowpkg disk-cache read: the
// 32 MiB index cap and 1 MiB signature cap, base64-inflated, plus
// slack for JSON keys. Same readCappedCacheFile discipline as the APT
// cache. A var so tests can shrink it.
var maxSnowpkgCacheFileBytes = repositoryCacheBase64Len(maxSnowpkgIndexBytes) +
	repositoryCacheBase64Len(maxSnowpkgSigBytes) + (1 << 20)

// cachedSnowpkgIndex is the on-disk snowpkg cache form (Lane A / P1-4):
// the raw signed material exactly as fetched, re-verified with gpgv on
// every hit before parsing — never trusted as parsed state.
type cachedSnowpkgIndex struct {
	ChannelURL    string `json:"channel_url"`
	Keyring       string `json:"keyring,omitempty"`
	FetchedAtUnix int64  `json:"fetched_at_unix"`
	IndexBytes    []byte `json:"index_bytes"`
	SigBytes      []byte `json:"sig_bytes"`
}

func snowpkgDiskCachePath(cacheDir string, channel domain.Channel) string {
	sum := sha256.Sum256([]byte(RepositoryIndexCacheKey(channel)))
	// 32 hex chars (16 bytes), same keying as repositoryDiskCachePath,
	// with a distinct suffix so the two caches never collide.
	return filepath.Join(cacheDir, hex.EncodeToString(sum[:16])+".snowpkg.json")
}

// LoadSnowpkgIndex fetches, signature-verifies, and parses a snowpkg
// repository index.json with no disk cache (kept signature for existing
// callers/tests; LoadRepositoryIndex uses the caching variant).
func LoadSnowpkgIndex(ctx context.Context, channel domain.Channel) (domain.RepositoryIndex, error) {
	return LoadSnowpkgIndexWithOptions(ctx, channel, CacheOptions{})
}

// LoadSnowpkgIndexWithOptions loads a snowpkg index honoring opts like
// the APT loader: within RepositoryCacheTTL a disk-cache hit is used
// (after gpgv re-verification of the cached bytes and the format==2
// check, before any parsing into results); ForceRefresh bypasses the
// cache and fetches; an expired entry refetches. A tampered cached
// signature is an error, not a silent refetch, so cache poisoning is
// loud. Cache-write failures are best-effort warnings (the fetch
// already succeeded), mirroring the APT cache save path.
func LoadSnowpkgIndexWithOptions(ctx context.Context, channel domain.Channel, opts CacheOptions) (domain.RepositoryIndex, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	channel = domain.DefaultChannel(channel)
	base, err := url.Parse(strings.TrimRight(channel.URL, "/") + "/")
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return domain.RepositoryIndex{}, apperrors.New("invalid_repository", "invalid snowpkg repository URL")
	}
	if opts.CacheDir != "" && !opts.ForceRefresh {
		if index, raw, hit, cacheErr := loadSnowpkgFromDiskCache(ctx, opts.CacheDir, channel); cacheErr != nil {
			return domain.RepositoryIndex{}, cacheErr
		} else if hit {
			// LOCK-P1: snapshot the verified cached raw bytes too.
			if !opts.DryRun {
				if err := persistSpkgIndexSnapshot(opts.CacheDir, index, raw); err != nil {
					console.RenderWarningTree(os.Stderr, fmt.Sprintf("could not save index snapshot for %s: %v", channel.Name, err), "", "", console.ColorsEnabled(os.Stderr))
				}
			}
			return index, nil
		}
	}
	indexURL := base.ResolveReference(&url.URL{Path: "index.json"}).String()
	indexRaw, err := FetchBytesLimited(ctx, indexURL, maxSnowpkgIndexBytes)
	if err != nil {
		return domain.RepositoryIndex{}, err
	}
	sigURL := base.ResolveReference(&url.URL{Path: "index.json.sig"}).String()
	sigRaw, err := FetchBytesLimited(ctx, sigURL, maxSnowpkgSigBytes)
	if err != nil {
		return domain.RepositoryIndex{}, apperrors.New("repository_signature", "cannot fetch index signature: "+err.Error())
	}
	if err := VerifyAPTReleaseSignature(ctx, indexRaw, sigRaw, channel); err != nil {
		return domain.RepositoryIndex{}, apperrors.New("repository_signature", err.Error())
	}
	result, err := parseSnowpkgIndex(indexRaw)
	if err != nil {
		return domain.RepositoryIndex{}, err
	}
	if opts.CacheDir != "" && !opts.DryRun {
		if err := saveSnowpkgToDiskCache(opts.CacheDir, channel, indexRaw, sigRaw); err != nil {
			console.RenderWarningTree(os.Stderr, fmt.Sprintf("could not save repository cache for %s: %v", channel.Name, err), "", "", console.ColorsEnabled(os.Stderr))
		}
		// LOCK-P1: persist the content-addressed index snapshot.
		if err := persistSpkgIndexSnapshot(opts.CacheDir, result, indexRaw); err != nil {
			console.RenderWarningTree(os.Stderr, fmt.Sprintf("could not save index snapshot for %s: %v", channel.Name, err), "", "", console.ColorsEnabled(os.Stderr))
		}
	}
	return result, nil
}

// loadSnowpkgFromDiskCache returns (index, true, nil) on a verified
// fresh hit, (zero, false, nil) on any miss (absent, undecodable,
// over-cap, stale, or mismatched channel/keyring), and a
// repository_signature error when a fresh entry's cached signature
// fails re-verification.
func loadSnowpkgFromDiskCache(ctx context.Context, cacheDir string, channel domain.Channel) (domain.RepositoryIndex, []byte, bool, error) {
	payload, err := readCappedCacheFile(snowpkgDiskCachePath(cacheDir, channel), maxSnowpkgCacheFileBytes)
	if err != nil {
		return domain.RepositoryIndex{}, nil, false, nil
	}
	var cached cachedSnowpkgIndex
	if err := json.Unmarshal(payload, &cached); err != nil {
		return domain.RepositoryIndex{}, nil, false, nil
	}
	now := time.Now()
	fetchedAt := time.Unix(cached.FetchedAtUnix, 0)
	if cached.ChannelURL != channel.URL || cached.Keyring != ChannelKeyringPath(channel) || cached.FetchedAtUnix <= 0 || fetchedAt.After(now.Add(10*time.Minute)) || now.Sub(fetchedAt) > RepositoryCacheTTL {
		return domain.RepositoryIndex{}, nil, false, nil
	}
	if len(cached.IndexBytes) == 0 || int64(len(cached.IndexBytes)) > maxSnowpkgIndexBytes || len(cached.SigBytes) == 0 || int64(len(cached.SigBytes)) > maxSnowpkgSigBytes {
		return domain.RepositoryIndex{}, nil, false, nil
	}
	if err := VerifyAPTReleaseSignature(ctx, cached.IndexBytes, cached.SigBytes, channel); err != nil {
		return domain.RepositoryIndex{}, nil, false, apperrors.New("repository_signature", err.Error())
	}
	index, parseErr := parseSnowpkgIndex(cached.IndexBytes)
	if parseErr != nil {
		return domain.RepositoryIndex{}, nil, false, parseErr
	}
	return index, cached.IndexBytes, true, nil
}

// saveSnowpkgToDiskCache persists verified raw index+signature bytes.
// Mirrors saveCachedRepositoryIndex (0700 dir, 0600 file, atomic write)
// and reports failures to the caller, which warns best-effort.
func saveSnowpkgToDiskCache(cacheDir string, channel domain.Channel, indexRaw, sigRaw []byte) error {
	if cacheDir == "" {
		return nil
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(cacheDir, 0o700); err != nil {
		return err
	}
	payload, err := json.Marshal(cachedSnowpkgIndex{
		ChannelURL:    channel.URL,
		Keyring:       ChannelKeyringPath(channel),
		FetchedAtUnix: time.Now().UTC().Unix(),
		IndexBytes:    indexRaw,
		SigBytes:      sigRaw,
	})
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(snowpkgDiskCachePath(cacheDir, channel), payload, 0o600)
}

// parseSnowpkgIndex validates format==2 before building any package
// entries, then converts the verified index bytes to a RepositoryIndex.
func parseSnowpkgIndex(indexRaw []byte) (domain.RepositoryIndex, error) {
	return parseSnowpkgIndexFor(indexRaw, platform.GOOS, platform.GOARCH)
}

// snowpkgPlatformMatches reports whether an index entry's optional
// platform (GOOS) matches the runtime: legacy entries without a
// platform match any runtime (backcompat); entries stamped with a
// different GOOS (e.g. an android build on linux/arm64) never match.
func snowpkgPlatformMatches(entryPlatform, runtimeGOOS string) bool {
	p := strings.ToLower(strings.TrimSpace(entryPlatform))
	return p == "" || p == strings.ToLower(strings.TrimSpace(runtimeGOOS))
}

// parseSnowpkgIndexFor is parseSnowpkgIndex against an explicit
// runtime (goos/goarch). This is the single selection choke point for
// spkg entries: Find/Select/Latest all operate on the RepositoryIndex
// built here, so platform filtering here covers every lookup path.
// Filtering happens BEFORE duplicate detection, so entries for other
// platforms (e.g. android/arm64 on a linux/arm64 host, both GOARCH
// arm64) never collide with the runtime's own entry; conflicting
// duplicates among selectable (arch+platform-matching) entries still
// error, keyed by (normalizedName, version) within that set.
func parseSnowpkgIndexFor(indexRaw []byte, goos, goarch string) (domain.RepositoryIndex, error) {
	var index snowpkgIndex
	if err := json.Unmarshal(indexRaw, &index); err != nil {
		return domain.RepositoryIndex{}, apperrors.New("invalid_repository", "invalid snowpkg index: "+err.Error())
	}
	if index.Format != 2 {
		return domain.RepositoryIndex{}, apperrors.New("invalid_repository", fmt.Sprintf("unsupported snowpkg index format %d", index.Format))
	}
	indexSum := sha256.Sum256(indexRaw)
	result := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{}, IndexIdentity: hex.EncodeToString(indexSum[:])}
	loadedNative := false
	hasMatching := false
	for _, item := range index.Packages {
		if item.Architecture != "all" && item.Architecture != goarch {
			continue
		}
		if !snowpkgPlatformMatches(item.Platform, goos) {
			continue
		}
		hasMatching = true
		if item.Architecture == goarch {
			loadedNative = true
		}
		key := versionpkg.NormalizePackageName(item.Name)
		if result.Packages[key] == nil {
			result.Packages[key] = map[string]domain.RepositoryVersion{}
		}
		if previous, exists := result.Packages[key][item.Version]; exists {
			if previous.File != item.Filename || previous.SHA256 != item.SHA256 {
				return domain.RepositoryIndex{}, apperrors.New("invalid_repository", "conflicting duplicate package entry: "+item.Name+"#"+item.Version)
			}
			continue
		}
		result.Packages[key][item.Version] = domain.RepositoryVersion{
			File:         item.Filename,
			SHA256:       item.SHA256,
			Size:         item.Size,
			Package:      item.Name,
			Version:      item.Version,
			Architecture: item.Architecture,
			Platform:     strings.ToLower(strings.TrimSpace(item.Platform)),
			Dependencies: strings.Join(item.Dependencies, ", "),
			Format:       "spkg",
		}
	}
	_ = loadedNative
	if len(index.Packages) > 0 && !hasMatching {
		return domain.RepositoryIndex{}, apperrors.New("unsupported_architecture", "snowpkg index has no "+goarch+" packages")
	}
	BuildProvidesIndex(&result)
	return result, nil
}
