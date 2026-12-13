package apt

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	versionpkg "github.com/oversonv/snowman/internal/version"
)

type snowpkgIndex struct {
	Format   int             `json:"format"`
	Channel  string          `json:"channel"`
	Packages []snowpkgEntry  `json:"packages"`
}

type snowpkgEntry struct {
	Name                string   `json:"name"`
	Version             string   `json:"version"`
	Architecture        string   `json:"architecture"`
	License             string   `json:"license"`
	Filename            string   `json:"filename"`
	SHA256              string   `json:"sha256"`
	Size                int64    `json:"size"`
	Dependencies        []string `json:"dependencies"`
	Entrypoints         []string `json:"entrypoints"`
	MaintainerScripts   []string `json:"maintainer_scripts"`
}

func IsSnowpkgChannel(channel domain.Channel) bool {
	return strings.EqualFold(channel.Name, "snowpkg")
}

func LoadSnowpkgIndex(ctx context.Context, channel domain.Channel) (domain.RepositoryIndex, error) {
	channel = DefaultChannel(channel)
	base, err := url.Parse(strings.TrimRight(channel.URL, "/") + "/")
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return domain.RepositoryIndex{}, apperrors.New("invalid_repository", "invalid snowpkg repository URL")
	}
	indexURL := base.ResolveReference(&url.URL{Path: "index.json"}).String()
	indexRaw, err := FetchBytesLimited(ctx, indexURL, 32<<20)
	if err != nil {
		return domain.RepositoryIndex{}, err
	}
	sigURL := base.ResolveReference(&url.URL{Path: "index.json.sig"}).String()
	sigRaw, err := FetchBytesLimited(ctx, sigURL, 1<<20)
	if err != nil {
		return domain.RepositoryIndex{}, apperrors.New("repository_signature", "cannot fetch index signature: "+err.Error())
	}
	if err := VerifyAPTReleaseSignature(ctx, indexRaw, sigRaw, channel); err != nil {
		return domain.RepositoryIndex{}, apperrors.New("repository_signature", err.Error())
	}
	var index snowpkgIndex
	if err := json.Unmarshal(indexRaw, &index); err != nil {
		return domain.RepositoryIndex{}, apperrors.New("invalid_repository", "invalid snowpkg index: "+err.Error())
	}
	if index.Format != 2 {
		return domain.RepositoryIndex{}, apperrors.New("invalid_repository", fmt.Sprintf("unsupported snowpkg index format %d", index.Format))
	}
	result := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{}}
	loadedNative := false
	for _, item := range index.Packages {
		if item.Architecture != "all" && item.Architecture != platform.GOARCH {
			continue
		}
		if item.Architecture == platform.GOARCH {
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
			Dependencies: strings.Join(item.Dependencies, ", "),
		}
	}
	if !loadedNative && len(index.Packages) > 0 {
		hasNative := false
		for _, item := range index.Packages {
			if item.Architecture == platform.GOARCH || item.Architecture == "all" {
				hasNative = true
			}
		}
		if !hasNative {
			return domain.RepositoryIndex{}, apperrors.New("unsupported_architecture", "snowpkg index has no "+platform.GOARCH+" packages")
		}
	}
	BuildProvidesIndex(&result)
	return result, nil
}

