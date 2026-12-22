package app

import (
	"context"

	"github.com/oversonv/snowman/internal/domain"
	repository "github.com/oversonv/snowman/internal/repository/spkg"
)

// RepositoryLoader is the application-facing SPKG index and version lookup seam.
// Tests can replace repositoryLoader with a fake to exercise resolution without
// creating a signed repository; production uses the SPKG-only implementation.
type RepositoryLoader interface {
	LoadIndexCached(ctx context.Context, channel domain.Channel, opts repository.CacheOptions, cache map[string]domain.RepositoryIndex) (domain.RepositoryIndex, error)
	FindVersionCached(ctx context.Context, settings domain.Settings, requestedName, wantedVersion, preferred string, opts repository.CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error)
	SelectVersionCached(ctx context.Context, settings domain.Settings, name, constraint, preferred string, opts repository.CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error)
}

type spkgRepositoryLoader struct{}

func (spkgRepositoryLoader) LoadIndexCached(ctx context.Context, channel domain.Channel, opts repository.CacheOptions, cache map[string]domain.RepositoryIndex) (domain.RepositoryIndex, error) {
	return repository.LoadRepositoryIndexCached(ctx, channel, opts, cache)
}
func (spkgRepositoryLoader) FindVersionCached(ctx context.Context, settings domain.Settings, requestedName, wantedVersion, preferred string, opts repository.CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	return repository.FindRepositoryVersionCached(ctx, settings, requestedName, wantedVersion, preferred, opts, cache)
}
func (spkgRepositoryLoader) SelectVersionCached(ctx context.Context, settings domain.Settings, name, constraint, preferred string, opts repository.CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	return repository.SelectRepositoryVersionCached(ctx, settings, name, constraint, preferred, opts, cache)
}

var repositoryLoader RepositoryLoader = spkgRepositoryLoader{}
