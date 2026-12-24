// Package errors provides the typed application-error registry.
//
// Convention (QUAL-11): errors that cross a package boundary or reach
// the user are coded — built with New/Wrap using a code declared below
// (stable contract; do not rename codes) so the CLI renderer can map
// them to a stable message, a usage hint, and an exit code. Bare
// fmt.Errorf errors are for parser/leaf internals only; when one
// escapes, the renderer preserves its message as internal_error detail
// (ARCH-08) rather than discarding it. Wrap (never New with
// err.Error()) at boundaries that have an underlying cause, so
// errors.Is/As chains survive. Discarding an error with `_ =` is
// reserved for cleanup in defers (Close/Remove/RemoveAll/flock unlock)
// where no recovery is possible and the operation has already succeeded
// or failed on its own terms; durability-bearing writes must return
// or explicitly surface their errors.
package errors

import (
	stderrors "errors"
	"fmt"
)

// AppError represents a structured application error with a stable error code,
// optional detail message, and optional wrapped cause.
type AppError struct {
	Code   string
	Detail string
	Cause  error
}

// Stable error codes emitted via New/Wrap (and the cli appError helper).
// Every code used by production call sites must be declared here
// and present in errorMessages below; errorMessages is keyed by these
// constants so the registry cannot drift from the message map. Codes are
// part of the user-visible and programmatic contract: do not rename them.
const (
	CodeMissingArgs                = "missing_args"
	CodeTooManyArgs                = "too_many_args"
	CodeUnknownFlag                = "unknown_flag"
	CodeUnknownCommand             = "unknown_command"
	CodeUnknownSubcommand          = "unknown_subcommand"
	CodeInvalidArgs                = "invalid_args"
	CodeUnsupportedOutput          = "unsupported_output"
	CodeUnsupportedOption          = "unsupported_option"
	CodeInvalidEnvInstallFormat    = "invalid_env_install_format"
	CodeInvalidEnvUpdateFormat     = "invalid_env_update_format"
	CodeInvalidEnvRemoveFormat     = "invalid_env_remove_format"
	CodeInvalidPackageSpec         = "invalid_package_spec"
	CodeInvalidPackageName         = "invalid_package_name"
	CodeInvalidVersion             = "invalid_version"
	CodeChannelNotFound            = "channel_not_found"
	CodeChannelAlreadyExists       = "channel_already_exists"
	CodeProfileNotFound            = "profile_not_found"
	CodeGenerationNotFound         = "generation_not_found"
	CodeProfileExists              = "profile_exists"
	CodePackageNotInstalled        = "package_not_installed"
	CodePackageNotFound            = "package_not_found"
	CodePackageNotFrozen           = "package_not_frozen"
	CodeVersionNotFound            = "version_not_found"
	CodeTimeout                    = "timeout"
	CodeNetworkError               = "network_error"
	CodeRedirectRejected           = "redirect_rejected"
	CodeRequestError               = "request_error"
	CodeNotFound                   = "not_found"
	CodeHTTPError                  = "http_error"
	CodeInvalidJSON                = "invalid_json"
	CodeIOError                    = "io_error"
	CodeInvalidConfig              = "invalid_config"
	CodeInvalidDatabase            = "invalid_database"
	CodeInvalidRepository          = "invalid_repository"
	CodeRepositorySignature        = "repository_signature"
	CodeUnsupportedArchitecture    = "unsupported_architecture"
	CodeUnsupportedPlatform        = "unsupported_platform"
	CodeInvalidPackage             = "invalid_package"
	CodeChecksumMismatch           = "checksum_mismatch"
	CodeBinaryConflict             = "binary_conflict"
	CodePackageFrozen              = "package_frozen"
	CodeDowngradeRequiresSetUpdate = "downgrade_requires_set_update"
	CodeDependencyNotFound         = "dependency_not_found"
	CodeDependencyConflict         = "dependency_conflict"
	CodeDependencyCycle            = "dependency_cycle"
	CodePackageRequired            = "package_required"
	CodeStoreCorrupt               = "store_corrupt"
	CodeTransactionFailed          = "transaction_failed"
	CodeOperationCancelled         = "operation_cancelled"
	CodeInternalError              = "internal_error" // Fallback for uncoded errors in the CLI renderer.
)

var errorMessages = map[string]string{
	CodeMissingArgs:                "Missing required CLI arguments.",
	CodeTooManyArgs:                "Too many CLI arguments.",
	CodeUnknownFlag:                "Unknown flag.",
	CodeUnknownCommand:             "Unknown command.",
	CodeUnknownSubcommand:          "Unknown subcommand.",
	CodeInvalidArgs:                "Invalid CLI argument.",
	CodeUnsupportedOutput:          "Requested output format is not supported for this command.",
	CodeUnsupportedOption:          "Requested option is not supported for this command.",
	CodeInvalidEnvInstallFormat:    "Package must be specified as [<repo>#]<package>#<version>.",
	CodeInvalidEnvUpdateFormat:     "Updates must be specified as [<repo>#]<package|all>#latest.",
	CodeInvalidEnvRemoveFormat:     "Package must be specified as [<repo>#]<package>#<version|latest>.",
	CodeInvalidPackageSpec:         "Package must be specified as [<repo>#]<package>#<concrete-version>.",
	CodeInvalidPackageName:         "Invalid package name.",
	CodeInvalidVersion:             "Version does not conform to the supported SPKG package-version syntax.",
	CodeChannelNotFound:            "Channel was not found in channels.json.",
	CodeChannelAlreadyExists:       "Channel with this name already exists.",
	CodeProfileNotFound:            "Profile was not found.",
	CodeGenerationNotFound:         "Profile generation was not found.",
	CodeProfileExists:              "A profile with this name already exists.",
	CodePackageNotInstalled:        "Matching package in store was not found.",
	CodePackageNotFound:            "Package was not found in repository.",
	CodePackageNotFrozen:           "Package is not frozen.",
	CodeVersionNotFound:            "Requested version was not found in repository.",
	CodeTimeout:                    "The request timed out.",
	CodeNetworkError:               "Could not reach GitHub.",
	CodeRedirectRejected:           "The update was stopped for safety.",
	CodeRequestError:               "Network error occurred while connecting to repository.",
	CodeNotFound:                   "The requested resource was not found.",
	CodeHTTPError:                  "The server returned an error.",
	CodeInvalidJSON:                "Failed to parse JSON response.",
	CodeIOError:                    "Failed to read or write files or directories.",
	CodeInvalidConfig:              "Snowman configuration or profile is invalid.",
	CodeInvalidDatabase:            "Installed package database is invalid or unsupported.",
	CodeInvalidRepository:          "Repository index is invalid.",
	CodeRepositorySignature:        "Repository signature verification failed.",
	CodeUnsupportedArchitecture:    "Repository does not support the target architecture.",
	CodeUnsupportedPlatform:        "No Snowman build for this system.",
	CodeInvalidPackage:             "Package archive is invalid.",
	CodeChecksumMismatch:           "The downloaded file failed its integrity check.",
	CodeBinaryConflict:             "A binary with this name is already owned by another file or package.",
	CodePackageFrozen:              "Package is frozen and cannot change versions.",
	CodeDowngradeRequiresSetUpdate: "Downgrade is only allowed through 'profiles update'.",
	CodeDependencyNotFound:         "A required dependency was not found.",
	CodeDependencyConflict:         "Installed packages have conflicting dependency requirements.",
	CodeDependencyCycle:            "A circular dependency was detected.",
	CodePackageRequired:            "Package is required by another installed package.",
	CodeStoreCorrupt:               "Installed package data failed an integrity check.",
	CodeTransactionFailed:          "Package operation failed and its transaction was rolled back.",
	CodeOperationCancelled:         "Operation cancelled.",
	CodeInternalError:              "An unexpected internal error occurred.",
}

var usageErrorCodes = map[string]bool{
	CodeMissingArgs:             true,
	CodeInvalidArgs:             true,
	CodeTooManyArgs:             true,
	CodeUnknownFlag:             true,
	CodeUnknownCommand:          true,
	CodeUnknownSubcommand:       true,
	CodeGenerationNotFound:      true,
	CodeUnsupportedOutput:       true,
	CodeUnsupportedOption:       true,
	CodeInvalidEnvInstallFormat: true,
	CodeInvalidEnvUpdateFormat:  true,
	CodeInvalidEnvRemoveFormat:  true,
	CodeInvalidPackageSpec:      true,
	CodeInvalidPackageName:      true,
	CodeInvalidVersion:          true,
}

// New constructs an AppError with the given code and detail.
func New(code, detail string) error {
	return &AppError{Code: code, Detail: detail}
}

// Wrap adds an operation boundary while retaining the underlying cause.
func Wrap(code, operation string, cause error) error {
	if cause == nil {
		return nil
	}
	return &AppError{Code: code, Detail: operation, Cause: cause}
}

// IsUsageCode reports whether code represents a CLI usage error.
func IsUsageCode(code string) bool {
	return usageErrorCodes[code]
}

// IsKnownCode reports whether code is declared in the code registry
// (i.e. has a user-facing message in errorMessages).
func IsKnownCode(code string) bool {
	_, ok := errorMessages[code]
	return ok
}

// As extracts an *AppError from err if present.
func As(err error) (*AppError, bool) {
	var appErr *AppError
	if stderrors.As(err, &appErr) {
		return appErr, true
	}
	return nil, false
}

func (e *AppError) Unwrap() error { return e.Cause }

func (e *AppError) Error() string {
	message, ok := errorMessages[e.Code]
	if !ok {
		message = "Unknown error occurred."
	}
	if e.Detail != "" {
		return fmt.Sprintf("%s (%s)", message, e.Detail)
	}
	return message
}

// UserMessage returns a user-facing error message for CLI output.
func (e *AppError) UserMessage() string {
	message, ok := errorMessages[e.Code]
	if !ok {
		message = errorMessages[CodeInternalError]
	}
	if e.Detail != "" {
		return fmt.Sprintf("%s (%s)", message, e.Detail)
	}
	return message
}

// Headline returns the registry headline without appending Detail.
func (e *AppError) Headline() string {
	message, ok := errorMessages[e.Code]
	if !ok {
		return errorMessages[CodeInternalError]
	}
	return message
}
