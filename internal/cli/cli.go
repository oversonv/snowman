package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/console"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/repository/apt"
)

var topLevelEnvShortcuts = map[string]string{}

type cliOptions struct {
	handled          bool
	positional       []string
	profile          string
	debug            bool
	dryRun           bool
	yes              bool
	refresh          bool
	checkOnly        bool
	installed        bool
	jsonOutput       bool
	keyring          string
	channelName      string
	channelFormat    string
	channelSuite     string
	gc               bool
	noDeps           bool
	reinstall        bool
	force            bool
	quiet            bool
	noColor          bool
	helpRequested    bool
	versionRequested bool
}

func parseArguments(argv []string) (cliOptions, error) {
	options := cliOptions{positional: []string{}}
	seen := map[string]bool{}
	ended := false
	mark := func(name string) error {
		if seen[name] {
			return appError("invalid_args", name+" was specified more than once")
		}
		seen[name] = true
		return nil
	}
	value := func(flag, inline string, hasInline bool, index *int) (string, error) {
		if hasInline {
			if strings.TrimSpace(inline) == "" {
				return "", appError("missing_args", flag+" requires a value")
			}
			return inline, nil
		}
		if *index+1 >= len(argv) || strings.TrimSpace(argv[*index+1]) == "" || strings.HasPrefix(argv[*index+1], "-") {
			return "", appError("missing_args", flag+" requires a value")
		}
		*index++
		return argv[*index], nil
	}
	for i := 0; i < len(argv); i++ {
		token := argv[i]
		if ended || token == "-" || !strings.HasPrefix(token, "-") {
			options.positional = append(options.positional, token)
			continue
		}
		if token == "--" {
			ended = true
			continue
		}

		name, inline, hasInline := token, "", false
		if strings.HasPrefix(token, "--") {
			if left, right, ok := strings.Cut(token, "="); ok {
				name, inline, hasInline = left, right, true
			}
		}
		switch name {
		case "--keyring":
			if err := mark(name); err != nil {
				return options, err
			}
			v, err := value(name, inline, hasInline, &i)
			if err != nil {
				return options, err
			}
			options.keyring = v
		case "--name":
			if err := mark(name); err != nil {
				return options, err
			}
			v, err := value(name, inline, hasInline, &i)
			if err != nil {
				return options, err
			}
			options.channelName = v
		case "--format":
			if err := mark(name); err != nil {
				return options, err
			}
			v, err := value(name, inline, hasInline, &i)
			if err != nil {
				return options, err
			}
			options.channelFormat = v
		case "--suite":
			if err := mark(name); err != nil {
				return options, err
			}
			v, err := value(name, inline, hasInline, &i)
			if err != nil {
				return options, err
			}
			options.channelSuite = v
		case "--profile":
			if err := mark(name); err != nil {
				return options, err
			}
			v, err := value(name, inline, hasInline, &i)
			if err != nil {
				return options, err
			}
			options.profile = v
		case "-h", "--help":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark("--help"); err != nil {
				return options, err
			}
			options.helpRequested = true
		case "--version":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.versionRequested = true
		case "--debug":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.debug = true
		case "-n", "--dry-run":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark("--dry-run"); err != nil {
				return options, err
			}
			options.dryRun = true
		case "-y", "--yes":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark("--yes"); err != nil {
				return options, err
			}
			options.yes = true
		case "--check":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.checkOnly = true
		case "--refresh":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.refresh = true
		case "--installed":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.installed = true
		case "--gc":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.gc = true
		case "--json":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.jsonOutput = true
		case "--no-deps":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.noDeps = true
		case "--reinstall":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.reinstall = true
		case "--force":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.force = true
		case "-q", "--quiet":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark("--quiet"); err != nil {
				return options, err
			}
			options.quiet = true
		case "--no-color":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.noColor = true
		default:
			// A token beginning with '-' is always an option/flag candidate.
			// Report one consistent, explicit error for both short and long forms.
			return options, appError("unknown_flag", token)
		}
	}
	return options, nil
}

// rejectCheckOnMetaPath implements spec 02 §B.2 for the early-return
// meta paths (--help, --version, help, version, completion) and the
// bare no-command path, which all run before the per-command gate
// (definition.Check in the gating block below). It reuses that gate's
// code and phrasing so --check is rejected identically on every path
// except system self-update.
func rejectCheckOnMetaPath(ctx context.Context, options cliOptions) (int, bool) {
	if !options.checkOnly {
		return 0, false
	}
	return reportError(ctx, appError("unsupported_option", "--check is unavailable for this operation")), true
}

func runCLI(ctx context.Context, argv []string) (exitCode int) {
	// Flags lane F3: publish --quiet/--no-color to the render layer
	// before any output (including parse-error reporting). The raw
	// scan covers the parse-error path; the parsed values below are
	// authoritative on the success path.
	outputQuiet = false
	outputNoColor = false
	console.SetNoColor(false)
	for _, token := range argv {
		if token == "--no-color" {
			outputNoColor = true
			console.SetNoColor(true)
		}
	}
	options, err := parseArguments(argv)
	outputQuiet = options.quiet
	outputNoColor = options.noColor
	console.SetNoColor(options.noColor)
	if err != nil {
		return reportError(ctx, err)
	}
	if options.helpRequested && options.versionRequested {
		return reportError(ctx, appError("invalid_args", "--help and --version cannot be combined"))
	}
	if options.helpRequested {
		if code, handled := rejectCheckOnMetaPath(ctx, options); handled {
			return code
		}
		if options.jsonOutput || options.dryRun || options.yes || options.refresh || options.installed || options.gc || options.profile != "" || options.keyring != "" || options.channelName != "" || options.channelFormat != "" || options.channelSuite != "" || options.noDeps || options.reinstall || options.force || options.quiet || options.noColor || options.debug {
			return reportError(ctx, appError("invalid_args", "--help cannot be combined with operation flags"))
		}
		if len(options.positional) > 2 {
			return reportError(ctx, appError("too_many_args", strings.Join(options.positional[1:], " ")))
		}
		if len(options.positional) >= 1 {
			if len(options.positional) == 1 && options.positional[0] == "all" {
				fmt.Fprintln(os.Stdout, formatUsageFull(false))
				return 0
			}
			// Per-command help (spec 02 §D): "env install --help" and
			// shortcut forms ("install --help") render the command's own
			// help; known groups render their group usage.
			if definition, ok := resolveHelpCommand(options.positional); ok {
				fmt.Fprintln(os.Stdout, formatCommandHelp(definition, terminalColorsEnabled(os.Stdout)))
				return 0
			}
			if len(options.positional) > 1 {
				return reportError(ctx, appError("too_many_args", strings.Join(options.positional[1:], " ")))
			}
			if !isKnownCLIGroup(options.positional[0]) {
				return reportError(ctx, appError("unknown_command", options.positional[0]))
			}
			fmt.Fprintln(os.Stdout, formatGroupUsage(options.positional[0], terminalColorsEnabled(os.Stdout)))
		} else {
			renderUsage(os.Stdout)
		}
		return 0
	}
	if options.versionRequested {
		if code, handled := rejectCheckOnMetaPath(ctx, options); handled {
			return code
		}
		if len(options.positional) > 0 || options.dryRun || options.yes || options.refresh || options.installed || options.gc || options.profile != "" || options.keyring != "" || options.channelName != "" || options.channelFormat != "" || options.channelSuite != "" || options.noDeps || options.reinstall || options.force || options.quiet || options.noColor || options.debug {
			return reportError(ctx, appError("invalid_args", "--version cannot be combined with command or operation flags"))
		}
		if options.jsonOutput {
			metadata, metaErr := loadMetadata()
			if metaErr == nil {
				metaErr = renderJSONOutput(metadata)
			}
			if metaErr != nil {
				return reportError(ctx, appError("io_error", metaErr.Error()))
			}
		} else if verErr := renderLegacyVersion(os.Stdout); verErr != nil {
			return reportError(ctx, appError("io_error", verErr.Error()))
		}
		return 0
	}
	positional, profile := options.positional, options.profile
	if len(positional) == 0 {
		// Bare invocation (e.g. snowman --check): reject rather than
		// silently printing usage, for consistency with B.2.
		if code, handled := rejectCheckOnMetaPath(ctx, options); handled {
			return code
		}
		renderUsage(os.Stderr)
		return 2
	}
	if len(positional) >= 1 && positional[0] == "help" {
		if code, handled := rejectCheckOnMetaPath(ctx, options); handled {
			return code
		}
		if options.jsonOutput || options.dryRun || options.yes || options.refresh || options.installed || options.gc || options.profile != "" || options.keyring != "" || options.channelName != "" || options.channelFormat != "" || options.channelSuite != "" || options.noDeps || options.reinstall || options.force || options.quiet || options.noColor || options.debug {
			return reportError(ctx, appError("invalid_args", "help cannot be combined with operation flags"))
		}
		if len(positional) > 3 {
			return reportError(ctx, appError("too_many_args", strings.Join(positional[3:], " ")))
		}
		if len(positional) == 1 {
			renderUsage(os.Stdout)
		} else if len(positional) == 2 && positional[1] == "all" {
			fmt.Fprintln(os.Stdout, formatUsageFull(false))
		} else if definition, ok := resolveHelpCommand(positional[1:]); ok {
			// Per-command help (spec 02 §D): "help env install" and
			// shortcut words ("help install") render the command help.
			fmt.Fprintln(os.Stdout, formatCommandHelp(definition, terminalColorsEnabled(os.Stdout)))
		} else if len(positional) == 2 && isKnownCLIGroup(positional[1]) {
			fmt.Fprintln(os.Stdout, formatGroupUsage(positional[1], terminalColorsEnabled(os.Stdout)))
		} else if len(positional) == 2 {
			return reportError(ctx, appError("unknown_command", positional[1]))
		} else {
			if isKnownCLIGroup(positional[1]) {
				return reportError(ctx, appError("unknown_subcommand", positional[1]+": "+positional[2]))
			}
			return reportError(ctx, appError("unknown_command", positional[1]))
		}
		return 0
	}
	if len(positional) >= 1 && positional[0] == "completion" {
		if code, handled := rejectCheckOnMetaPath(ctx, options); handled {
			return code
		}
		if options.jsonOutput || options.dryRun || options.yes || options.refresh || options.installed || options.gc || options.profile != "" || options.keyring != "" || options.channelName != "" || options.channelFormat != "" || options.channelSuite != "" || options.noDeps || options.reinstall || options.force || options.quiet || options.noColor || options.debug {
			return reportError(ctx, appError("invalid_args", "completion cannot be combined with operation flags"))
		}
		if len(positional) < 2 {
			return reportError(ctx, appError("missing_args", "expected shell name: bash, zsh, or fish"))
		}
		if len(positional) > 2 {
			return reportError(ctx, appError("too_many_args", strings.Join(positional[2:], " ")))
		}
		script, compErr := renderShellCompletion(positional[1])
		if compErr != nil {
			return reportError(ctx, compErr)
		}
		fmt.Print(script)
		return 0
	}
	if len(positional) >= 1 && positional[0] == "version" {
		if code, handled := rejectCheckOnMetaPath(ctx, options); handled {
			return code
		}
		if options.dryRun || options.yes || options.refresh || options.installed || options.gc || options.profile != "" || options.keyring != "" || options.channelName != "" || options.channelFormat != "" || options.channelSuite != "" || options.noDeps || options.reinstall || options.force || options.quiet || options.noColor || options.debug {
			return reportError(ctx, appError("invalid_args", "version cannot be combined with operation flags"))
		}
		if len(positional) > 1 {
			return reportError(ctx, appError("too_many_args", strings.Join(positional[1:], " ")))
		}
		if options.jsonOutput {
			metadata, err := loadMetadata()
			if err == nil {
				err = renderJSONOutput(metadata)
			}
			if err != nil {
				return reportError(ctx, appError("io_error", err.Error()))
			}
		} else if err := renderVersion(os.Stdout); err != nil {
			return reportError(ctx, appError("io_error", err.Error()))
		}
		return 0
	}
	if (len(positional) > 0 && positional[0] == "spkg-key") || (len(positional) >= 2 && positional[0] == "system" && positional[1] == "spkg-key") {
		if code, handled := rejectCheckOnMetaPath(ctx, options); handled {
			return code
		}
		if options.jsonOutput || options.dryRun || options.yes || options.refresh || options.installed || options.gc || options.profile != "" || options.keyring != "" || options.channelName != "" || options.channelFormat != "" || options.channelSuite != "" || options.noDeps || options.reinstall || options.force {
			return reportError(ctx, appError("invalid_args", "spkg-key cannot be combined with operation flags"))
		}
		keyArgs := positional[1:]
		if positional[0] == "system" {
			keyArgs = positional[2:]
		}
		if len(keyArgs) > 0 {
			return reportError(ctx, appError("too_many_args", strings.Join(keyArgs, " ")))
		}
		home, err := platform.FetchHome()
		if err != nil {
			return reportError(ctx, appError("io_error", err.Error()))
		}
		keyring, err := spkgKeyringPathForHome(home)
		if err != nil {
			return reportError(ctx, appError("invalid_config", err.Error()))
		}
		if options.debug {
			paths := platform.PathsForHome(home)
			logger, logPath, logErr := openDebugLog(paths.Root)
			if logErr != nil {
				reportWarning("Debug logging could not be started: " + sanitizeDebugText(logErr.Error()))
			} else {
				started := time.Now()
				ctx = contextWithDebugLogger(ctx, logger)
				logDebugEvent(ctx, "debug_started", "log", logPath)
				logDebugEvent(ctx, "command_selected", "command", "system spkg-key")
				defer func() {
					logDebugEvent(ctx, "command_finished", "exit_code", exitCode, "duration", time.Since(started).Round(time.Millisecond))
					logDebugEvent(ctx, "debug_stopped")
					if closeErr := logger.close(); closeErr != nil {
						reportWarning("Debug log could not be closed cleanly.")
					}
				}()
			}
		}
		return runSpkgKeyCommand(ctx, keyring)
	}
	if len(positional) == 1 {
		switch positional[0] {
		case "env", "channel", "profiles", "store", "system":
			fmt.Fprintln(os.Stderr, formatGroupUsage(positional[0], terminalColorsEnabled(os.Stderr)))
			return 2
		}
	}
	// Top-level forms are ordinary commands (like help/version, which
	// have no grouped form): bare doctor/clean/self-update/shellenv and
	// the env shortcuts rewrite to their grouped equivalents below and
	// behave identically, with no deprecation warning. doctor/clean
	// rewrite at any arg count like self-update/shellenv, so extra args
	// fail against the grouped command's arity instead of
	// unknown_command.
	if len(positional) >= 1 && positional[0] == "doctor" {
		positional = append([]string{"system"}, positional...)
	} else if len(positional) >= 1 && positional[0] == "clean" {
		positional = append([]string{"system"}, positional...)
	} else if len(positional) >= 1 && positional[0] == "self-update" {
		positional = append([]string{"system"}, positional...)
	} else if len(positional) >= 1 && positional[0] == "shellenv" {
		positional = append([]string{"env"}, positional...)
	} else if len(positional) >= 1 && positional[0] == "spkg-key" {
		positional = append([]string{"system"}, positional...)
	} else if action, isShortcut := topLevelEnvShortcuts[positional[0]]; isShortcut {
		// Top-level show/rdepends map to the canonical env info/env why
		// actions (never the env show/rdepends duplicates below).
		expanded := make([]string, 0, len(positional)+1)
		expanded = append(expanded, "env", action)
		expanded = append(expanded, positional[1:]...)
		positional = expanded
	}
	if len(positional) < 2 {
		if len(positional) == 1 {
			// A lone positional token can only be a complete top-level command.
			// Known groups and aliases were handled above; anything else is an
			// unknown command, not a missing argument.
			return reportError(ctx, appError("unknown_command", positional[0]))
		}
		return reportError(ctx, appError("missing_args", ""))
	}
	group, action := positional[0], positional[1]
	if !isKnownCLIGroup(group) {
		return reportError(ctx, appError("unknown_command", group))
	}
	command := group + " " + action
	// NOTE: the debug sink is only opened further below (after syntax
	// validation), so a "command selected" trace cannot be emitted
	// here — debugLoggerFromContext(ctx) is always nil at this point
	// in a normal --debug run. It is logged right after open instead.
	definition, ok := cliDefinition(command)
	if !ok {
		return reportError(ctx, appError("unknown_subcommand", group+": "+action))
	}
	if options.keyring != "" && !definition.Keyring {
		return reportError(ctx, appError("invalid_args", "--keyring can only be used with channel install"))
	}
	if options.channelName != "" && !definition.ChannelName {
		return reportError(ctx, appError("invalid_args", "--name can only be used with channel install"))
	}
	if options.channelFormat != "" && !definition.Format {
		return reportError(ctx, appError("invalid_args", "--format can only be used with channel install"))
	}
	if options.channelSuite != "" && !definition.Suite {
		return reportError(ctx, appError("invalid_args", "--suite can only be used with channel install"))
	}
	if options.jsonOutput && !definition.JSON {
		return reportError(ctx, appError("unsupported_output", "--json is unavailable for this command"))
	}
	if options.installed && !definition.Installed {
		return reportError(ctx, appError("unsupported_option", "--installed can only be used with env search"))
	}
	if options.gc && !definition.GC {
		return reportError(ctx, appError("unsupported_option", "--gc can only be used with profiles prune"))
	}
	if options.dryRun && !definition.DryRun {
		return reportError(ctx, appError("unsupported_option", "--dry-run is unavailable for this operation"))
	}
	if options.yes && !definition.Yes {
		return reportError(ctx, appError("unsupported_option", "--yes is unavailable for this operation"))
	}
	if options.refresh && !definition.Refresh {
		return reportError(ctx, appError("unsupported_option", "--refresh is unavailable for this operation"))
	}
	if options.noDeps && !definition.NoDeps {
		return reportError(ctx, appError("unsupported_option", "--no-deps is unavailable for this operation"))
	}
	if options.reinstall && !definition.Reinstall {
		return reportError(ctx, appError("unsupported_option", "--reinstall is unavailable for this operation"))
	}
	if options.force && !definition.Force {
		return reportError(ctx, appError("unsupported_option", "--force is unavailable for this operation"))
	}
	if options.quiet && !definition.Quiet {
		return reportError(ctx, appError("unsupported_option", "--quiet is unavailable for this operation"))
	}
	if options.checkOnly && !definition.Check {
		// --check used to be parsed and silently ignored everywhere
		// except system self-update (spec 02 §B.2); it is now gated.
		return reportError(ctx, appError("unsupported_option", "--check is unavailable for this operation"))
	}
	if profile != "" {
		if !definition.Profile {
			return reportError(ctx, appError("invalid_args", "--profile can only be used with env commands"))
		}
		if _, err := profilefiles.Filename(profile); err != nil {
			return reportError(ctx, appError("invalid_args", "profile name must contain only letters, numbers, underscores, and hyphens"))
		}
	}
	args := positional[2:]
	if len(args) < definition.MinArgs {
		if code := commandSpecUsageCode(command); code != "" {
			return reportError(ctx, appError(code, ""))
		}
		return reportError(ctx, appError("missing_args", ""))
	}
	if definition.MaxArgs >= 0 && len(args) > definition.MaxArgs {
		detail := strings.Join(args[definition.MaxArgs:], " ")
		if code := commandSpecUsageCode(command); code != "" {
			return reportError(ctx, appError(code, detail))
		}
		return reportError(ctx, appError("too_many_args", detail))
	}
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	// Validate command arguments before touching configuration or package state.
	if code := validateCommandSyntax(ctx, command, args, arg, options); code >= 0 {
		return code
	}
	home, err := platform.FetchHome()
	if err != nil {
		return reportError(ctx, appError("io_error", err.Error()))
	}
	readOnly := !isMutatingCommand(command) && command != "channel fetch" || options.dryRun
	paths := platform.PathsForHome(home)
	if !readOnly {
		paths = platform.PrepareWritablePaths(paths)
	}
	if paths.Bin == "" {
		return reportError(ctx, appError("invalid_config", "PREFIX must be an absolute Bionic prefix on Android"))
	}
	// All command, flag, and positional syntax is now validated. Only after
	// this point may debug logging or filesystem initialization occur.
	if options.debug {
		logger, path, logErr := openDebugLog(paths.Root)
		if logErr != nil {
			reportWarning("Debug logging could not be started: " + sanitizeDebugText(logErr.Error()))
		} else {
			started := time.Now()
			ctx = contextWithDebugLogger(ctx, logger)
			defer func() {
				logDebugEvent(ctx, "command_finished", "exit_code", exitCode, "duration", time.Since(started).Round(time.Millisecond))
				logDebugEvent(ctx, "debug_stopped")
				if closeErr := logger.close(); closeErr != nil {
					reportWarning("Debug log could not be closed cleanly.")
				}
			}()
			logDebugEvent(ctx, "debug_started", "log", path)
			logDebugEvent(ctx, "command_selected", "command", command)
		}
	}
	cliCtx := ctx
	cacheOpts := apt.CacheOptions{
		CacheDir:     paths.Cache,
		ForceRefresh: options.refresh || command == "channel fetch",
		DryRun:       readOnly,
	}
	var stopActiveProgress func()
	execOpts := app.ExecutionOptions{
		Ctx:          cliCtx,
		DryRun:       options.dryRun,
		Yes:          options.yes,
		CacheDir:     paths.Cache,
		ForceRefresh: options.refresh || command == "channel fetch",
		// Flags lane F1: parsed and gated here; consumed by the later
		// resolver/dry-run/quiet lanes.
		NoDeps:    options.noDeps,
		Reinstall: options.reinstall,
		Force:     options.force,
		Quiet:     options.quiet,
		NoColor:   options.noColor,
		StopProgress: func() {
			if stopActiveProgress != nil {
				stopActiveProgress()
			}
		},
	}
	isMutatingEnv := command == "env remove" || command == "env update" || command == "env freeze" || command == "env unfreeze" || command == "env autoremove"
	boot, err := app.Bootstrap(cliCtx, paths, app.BootstrapOptions{
		ReadOnly:      readOnly,
		DryRun:        options.dryRun,
		CommandRepair: isMutatingEnv && profile == "" && !readOnly,
	})
	if err != nil {
		return reportError(ctx, err)
	}
	if boot.Unlock != nil {
		defer boot.Unlock()
	}
	paths, db, settings := boot.Paths, boot.DB, boot.Settings
	if readOnly {
		// LEG-04 sunset: read-only commands never rename a legacy root or
		// migrate legacy command links, so without this warning the legacy
		// layout would stay reachable indefinitely and silently. Warn once
		// per invocation, only after a successful load, and only when a
		// legacy location actually needs migration; writable runs migrate
		// it instead (inside app.Bootstrap) and need no warning. Removal
		// is scheduled for the next major version, mirroring LEG-01
		// (legacy settings.toml). (Merge resolution: kept from HEAD side
		// of the ARCH-02 bootstrap extraction conflict.)
		if legacy := app.LegacyLayoutPresent(paths); len(legacy) > 0 {
			reportWarning(fmt.Sprintf("deprecated legacy layout %s: run a writable (non-read-only) command to migrate the legacy root/command links to the current layout; legacy root/link migration support will be removed in the next major version", strings.Join(legacy, ", ")))
		}
	}
	if group == "env" {
		return dispatchEnvCommand(command, arg, action, args, paths, db, settings, profile, readOnly, options, execOpts, cacheOpts, cliCtx, &stopActiveProgress)
	}
	return dispatchGroupCommand(cliCtx, group, command, arg, args, paths, db, settings, options, execOpts, readOnly)
}

func isKnownCLIGroup(group string) bool {
	for _, definition := range cliCommandDefinitions {
		if definition.Group == group {
			return true
		}
	}
	return false
}

// resolveHelpCommand maps help topics to a command definition for
// per-command help (spec 02 §D). One token may be an env shortcut word
// (install, list, ...) or a top-level rewrite word (doctor, clean,
// self-update, shellenv, spkg-key) that execution rewrites to its
// grouped equivalent; two tokens must be a grouped command such as
// "env install". Groups and unknown topics are deliberately not
// resolved here: they keep the existing group/global usage fallbacks.
func resolveHelpCommand(tokens []string) (cliCommandDefinition, bool) {
	switch len(tokens) {
	case 1:
		switch tokens[0] {
		case "doctor", "clean", "self-update", "spkg-key":
			return cliDefinition("system " + tokens[0])
		case "shellenv":
			return cliDefinition("env shellenv")
		}
		action, isShortcut := topLevelEnvShortcuts[tokens[0]]
		if !isShortcut {
			return cliCommandDefinition{}, false
		}
		return cliDefinition("env " + action)
	case 2:
		return cliDefinition(tokens[0] + " " + tokens[1])
	}
	return cliCommandDefinition{}, false
}

func profileDisplayName(name string) string {
	if name == "" {
		return "default"
	}
	return name
}

// RunCLI executes the Snowman command-line interface and returns its process exit code.
func RunCLI(argv []string) int {
	// QUAL-11: route config-layer warnings through the CLI renderer so
	// there is one warning implementation (color/TTY detection, stderr),
	// rather than config's duplicated fallback writer.
	defer config.SetWarningSink(reportWarning)()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Dispatchers already report errors (including context.Canceled ->
	// "Interrupted." + exit 130) and return their codes. Do not override
	// a successful result when cancellation races at exit (BUG-13): work
	// that completed before the signal stands.
	return runCLI(ctx, argv)

}
