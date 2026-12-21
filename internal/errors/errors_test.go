package errors

import (
	stderrors "errors"
	"fmt"
	"strings"
	"testing"
)

// Code literals below are the stable wire/user contract consumed by
// cli.reportError (usage codes exit 2 with a hint, other codes exit 1) and
// by callers matching on AppError.Code. Renaming a code is a breaking change.

func TestNewErrorMessage(t *testing.T) {
	tests := []struct {
		name   string
		code   string
		detail string
		want   string
	}{
		{name: "known without detail", code: "missing_args", want: "Missing required CLI arguments."},
		{name: "known with detail", code: "missing_args", detail: "command or file path is required", want: "Missing required CLI arguments. (command or file path is required)"},
		{name: "unknown without detail", code: "no_such_code", want: "Unknown error occurred."},
		{name: "unknown with detail", code: "no_such_code", detail: "mystery", want: "Unknown error occurred. (mystery)"},
		{name: "empty code", code: "", want: "Unknown error occurred."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := New(tc.code, tc.detail)
			if err == nil {
				t.Fatal("New returned nil")
			}
			appErr, ok := As(err)
			if !ok || appErr.Code != tc.code || appErr.Detail != tc.detail || appErr.Cause != nil {
				t.Fatalf("New(%q,%q) = %#v, ok=%v", tc.code, tc.detail, appErr, ok)
			}
			if got := err.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUserMessageFallback(t *testing.T) {
	// Error() and UserMessage() deliberately differ for unknown codes:
	// Error() says "Unknown error occurred.", UserMessage() (the CLI
	// headline) falls back to the internal_error text.
	tests := []struct {
		name string
		code string
		want string
	}{
		{name: "known", code: "package_not_found", want: "Package was not found in repository."},
		{name: "unknown falls back to internal", code: "no_such_code", want: "An unexpected internal error occurred."},
		{name: "empty falls back to internal", code: "", want: "An unexpected internal error occurred."},
		{name: "internal itself", code: "internal_error", want: "An unexpected internal error occurred."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			appErr := &AppError{Code: tc.code}
			if got := appErr.UserMessage(); got != tc.want {
				t.Fatalf("UserMessage() = %q, want %q", got, tc.want)
			}
		})
	}
	// Detail is appended identically by both renderings (known code).
	appErr := &AppError{Code: "channel_not_found", Detail: "main"}
	want := "Channel was not found in channels.json. (main)"
	if appErr.UserMessage() != want || appErr.Error() != want {
		t.Fatalf("detail rendering: UserMessage=%q Error=%q, want %q", appErr.UserMessage(), appErr.Error(), want)
	}
	// Unknown code with detail: fallbacks differ, detail still appended.
	appErr = &AppError{Code: "no_such_code", Detail: "mystery"}
	if got := appErr.UserMessage(); got != "An unexpected internal error occurred. (mystery)" {
		t.Fatalf("UserMessage() = %q", got)
	}
	if got := appErr.Error(); got != "Unknown error occurred. (mystery)" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestWrap(t *testing.T) {
	t.Run("nil cause returns nil", func(t *testing.T) {
		if err := Wrap("io_error", "read file", nil); err != nil {
			t.Fatalf("Wrap with nil cause = %v, want nil", err)
		}
	})
	cause := stderrors.New("disk exploded")
	err := Wrap("io_error", "read channels.json", cause)
	appErr, ok := As(err)
	if !ok || appErr.Code != "io_error" || appErr.Detail != "read channels.json" {
		t.Fatalf("Wrap = %#v, ok=%v", appErr, ok)
	}
	if appErr.Unwrap() != cause {
		t.Fatalf("Unwrap() = %v, want the cause", appErr.Unwrap())
	}
	if !stderrors.Is(err, cause) {
		t.Fatal("errors.Is(Wrap(...), cause) = false; cause chain broken")
	}
	if got, want := err.Error(), "Failed to read or write files or directories. (read channels.json)"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	// Double wrapping keeps the outermost AppError visible to As.
	outer := Wrap("invalid_config", "load settings", err)
	got, ok := As(outer)
	if !ok || got.Code != "invalid_config" {
		t.Fatalf("As(double wrap) = %#v, ok=%v", got, ok)
	}
	if !stderrors.Is(outer, cause) {
		t.Fatal("errors.Is through double wrap = false")
	}
}

func TestAs(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		if got, ok := As(nil); ok || got != nil {
			t.Fatalf("As(nil) = %v,%v", got, ok)
		}
	})
	t.Run("plain error", func(t *testing.T) {
		if got, ok := As(stderrors.New("plain")); ok || got != nil {
			t.Fatalf("As(plain) = %v,%v", got, ok)
		}
	})
	t.Run("direct", func(t *testing.T) {
		want := &AppError{Code: "timeout"}
		got, ok := As(want)
		if !ok || got != want {
			t.Fatalf("As(direct) = %v,%v", got, ok)
		}
	})
	t.Run("through fmt wrap", func(t *testing.T) {
		wantErr := New("checksum_mismatch", "demo#1.0")
		got, ok := As(fmt.Errorf("install demo: %w", wantErr))
		if !ok || got.Code != "checksum_mismatch" || got.Detail != "demo#1.0" {
			t.Fatalf("As(fmt wrap) = %#v,%v", got, ok)
		}
	})
	t.Run("stdlib As interoperates", func(t *testing.T) {
		var appErr *AppError
		if !stderrors.As(New("binary_conflict", "demo"), &appErr) || appErr.Code != "binary_conflict" {
			t.Fatalf("stdlib As = %#v", appErr)
		}
	})
}

func TestUnwrapNilCause(t *testing.T) {
	appErr := &AppError{Code: "invalid_config"}
	if appErr.Unwrap() != nil {
		t.Fatalf("Unwrap() = %v, want nil", appErr.Unwrap())
	}
	if stderrors.Is(appErr, stderrors.New("other")) {
		t.Fatal("errors.Is matched an unrelated error")
	}
}

// TestIsUsageCodeExhaustive pins the exact usage-code set: cli.reportError
// maps these to exit code 2 (plus a hint) and everything else to 1.
func TestIsUsageCodeExhaustive(t *testing.T) {
	wantUsage := []string{
		"missing_args", "invalid_args", "too_many_args", "unknown_flag",
		"unknown_command", "unknown_subcommand", "unsupported_output",
		"unsupported_option", "invalid_env_install_format",
		"invalid_env_update_format", "invalid_env_remove_format",
		"invalid_package_spec", "invalid_package_name", "invalid_version",
		"generation_not_found",
	}
	if len(usageErrorCodes) != len(wantUsage) {
		t.Fatalf("usage set size = %d (%v), want %d codes", len(usageErrorCodes), usageErrorCodes, len(wantUsage))
	}
	for _, code := range wantUsage {
		if !IsUsageCode(code) {
			t.Fatalf("IsUsageCode(%q) = false, want true", code)
		}
		if !usageErrorCodes[code] {
			t.Fatalf("usageErrorCodes[%q] missing/false", code)
		}
	}
	// Representative non-usage codes plus unknown/empty must not be usage.
	for _, code := range []string{
		"channel_not_found", "channel_already_exists", "profile_not_found",
		"profile_exists", "package_not_installed", "package_not_found",
		"package_frozen", "checksum_mismatch", "io_error", "invalid_config",
		"internal_error", "dependency_cycle", "no_such_code", "",
	} {
		if IsUsageCode(code) {
			t.Fatalf("IsUsageCode(%q) = true, want false", code)
		}
	}
	// A usage code is case-sensitive: near-miss spellings are not usage.
	for _, code := range []string{"Missing_Args", " missing_args", "missing_args ", "missing-args"} {
		if IsUsageCode(code) {
			t.Fatalf("IsUsageCode(%q) = true, want false (exact match only)", code)
		}
	}
}

func TestIsKnownCode(t *testing.T) {
	// Added with the ARCH-08 registry (HEAD 88d5a9e): IsKnownCode is the
	// public form of "has an entry in errorMessages".
	for _, code := range []string{"missing_args", "io_error", "internal_error", "unsupported_platform"} {
		if !IsKnownCode(code) {
			t.Fatalf("IsKnownCode(%q) = false, want true", code)
		}
	}
	for _, code := range []string{"", "no_such_code", "Missing_Args", "internal-error"} {
		if IsKnownCode(code) {
			t.Fatalf("IsKnownCode(%q) = true, want false", code)
		}
	}
	for code := range errorMessages {
		if !IsKnownCode(code) {
			t.Fatalf("IsKnownCode(%q) = false for a registered code", code)
		}
	}
}

// TestRegistryInvariants guards the code->message catalogue as a whole:
// every usage code needs a message, every message is a non-empty sentence,
// and messages are unique (a copy-pasted message would mislead users).
func TestRegistryInvariants(t *testing.T) {
	if len(errorMessages) == 0 {
		t.Fatal("errorMessages is empty")
	}
	seen := map[string]string{}
	for code, message := range errorMessages {
		if strings.TrimSpace(message) == "" {
			t.Fatalf("errorMessages[%q] is empty", code)
		}
		if !strings.HasSuffix(message, ".") {
			t.Fatalf("errorMessages[%q] = %q, want sentence ending in '.'", code, message)
		}
		if other, dup := seen[message]; dup {
			t.Fatalf("duplicate message for %q and %q: %q", other, code, message)
		}
		seen[message] = code
		if IsUsageCode(code) {
			// Usage codes must render their own message, not the fallback.
			if got := (&AppError{Code: code}).UserMessage(); got != message {
				t.Fatalf("UserMessage for usage code %q = %q, want %q", code, got, message)
			}
		}
	}
	for code := range usageErrorCodes {
		if _, ok := errorMessages[code]; !ok {
			t.Fatalf("usage code %q has no entry in errorMessages", code)
		}
	}
	if _, ok := errorMessages["internal_error"]; !ok {
		t.Fatal("UserMessage fallback code internal_error missing from errorMessages")
	}
}

// TestNewCodesRegistered (A1): the two errorux codes exist and are not
// usage codes (exit 1 path).
func TestNewCodesRegistered(t *testing.T) {
	for _, code := range []string{"network_error", "redirect_rejected"} {
		if !IsKnownCode(code) {
			t.Fatalf("IsKnownCode(%q) = false, want true", code)
		}
		if IsUsageCode(code) {
			t.Fatalf("IsUsageCode(%q) = true, want false", code)
		}
	}
}

// TestHeadlineMessages (A2/A3): exact headlines for new/reworded codes and
// byte-identical headlines for unchanged codes.
func TestHeadlineMessages(t *testing.T) {
	cases := map[string]string{
		"network_error":        "Could not reach GitHub.",
		"redirect_rejected":    "The update was stopped for safety.",
		"timeout":              "The request timed out.",
		"not_found":            "The requested resource was not found.",
		"http_error":           "The server returned an error.",
		"checksum_mismatch":    "The downloaded file failed its integrity check.",
		"unsupported_platform": "No Snowman build for this system.",
		"invalid_json":         "Failed to parse JSON response.",
		"io_error":             "Failed to read or write files or directories.",
		"request_error":        "Network error occurred while connecting to repository.",
	}
	for code, want := range cases {
		if got := (&AppError{Code: code}).UserMessage(); got != want {
			t.Fatalf("headline for %q = %q, want %q", code, got, want)
		}
	}
}
