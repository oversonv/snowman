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

var errorMessages = map[string]string{
	"missing_args":                  "Missing required CLI arguments.",
	"too_many_args":                 "Too many CLI arguments.",
	"unknown_flag":                  "Unknown flag.",
	"unknown_command":               "Unknown command.",
	"unknown_subcommand":            "Unknown subcommand.",
	"invalid_args":                  "Invalid CLI argument.",
	"unsupported_output":            "Requested output format is not supported for this command.",
	"unsupported_option":            "Requested option is not supported for this command.",
	"invalid_env_install_format":    "Package must be specified as <repo>#<package>#<version>.",
	"invalid_env_update_format":     "Updates must be specified as <repo>#<package|all>#latest.",
	"invalid_env_remove_format":     "Package must be specified as <package>#<version|latest>.",
	"invalid_package_spec":          "Package must be specified as <package>#<version>.",
	"invalid_package_name":          "Invalid package name.",
	"invalid_version":               "Version does not conform to Debian or PEP 440 syntax.",
	"channel_not_found":             "Channel was not found in channels.json.",
	"channel_already_exists":        "Channel with this name already exists.",
	"profile_not_found":             "Profile was not found.",
	"profile_exists":                "A profile with this name already exists.",
	"package_not_installed":         "Matching package in store was not found.",
	"package_not_found":             "Package was not found in repository.",
	"package_not_frozen":            "Package is not frozen.",
	"version_not_found":             "Requested version was not found in repository.",
	"timeout":                       "The site has timed out.",
	"request_error":                 "Network error occurred while connecting to repository.",
	"not_found":                     "Requested resource was not found in repository.",
	"http_error":                    "HTTP error occurred while fetching repository data.",
	"invalid_json":                  "Failed to parse JSON response.",
	"io_error":                      "Failed to read or write files or directories.",
	"invalid_config":                "Snowman configuration or profile is invalid.",
	"invalid_database":              "Installed package database is invalid or unsupported.",
	"invalid_repository":            "Repository index is invalid.",
	"repository_signature":          "Repository signature verification failed.",
	"unsupported_architecture":      "Repository does not support the target architecture.",
	"invalid_package":               "Package archive is invalid.",
	"checksum_mismatch":             "Package integrity verification failed.",
	"binary_conflict":               "A binary with this name is already owned by another file or package.",
	"package_frozen":                "Package is frozen and cannot change versions.",
	"downgrade_requires_set_update": "Downgrade is only allowed through 'profiles update'.",
	"dependency_not_found":          "A required dependency was not found.",
	"dependency_conflict":           "Installed packages have conflicting dependency requirements.",
	"dependency_cycle":              "A circular dependency was detected.",
	"package_required":              "Package is required by another installed package.",
	"store_corrupt":                 "Installed package data failed an integrity check.",
	"transaction_failed":            "Package operation failed and its transaction was rolled back.",
	"operation_cancelled":           "Operation cancelled.",
	"internal_error":                "An unexpected internal error occurred.",
}

var usageErrorCodes = map[string]bool{
	"missing_args":               true,
	"invalid_args":               true,
	"too_many_args":              true,
	"unknown_flag":               true,
	"unknown_command":            true,
	"unknown_subcommand":         true,
	"unsupported_output":         true,
	"unsupported_option":         true,
	"invalid_env_install_format": true,
	"invalid_env_update_format":  true,
	"invalid_env_remove_format":  true,
	"invalid_package_spec":       true,
	"invalid_package_name":       true,
	"invalid_version":            true,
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
		message = errorMessages["internal_error"]
	}
	if e.Detail != "" {
		return fmt.Sprintf("%s (%s)", message, e.Detail)
	}
	return message
}
