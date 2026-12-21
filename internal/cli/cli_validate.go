package cli

import (
	"context"
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	versionpkg "github.com/oversonv/snowman/internal/version"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// validateCommandSyntax runs the pre-IO argument validation switch formerly
// inlined in runCLI. It returns -1 when validation passes, or the exit code
// to abort with.
func validateCommandSyntax(ctx context.Context, command string, args []string, arg string, options cliOptions) int {
	switch command {
	case "env install":
		for _, spec := range args {
			if _, _, _, err := versionpkg.ParseInstallSpec(spec); err != nil {
				return reportError(ctx, err)
			}
		}
	case "env update":
		if _, _, err := versionpkg.ParseUpdateSpec(arg); err != nil {
			return reportError(ctx, err)
		}
	case "env remove":
		for _, spec := range args {
			if _, _, err := versionpkg.ParseRemoveSpec(spec); err != nil {
				return reportError(ctx, err)
			}
		}
	case "env freeze", "env unfreeze", "env files", "env why", "env rdepends":
		if _, _, err := versionpkg.ParseFreezeSpec(arg); err != nil {
			return reportError(ctx, err)
		}
	case "env search":
		if len(args) == 0 && !options.installed {
			return reportError(ctx, appError("missing_args", "search query is required"))
		}
		for _, queryPart := range args {
			if strings.TrimSpace(queryPart) == "" {
				return reportError(ctx, appError("missing_args", "search query is required"))
			}
		}
	case "env owns":
		if strings.TrimSpace(arg) == "" {
			return reportError(ctx, appError("invalid_args", "command or path cannot be empty"))
		}
	case "env shellenv":
		if !app.ValidShellName(arg) {
			return reportError(ctx, appError("invalid_args", "shell must be bash, zsh, or fish"))
		}
	case "env info", "env show":
		if _, _, _, err := versionpkg.ParseInstallSpec(arg); err != nil {
			return reportError(ctx, err)
		}
	case "channel install":
		if options.channelFormat != "" && options.channelFormat != "apt" && options.channelFormat != "spkg" {
			return reportError(ctx, appError("invalid_args", "--format must be apt or spkg"))
		}
		if options.channelSuite != "" && !domain.ValidToken(options.channelSuite) {
			return reportError(ctx, appError("invalid_args", "invalid --suite value"))
		}
		if options.keyring != "" {
			keyring := os.ExpandEnv(options.keyring)
			if !filepath.IsAbs(keyring) && !strings.HasPrefix(keyring, "~/") {
				return reportError(ctx, appError("invalid_args", "--keyring must be an absolute path"))
			}
		}
		if options.channelName != "" {
			if len(args) > 1 {
				return reportError(ctx, appError("invalid_args", "--name can only be used with a single channel URL"))
			}
			if !settingsformat.ValidChannelName(options.channelName) {
				return reportError(ctx, appError("invalid_args", "invalid channel name"))
			}
		}
		derivedNames := map[string]bool{}
		for _, value := range args {
			value = strings.TrimSpace(value)
			if value == "" {
				return reportError(ctx, appError("invalid_args", "channel URL cannot be empty"))
			}
			parsedURL, parseErr := url.Parse(value)
			if parseErr != nil || parsedURL.Host == "" || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") || parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
				return reportError(ctx, appError("invalid_args", "channel URL must be a clean HTTP(S) URL"))
			}
			name := options.channelName
			if name == "" {
				name = config.DeriveChannelName(value)
			}
			if !settingsformat.ValidChannelName(name) || derivedNames[name] {
				return reportError(ctx, appError("invalid_args", "channel URL produces an invalid or duplicate channel name"))
			}
			derivedNames[name] = true
		}
	case "channel remove":
		for _, value := range args {
			if !settingsformat.ValidChannelName(value) {
				return reportError(ctx, appError("invalid_args", "invalid channel name"))
			}
		}
	case "channel fetch":
		if len(args) > 0 && strings.TrimSpace(arg) == "" {
			return reportError(ctx, appError("invalid_args", "invalid channel name"))
		}
		if arg != "" && !strings.EqualFold(arg, "all") && !settingsformat.ValidChannelName(arg) {
			return reportError(ctx, appError("invalid_args", "invalid channel name"))
		}
	case "profiles install", "profiles remove", "profiles update", "profiles use", "profiles switch", "profiles default", "profiles prune", "profiles generations", "profiles show", "profiles rollback", "profiles diff", "profiles clone", "profiles edit":
		if len(args) > 0 && strings.TrimSpace(arg) == "" {
			return reportError(ctx, appError("invalid_args", "profile name must contain only letters, numbers, underscores, and hyphens"))
		}
		if arg != "" {
			if _, err := profilefiles.Filename(arg); err != nil {
				return reportError(ctx, appError("invalid_args", "profile name must contain only letters, numbers, underscores, and hyphens"))
			}
		}
		if command == "profiles clone" && len(args) > 1 {
			if _, err := profilefiles.Filename(args[1]); err != nil {
				return reportError(ctx, appError("invalid_args", "profile name must contain only letters, numbers, underscores, and hyphens"))
			}
		}
		if (command == "profiles rollback" || command == "profiles show") && len(args) > 1 && !profilefiles.ValidID(args[1]) {
			return reportError(ctx, appError("invalid_args", "generation must be a number or generation ID"))
		}
		if command == "profiles diff" && len(args) > 1 {
			for _, selector := range args[1:] {
				if !profilefiles.ValidID(selector) {
					return reportError(ctx, appError("invalid_args", "generation must be a number or generation ID"))
				}
			}
		}
		if command == "profiles prune" && len(args) > 1 {
			keep, parseErr := strconv.Atoi(args[1])
			if parseErr != nil || keep < 1 {
				return reportError(ctx, appError("invalid_args", "generation retention count must be at least one"))
			}
		}
	}
	return -1
}
