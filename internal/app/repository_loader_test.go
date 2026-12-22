package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	repository "github.com/oversonv/snowman/internal/repository/spkg"
	gversion "github.com/oversonv/snowman/internal/version"
)

// ARCH-07: fakeRepositoryLoader proves the app-side repository seam.
// Before this seam, exercising Search/Inspect/ResolvePackage logic from
// package app required duplicating the signed httptest SPKG fixtures used
// by the CLI SPKG integration tests (gpg keygen + signing + HTTP server);
// no app test covered these paths at all. These tests run with no network,
// no gpg, and no signing fixture.
type fakeRepositoryLoader struct {
	indexes map[string]domain.RepositoryIndex // by channel name
	errs    map[string]error                  // by channel name
}

func (f fakeRepositoryLoader) indexFor(channel domain.Channel) (domain.RepositoryIndex, error) {
	if err := f.errs[channel.Name]; err != nil {
		return domain.RepositoryIndex{}, err
	}
	index, ok := f.indexes[channel.Name]
	if !ok {
		return domain.RepositoryIndex{}, errors.New("fake loader: no index for channel " + channel.Name)
	}
	return index, nil
}

func (f fakeRepositoryLoader) LoadIndexCached(_ context.Context, channel domain.Channel, _ repository.CacheOptions, cache map[string]domain.RepositoryIndex) (domain.RepositoryIndex, error) {
	index, err := f.indexFor(channel)
	if err != nil {
		return domain.RepositoryIndex{}, err
	}
	if cache != nil {
		cache[repository.RepositoryIndexCacheKey(channel)] = index
	}
	return index, nil
}

func (f fakeRepositoryLoader) FindVersionCached(_ context.Context, settings domain.Settings, requestedName, wantedVersion, preferred string, _ repository.CacheOptions, _ map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	channels := settings.Channels
	if preferred != "" {
		channel, ok := repository.RepositoryChannel(settings, preferred)
		if !ok {
			return "", domain.Channel{}, "", domain.RepositoryVersion{}, errors.New("channel_not_found")
		}
		channels = []domain.Channel{channel}
	}
	for _, ch := range channels {
		index, err := f.indexFor(ch)
		if err != nil {
			continue
		}
		versions := index.Packages[gversion.NormalizePackageName(requestedName)]
		var entry domain.RepositoryVersion
		var candidate string
		var ok bool
		if strings.EqualFold(wantedVersion, "latest") {
			entry, candidate, ok = repository.LatestRepositoryVersion(versions)
		} else {
			entry, candidate, ok = repository.LookupRepositoryVersion(versions, wantedVersion)
		}
		if ok {
			return ch.Name, ch, candidate, entry, nil
		}
	}
	return "", domain.Channel{}, "", domain.RepositoryVersion{}, errors.New("version_not_found")
}

func (f fakeRepositoryLoader) SelectVersionCached(_ context.Context, settings domain.Settings, name, constraint, preferred string, _ repository.CacheOptions, _ map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	best := ""
	var bestEntry domain.RepositoryVersion
	var bestChannel domain.Channel
	for _, ch := range repository.OrderedChannels(settings, preferred) {
		index, err := f.indexFor(ch)
		if err != nil {
			continue
		}
		for ver, entry := range index.Packages[gversion.NormalizePackageName(name)] {
			if sat, satErr := gversion.Satisfies(ver, constraint); satErr != nil || !sat {
				continue
			}
			if best == "" {
				best, bestEntry, bestChannel = ver, entry, ch
				continue
			}
			if cmp, cmpErr := gversion.Compare(ver, best); cmpErr == nil && cmp > 0 {
				best, bestEntry, bestChannel = ver, entry, ch
			}
		}
	}
	if best == "" {
		return "", domain.Channel{}, "", domain.RepositoryVersion{}, errors.New("version_not_found")
	}
	return bestChannel.Name, bestChannel, best, bestEntry, nil
}

// swapRepositoryLoader installs a fake loader for the duration of the
// test. App tests never run parallel, so the package-level swap is safe
// here; production code never swaps.
func swapRepositoryLoader(t *testing.T, loader RepositoryLoader) {
	t.Helper()
	previous := repositoryLoader
	repositoryLoader = loader
	t.Cleanup(func() { repositoryLoader = previous })
}

func fakeLoaderTestSettings() domain.Settings {
	return domain.Settings{
		ProfileName: "default",
		Channels: []domain.Channel{
			{Name: "broken", URL: "https://example.invalid/broken"},
			{Name: "main", URL: "https://example.invalid/main"},
		},
	}
}

func fakeLoaderMainIndex() domain.RepositoryIndex {
	fooEntry := func(version, deps string) domain.RepositoryVersion {
		return domain.RepositoryVersion{
			Package:      "foo",
			Version:      version,
			SHA256:       strings.Repeat("a", 64),
			Size:         10,
			Architecture: "aarch64",
			Dependencies: deps,
			Description:  "Foo package\nsecond line",
		}
	}
	return domain.RepositoryIndex{
		Packages: map[string]map[string]domain.RepositoryVersion{
			"foo": {
				"1.0.0": fooEntry("1.0.0", "bar"),
				"1.2.0": fooEntry("1.2.0", "bar"),
			},
			"bar": {
				"2.0.0": {Package: "bar", Version: "2.0.0", SHA256: strings.Repeat("b", 64), Size: 5, Architecture: "aarch64", Description: "Bar package"},
			},
		},
	}
}

func fakeLoader() fakeRepositoryLoader {
	return fakeRepositoryLoader{
		indexes: map[string]domain.RepositoryIndex{"main": fakeLoaderMainIndex()},
		errs:    map[string]error{"broken": errors.New("channel unavailable")},
	}
}

func fakeLoaderInstalledDB() domain.Database {
	return domain.Database{
		Artifacts: map[string]domain.InstalledPackage{
			"dir-foo": {Name: "foo", Version: "1.2.0", Dir: "dir-foo"},
		},
		ProfileClosures: map[string]map[string]string{
			"default": {"foo": "dir-foo"},
		},
	}
}

func TestSearchRepositoryPackagesWithFakeLoader(t *testing.T) {
	swapRepositoryLoader(t, fakeLoader())
	settings := fakeLoaderTestSettings()

	// "broken" channel errors; search must tolerate it and still return
	// the latest "main" version, marked installed via the profile closure.
	results, err := SearchRepositoryPackagesWithOptions(context.Background(), settings, fakeLoaderInstalledDB(), "foo", false, repository.CacheOptions{})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %+v, want exactly the foo match", results)
	}
	got := results[0]
	if got.Channel != "main" || got.Name != "foo" || got.Version != "1.2.0" || !got.Installed {
		t.Fatalf("result = %+v, want main/foo/1.2.0 installed", got)
	}
	if got.Description != "Foo package" {
		t.Fatalf("description = %q, want first line only", got.Description)
	}

	// No match is an empty result, not an error.
	results, err = SearchRepositoryPackagesWithOptions(context.Background(), settings, fakeLoaderInstalledDB(), "nomatch", false, repository.CacheOptions{})
	if err != nil {
		t.Fatalf("search nomatch: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("nomatch results = %+v, want empty", results)
	}
}

func TestSearchRepositoryPackagesAllChannelsFailWithFakeLoader(t *testing.T) {
	swapRepositoryLoader(t, fakeRepositoryLoader{
		indexes: map[string]domain.RepositoryIndex{},
		errs: map[string]error{
			"broken": errors.New("down"),
			"main":   errors.New("also down"),
		},
	})
	_, err := SearchRepositoryPackagesWithOptions(context.Background(), fakeLoaderTestSettings(), domain.Database{}, "foo", false, repository.CacheOptions{})
	if err == nil {
		t.Fatal("search with every channel failing: expected error, got nil")
	}
}

func TestInspectRepositoryPackageWithFakeLoader(t *testing.T) {
	swapRepositoryLoader(t, fakeLoader())
	info, err := InspectRepositoryPackageWithOptions(context.Background(), fakeLoaderTestSettings(), fakeLoaderInstalledDB(), "main#foo#1.0.0", repository.CacheOptions{})
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if info.Channel != "main" || info.Name != "foo" || info.Version != "1.0.0" {
		t.Fatalf("info = %+v, want main/foo/1.0.0", info)
	}
	if len(info.AvailableVersions) != 2 || info.AvailableVersions[0] != "1.0.0" || info.AvailableVersions[1] != "1.2.0" {
		t.Fatalf("available = %v, want [1.0.0 1.2.0]", info.AvailableVersions)
	}
	if info.InstalledVersion != "1.2.0" {
		t.Fatalf("installed version = %q, want 1.2.0", info.InstalledVersion)
	}
}

// Dry-run ResolvePackage must plan foo (latest) plus its dependency bar
// (selected through the loader) without any download — the path that
// previously needed a signed repository fixture to reach from app tests.
func TestResolvePackageDryRunWithFakeLoader(t *testing.T) {
	swapRepositoryLoader(t, fakeLoader())
	plan := newPackagePlanWithOptions(ExecutionOptions{DryRun: true})
	err := ResolvePackage(platform.AppPaths{}, fakeLoaderTestSettings(), domain.Database{}, plan, "main", "foo", "latest", false)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	foo, ok := plan.Resolved["foo"]
	if !ok || foo.Version != "1.2.0" {
		t.Fatalf("resolved foo = %+v (present=%v), want concrete 1.2.0", foo, ok)
	}
	bar, ok := plan.Resolved["bar"]
	if !ok || bar.Version != "2.0.0" {
		t.Fatalf("resolved bar = %+v (present=%v), want concrete 2.0.0 via SelectVersionCached", bar, ok)
	}
	if len(plan.PendingDownloads) != 0 {
		t.Fatalf("dry-run queued downloads: %+v", plan.PendingDownloads)
	}
}
