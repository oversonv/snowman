package snowman

import (
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/repository/apt"
)

// Type aliases kept in one place so the root package reads against a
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

	AppPaths         = platform.AppPaths
	applicationError = apperrors.AppError
	aptRelease       = apt.Release
)
