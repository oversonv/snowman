package app

import (
	"context"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/repository/apt"
)

// RepositoryLoader is the repository-fetch seam as consumed by this
// package: the three cached apt lookups app's search, inspect, install,
// plan, and update paths call. It is defined here (consumer side) with
// exactly the apt signatures app already uses, so the production adapter
// below delegates 1:1 with no change in behavior — channel ordering,
// disk-cache policy, signature verification, and error codes all stay in
// internal/repository/apt.
//
// Tests in this package may substitute a fake by assigning
// repositoryLoader (see repository_loader_test.go) to exercise app's search/inspect/resolve
// logic without spinning up a signed httptest repository. Production code
// never reassigns repositoryLoader.
type RepositoryLoader interface {
	LoadIndexCached(ctx context.Context, channel domain.Channel, opts apt.CacheOptions, cache map[string]domain.RepositoryIndex) (domain.RepositoryIndex, error)
	FindVersionCached(ctx context.Context, settings domain.Settings, requestedName, wantedVersion, preferred string, opts apt.CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error)
	SelectVersionCached(ctx context.Context, settings domain.Settings, name, constraint, preferred string, opts apt.CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error)
}

// aptRepositoryLoader is the production RepositoryLoader: a thin adapter
// over the apt package's cached repository functions.
type aptRepositoryLoader struct{}

func (aptRepositoryLoader) LoadIndexCached(ctx context.Context, channel domain.Channel, opts apt.CacheOptions, cache map[string]domain.RepositoryIndex) (domain.RepositoryIndex, error) {
	return apt.LoadRepositoryIndexCached(ctx, channel, opts, cache)
}

func (aptRepositoryLoader) FindVersionCached(ctx context.Context, settings domain.Settings, requestedName, wantedVersion, preferred string, opts apt.CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	return apt.FindRepositoryVersionCached(ctx, settings, requestedName, wantedVersion, preferred, opts, cache)
}

func (aptRepositoryLoader) SelectVersionCached(ctx context.Context, settings domain.Settings, name, constraint, preferred string, opts apt.CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	return apt.SelectRepositoryVersionCached(ctx, settings, name, constraint, preferred, opts, cache)
}

// repositoryLoader is the active RepositoryLoader. It defaults to the apt
// adapter; only tests in this package may swap it (and must restore it).
// Swapping is not safe concurrently with app operations, so loader tests
// must not run parallel.
var repositoryLoader RepositoryLoader = aptRepositoryLoader{}
