package cli

import (
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
)

// Type aliases kept in one place so the CLI package reads against a
// single vocabulary while implementations live in internal/* packages.
type (
	Channel                = domain.Channel
	ChannelStatus          = domain.ChannelStatus
	Database               = domain.Database
	InstalledPackage       = domain.InstalledPackage
	PackageArtifact        = domain.PackageArtifact
	PackageFilesReport     = domain.PackageFilesReport
	PackageInfo            = domain.PackageInfo
	PackageManifest        = domain.PackageManifest
	PackageOwnerMatch      = domain.PackageOwnerMatch
	PackageTransactionItem = domain.PackageTransactionItem
	PackageWhyReport       = domain.PackageWhyReport
	ProfileGeneration      = domain.ProfileGeneration
	RepositoryIndex        = domain.RepositoryIndex
	RepositoryVersion      = domain.RepositoryVersion
	SearchResult           = domain.SearchResult
	Settings               = domain.Settings

	AppPaths = platform.AppPaths
)
