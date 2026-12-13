package snowman

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/oversonv/snowman/internal/repository/apt"
)

var cliContextState = struct {
	sync.RWMutex
	ctx context.Context
}{ctx: context.Background()}

// RunCLI's downstream operations currently read their context through this
// package boundary. Serialize exported invocations so that context and logger
// ownership cannot cross between overlapping commands.
var cliInvocationMu sync.Mutex

func runCLIInvocation(ctx context.Context, run func() int) int {
	cliInvocationMu.Lock()
	defer cliInvocationMu.Unlock()
	previous := currentCLIContext()
	setCurrentCLIContext(ctx)
	defer setCurrentCLIContext(previous)
	return run()
}

func currentCLIContext() context.Context {
	cliContextState.RLock()
	defer cliContextState.RUnlock()
	return cliContextState.ctx
}

func setCurrentCLIContext(ctx context.Context) {
	cliContextState.Lock()
	cliContextState.ctx = ctx
	cliContextState.Unlock()
}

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
		case "--json":
			if hasInline {
				return options, appError("invalid_args", token)
			}
			if err := mark(name); err != nil {
				return options, err
			}
			options.jsonOutput = true
		default:
			// A token beginning with '-' is always an option/flag candidate.
			// Report one consistent, explicit error for both short and long forms.
			return options, appError("unknown_flag", token)
		}
	}
	return options, nil
}

func runCLI(argv []string) (exitCode int) {
	options, err := parseArguments(argv)
	if err != nil {
		return reportError(err)
	}
	if options.helpRequested && options.versionRequested {
		return reportError(appError("invalid_args", "--help and --version cannot be combined"))
	}
	if options.helpRequested {
		if options.jsonOutput || options.dryRun || options.yes || options.refresh || options.installed || options.profile != "" || options.keyring != "" || options.channelName != "" || options.debug {
			return reportError(appError("invalid_args", "--help cannot be combined with operation flags"))
		}
		if len(options.positional) > 1 {
			return reportError(appError("too_many_args", strings.Join(options.positional[1:], " ")))
		}
		if len(options.positional) >= 1 {
			fmt.Fprintln(os.Stdout, formatGroupUsage(options.positional[0], terminalColorsEnabled(os.Stdout)))
		} else {
			renderUsage(os.Stdout)
		}
		return 0
	}
	if options.versionRequested {
		if len(options.positional) > 0 || options.dryRun || options.yes || options.refresh || options.installed || options.profile != "" || options.keyring != "" || options.channelName != "" || options.debug {
			return reportError(appError("invalid_args", "--version cannot be combined with command or operation flags"))
		}
		if options.jsonOutput {
			metadata, metaErr := loadMetadata()
			if metaErr == nil {
				metaErr = renderJSONOutput(metadata)
			}
			if metaErr != nil {
				return reportError(appError("io_error", metaErr.Error()))
			}
		} else if verErr := renderLegacyVersion(os.Stdout); verErr != nil {
			return reportError(appError("io_error", verErr.Error()))
		}
		return 0
	}
	positional, profile := options.positional, options.profile
	if len(positional) == 0 {
		renderUsage(os.Stderr)
		return 2
	}
	if len(positional) >= 1 && positional[0] == "help" {
		if options.jsonOutput || options.dryRun || options.yes || options.refresh || options.installed || options.profile != "" || options.keyring != "" || options.channelName != "" || options.debug {
			return reportError(appError("invalid_args", "help cannot be combined with operation flags"))
		}
		if len(positional) > 2 {
			return reportError(appError("too_many_args", strings.Join(positional[2:], " ")))
		}
		if len(positional) == 1 {
			renderUsage(os.Stdout)
		} else {
			fmt.Fprintln(os.Stdout, formatGroupUsage(positional[1], terminalColorsEnabled(os.Stdout)))
		}
		return 0
	}
	if len(positional) >= 1 && positional[0] == "completion" {
		if options.jsonOutput || options.dryRun || options.yes || options.refresh || options.installed || options.profile != "" || options.keyring != "" || options.channelName != "" || options.debug {
			return reportError(appError("invalid_args", "completion cannot be combined with operation flags"))
		}
		if len(positional) < 2 {
			return reportError(appError("missing_args", "expected shell name: bash, zsh, or fish"))
		}
		if len(positional) > 2 {
			return reportError(appError("too_many_args", strings.Join(positional[2:], " ")))
		}
		script, compErr := renderShellCompletion(positional[1])
		if compErr != nil {
			return reportError(compErr)
		}
		fmt.Print(script)
		return 0
	}
	if len(positional) >= 1 && positional[0] == "version" {
		if options.dryRun || options.yes || options.refresh || options.installed || options.profile != "" || options.keyring != "" || options.channelName != "" || options.debug {
			return reportError(appError("invalid_args", "version cannot be combined with operation flags"))
		}
		if len(positional) > 1 {
			return reportError(appError("too_many_args", strings.Join(positional[1:], " ")))
		}
		if options.jsonOutput {
			metadata, err := loadMetadata()
			if err == nil {
				err = renderJSONOutput(metadata)
			}
			if err != nil {
				return reportError(appError("io_error", err.Error()))
			}
		} else if err := renderVersion(os.Stdout); err != nil {
			return reportError(appError("io_error", err.Error()))
		}
		return 0
	}
	if len(positional) == 1 {
		switch positional[0] {
		case "env", "channel", "profiles", "store", "system":
			fmt.Fprintln(os.Stderr, formatGroupUsage(positional[0], terminalColorsEnabled(os.Stderr)))
			return 2
		}
	}
	if len(positional) == 1 && positional[0] == "doctor" {
		positional = []string{"system", "doctor"}
	} else if len(positional) == 1 && positional[0] == "clean" {
		positional = []string{"system", "clean"}
	} else if len(positional) >= 1 && positional[0] == "self-update" {
		positional = append([]string{"system"}, positional...)
	} else if action, isShortcut := topLevelEnvShortcuts[positional[0]]; isShortcut {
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
			return reportError(appError("unknown_command", positional[0]))
		}
		return reportError(appError("missing_args", ""))
	}
	group, action := positional[0], positional[1]
	if !isKnownCLIGroup(group) {
		return reportError(appError("unknown_command", group))
	}
	if group == "env" {
		action = canonicalEnvAction(action)
	}
	command := group + " " + action
	if logger := currentCLIDebugLogger(); logger != nil {
		logger.printf("command selected: %s", command)
	}
	definition, ok := cliDefinition(command)
	if !ok {
		return reportError(appError("unknown_subcommand", group+": "+action))
	}
	if options.keyring != "" && !definition.Keyring {
		return reportError(appError("invalid_args", "--keyring can only be used with channel install"))
	}
	if options.channelName != "" && !definition.ChannelName {
		return reportError(appError("invalid_args", "--name can only be used with channel install"))
	}
	if options.jsonOutput && !definition.JSON {
		return reportError(appError("unsupported_output", "--json is unavailable for this command"))
	}
	if options.installed && !definition.Installed {
		return reportError(appError("unsupported_option", "--installed can only be used with env search"))
	}
	if options.dryRun && !definition.DryRun {
		return reportError(appError("unsupported_option", "--dry-run is unavailable for this operation"))
	}
	if options.yes && !definition.Yes {
		return reportError(appError("unsupported_option", "--yes is unavailable for this operation"))
	}
	if options.refresh && !definition.Refresh {
		return reportError(appError("unsupported_option", "--refresh is unavailable for this operation"))
	}
	if profile != "" {
		if !definition.Profile {
			return reportError(appError("invalid_args", "--profile can only be used with env commands"))
		}
		if !profileNamePattern.MatchString(strings.TrimSpace(profile)) {
			return reportError(appError("invalid_args", "profile name must contain only letters, numbers, underscores, and hyphens"))
		}
	}
	args := positional[2:]
	if len(args) < definition.MinArgs {
		if code := commandSpecUsageCode(command); code != "" {
			return reportError(appError(code, ""))
		}
		return reportError(appError("missing_args", ""))
	}
	if definition.MaxArgs >= 0 && len(args) > definition.MaxArgs {
		detail := strings.Join(args[definition.MaxArgs:], " ")
		if code := commandSpecUsageCode(command); code != "" {
			return reportError(appError(code, detail))
		}
		return reportError(appError("too_many_args", detail))
	}
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	// Validate command arguments before touching configuration or package state.
	switch command {
	case "env install":
		for _, spec := range args {
			if _, _, _, err := parseInstallSpec(spec); err != nil {
				return reportError(err)
			}
		}
	case "env update":
		if _, _, err := parseUpdateSpec(arg); err != nil {
			return reportError(err)
		}
	case "env remove":
		for _, spec := range args {
			if _, _, err := parseRemoveSpec(spec); err != nil {
				return reportError(err)
			}
		}
	case "env freeze", "env unfreeze", "env files", "env why", "env rdepends":
		if _, _, err := parseFreezeSpec(arg); err != nil {
			return reportError(err)
		}
	case "env search":
		if len(args) == 0 && !options.installed {
			return reportError(appError("missing_args", "search query is required"))
		}
		for _, queryPart := range args {
			if strings.TrimSpace(queryPart) == "" {
				return reportError(appError("missing_args", "search query is required"))
			}
		}
	case "env owns":
		if strings.TrimSpace(arg) == "" {
			return reportError(appError("invalid_args", "command or path cannot be empty"))
		}
	case "env shellenv":
		if !validShellName(arg) {
			return reportError(appError("invalid_args", "shell must be bash, zsh, or fish"))
		}
	case "env info", "env show":
		if _, _, _, err := parseInstallSpec(arg); err != nil {
			return reportError(err)
		}
	case "channel install":
		if options.keyring != "" {
			keyring := os.ExpandEnv(options.keyring)
			if !filepath.IsAbs(keyring) && !strings.HasPrefix(keyring, "~/") {
				return reportError(appError("invalid_args", "--keyring must be an absolute path"))
			}
		}
		if options.channelName != "" {
			if len(args) > 1 {
				return reportError(appError("invalid_args", "--name can only be used with a single channel URL"))
			}
			if !channelNamePattern.MatchString(options.channelName) {
				return reportError(appError("invalid_args", "invalid channel name"))
			}
		}
		derivedNames := map[string]bool{}
		for _, value := range args {
			value = strings.TrimSpace(value)
			if value == "" {
				return reportError(appError("invalid_args", "channel URL cannot be empty"))
			}
			parsedURL, parseErr := url.Parse(value)
			if parseErr != nil || parsedURL.Host == "" || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") || parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
				return reportError(appError("invalid_args", "channel URL must be a clean HTTP(S) URL"))
			}
			name := options.channelName
			if name == "" {
				name = deriveChannelName(value)
			}
			if !channelNamePattern.MatchString(name) || derivedNames[name] {
				return reportError(appError("invalid_args", "channel URL produces an invalid or duplicate channel name"))
			}
			derivedNames[name] = true
		}
	case "channel remove":
		for _, value := range args {
			if !channelNamePattern.MatchString(value) {
				return reportError(appError("invalid_args", "invalid channel name"))
			}
		}
	case "channel fetch":
		if len(args) > 0 && strings.TrimSpace(arg) == "" {
			return reportError(appError("invalid_args", "invalid channel name"))
		}
		if arg != "" && !strings.EqualFold(arg, "all") && !channelNamePattern.MatchString(arg) {
			return reportError(appError("invalid_args", "invalid channel name"))
		}
	case "profiles install", "profiles remove", "profiles update", "profiles use", "profiles switch", "profiles default", "profiles prune", "profiles generations", "profiles rollback":
		if len(args) > 0 && strings.TrimSpace(arg) == "" {
			return reportError(appError("invalid_args", "profile name must contain only letters, numbers, underscores, and hyphens"))
		}
		if arg != "" {
			if !profileNamePattern.MatchString(strings.TrimSpace(arg)) {
				return reportError(appError("invalid_args", "profile name must contain only letters, numbers, underscores, and hyphens"))
			}
		}
		if command == "profiles rollback" && len(args) > 1 && !generationIDPattern.MatchString(args[1]) {
			return reportError(appError("invalid_args", "generation must be a number or generation ID"))
		}
		if command == "profiles prune" && len(args) > 1 {
			keep, parseErr := strconv.Atoi(args[1])
			if parseErr != nil || keep < 1 {
				return reportError(appError("invalid_args", "generation retention count must be at least one"))
			}
		}
	}
	// All command, flag, and positional syntax is now validated. Only after
	// this point may debug logging or filesystem initialization occur.
	if options.debug {
		logger, path, logErr := openDebugLog()
		if logErr != nil {
			reportWarning("Debug logging could not be started: " + sanitizeDebugText(logErr.Error()))
		} else {
			previous := currentCLIContext()
			started := time.Now()
			setCurrentCLIContext(context.WithValue(previous, cliDebugLoggerKey{}, logger))
			defer func() {
				logger.printf("command finished; exit_code=%d duration=%s", exitCode, time.Since(started).Round(time.Millisecond))
				logger.printf("debug logging stopped")
				if closeErr := logger.close(); closeErr != nil {
					reportWarning("Debug log could not be closed cleanly.")
				}
				setCurrentCLIContext(previous)
			}()
			logger.printf("debug logging started; log=%s", path)
		}
	}
	home, err := fetchPathHome()
	if err != nil {
		return reportError(appError("io_error", err.Error()))
	}
	readOnly := !isMutatingCommand(command) && command != "channel fetch" || options.dryRun
	paths := pathsForHome(home)
	if !readOnly {
		paths = prepareWritablePaths(paths)
	}
	if paths.Bin == "" {
		return reportError(appError("invalid_config", "PREFIX must be an absolute Termux prefix on Android"))
	}
	cliCtx := currentCLIContext()
	cacheOpts := apt.CacheOptions{
		CacheDir:     paths.Cache,
		ForceRefresh: options.refresh || command == "channel fetch",
		DryRun:       readOnly,
	}
	var stopActiveProgress func()
	execOpts := ExecutionOptions{
		Ctx:          cliCtx,
		DryRun:       options.dryRun,
		Yes:          options.yes,
		CacheDir:     paths.Cache,
		ForceRefresh: options.refresh || command == "channel fetch",
		StopProgress: func() {
			if stopActiveProgress != nil {
				stopActiveProgress()
			}
		},
	}
	var unlock func()
	if readOnly {
		// Read-only commands neither create locks nor recover/migrate pending
		// transactions. Their database/configuration readers are non-mutating.
		if options.dryRun {
			if _, statErr := os.Lstat(paths.Transaction); statErr == nil {
				return reportError(appError("transaction_failed", "a pending transaction must be recovered before a dry-run; rerun without --dry-run"))
			} else if !os.IsNotExist(statErr) {
				return reportError(appError("io_error", statErr.Error()))
			}
		}
	} else {
		unlock, err = acquirePathsLock(paths)
		if err != nil {
			return reportError(appError("io_error", err.Error()))
		}
		if err := recoverTransaction(paths); err != nil {
			unlock()
			return reportError(appError("transaction_failed", err.Error()))
		}
	}
	if unlock != nil {
		defer unlock()
	}
	db, err := loadDatabaseWithOptions(paths.Database, readOnly)
	if err != nil {
		return reportError(err)
	}
	settings, err := loadSettingsWithOptions(paths, readOnly)
	if err != nil {
		return reportError(err)
	}
	if paths.SystemRoot && !readOnly {
		if err := migrateLegacyCommandLinks(paths, db, settings); err != nil {
			return reportError(err)
		}
	}
	isMutatingEnv := command == "env remove" || command == "env update" || command == "env freeze" || command == "env unfreeze"
	if isMutatingEnv && profile == "" && !readOnly {
		if err := ensureProfileClosure(paths, &db, settings); err != nil {
			return reportError(err)
		}
		if err := ensureProfileLaunchers(paths, db, settings); err != nil {
			return reportError(err)
		}
		if err := migrateLegacyCommandLinks(paths, db, settings); err != nil {
			return reportError(err)
		}
	}
	switch command {
	case "env install":
		// All package specifications were parsed above, before disk or network
		// access. Configured-channel lookup is a separate semantic check.
		for _, spec := range args {
			repoName, _, _, _ := parseInstallSpec(spec)
			if _, exists := repositoryChannel(settings, repoName); !exists {
				return reportError(appError("channel_not_found", repoName))
			}
		}
		packages := []PackageTransactionItem{}
		var planSummary packageInstallPlan
		operationStarted := time.Now()
		resolvedAt := operationStarted
		installStarted := operationStarted
		resolutionElapsed := time.Duration(0)
		var progress *operationProgress
		stopActiveProgress = func() {
			if progress != nil {
				progress.pause()
			}
		}
		execOpts.OnResolveStart = func() {
			if progress != nil {
				return
			}
			title := fmt.Sprintf("Using profile %s (%s/%s)", profileDisplayName(profile), runtime.GOOS, runtime.GOARCH)
			progress = startLiveScreen("Resolving", title)
			if progress != nil {
				progress.setResolving("Resolving dependencies...")
			} else {
				fmt.Println(uvDim("Resolving dependencies..."))
			}
		}
		execOpts.OnResolveStep = func(name, version string) {
			if progress != nil {
				progress.setResolving(name + "==" + version)
			}
		}
		execOpts.OnDownloadStart = func(items []DownloadProgressItem) {
			if progress != nil {
				progress.startPreparing(items)
			}
		}
		execOpts.OnDownloadProgress = func(name string, done, total int64) {
			if progress != nil {
				progress.updateDownload(name, done, total)
			}
		}
		execOpts.OnInstallStart = func(total int) {
			installStarted = time.Now()
			if progress != nil {
				progress.startInstalling("Installing", total)
			}
		}
		execOpts.OnInstallProgress = func(done, total int) {
			if progress != nil {
				progress.updateInstall(done, total)
			}
		}
		installErr := envInstallManyForProfileWithProgressWithOptions(paths, args, profile, execOpts, nil, func(resolved packageInstallPlan) {
			planSummary = resolved
			packages = resolved.Changes
			resolutionElapsed = time.Since(operationStarted)
			resolvedAt = time.Now()
			installStarted = resolvedAt
			if progress != nil {
				var resolvedBuf strings.Builder
				renderResolvedTo(&resolvedBuf, resolved.ResolvedCount, resolutionElapsed)
				progress.addLog(strings.TrimSuffix(resolvedBuf.String(), "\n"))
			}
		})
		if installErr != nil {
			if progress != nil {
				progress.abort()
			}
			return reportError(installErr)
		}
		if progress != nil {
			var result strings.Builder
			if len(packages) == 0 {
				renderInstallNoopTo(&result, planSummary)
			} else if options.dryRun {
				renderDryRunChangesTo(&result, packages)
			} else {
				renderPackageChangesTo(&result, packages, time.Since(installStarted))
			}
			if len(planSummary.HostDependencies) > 0 {
				fmt.Fprintf(&result, "%s %s\n", uvAccent("Dependencies provided by host:"), uvText(strings.Join(planSummary.HostDependencies, ", ")))
			}
			if options.dryRun {
				fmt.Fprintln(&result, uvDim("[dry-run] No changes were made."))
			}
			progress.completeWithOutput(result.String())
		} else {
			renderResolved(planSummary.ResolvedCount, resolutionElapsed)
			if len(planSummary.HostDependencies) > 0 {
				fmt.Printf("%s %s\n", uvAccent("Dependencies provided by host:"), uvText(strings.Join(planSummary.HostDependencies, ", ")))
			}
			if len(packages) == 0 {
				renderInstallNoop(planSummary)
			} else if options.dryRun {
				renderDryRunChangesTo(os.Stdout, packages)
			} else {
				renderPackageChanges(packages, time.Since(resolvedAt))
			}
			if options.dryRun {
				fmt.Println(uvDim("[dry-run] No changes were made."))
			}
		}
	case "env remove":
		resolvedArgs := append([]string(nil), args...)
		name, version, _ := parseRemoveSpec(arg)
		if targetProfile, profileErr := loadEnvironmentSettingsWithOptions(paths, profile, options.dryRun); profileErr == nil {
			profilePkgs := packagesForProfile(db, targetProfile.ProfileName)
			for idx, spec := range resolvedArgs {
				rName, rVer, rErr := parseRemoveSpec(spec)
				if rErr == nil && strings.EqualFold(rVer, "latest") {
					if installed, exists := profilePkgs[normalizePackageName(rName)]; exists {
						resolvedArgs[idx] = formatPackageVersion(rName, installed.Version)
						if idx == 0 {
							version = installed.Version
						}
					}
				}
			}
		} else {
			return reportError(profileErr)
		}
		packages := []PackageTransactionItem{}
		operationStarted := time.Now()
		resolvedAt := operationStarted
		var progress *operationProgress
		stopActiveProgress = func() {
			if progress != nil {
				progress.pause()
			}
		}
		removeErr := envRemoveManyForProfileWithProgressWithOptions(paths, resolvedArgs, profile, execOpts, func() {
			title := fmt.Sprintf("Using profile %s (%s/%s)", profileDisplayName(profile), runtime.GOOS, runtime.GOARCH)
			progress = startLiveScreen("Remove", title)
			if progress == nil {
				fmt.Println(uvDim("Checking dependent packages..."))
			}
		}, func(resolved []PackageTransactionItem) {
			packages = resolved
			resolvedAt = time.Now()
			if progress != nil {
				progress.addLog(uvDim("Dependency check complete in " + formatOperationDuration(time.Since(operationStarted))))
			}
		})
		if removeErr != nil {
			if progress != nil {
				progress.abort()
			}
			return reportError(removeErr)
		}
		var removeOut strings.Builder
		if progress == nil {
			fmt.Fprintf(&removeOut, "%s\n", uvDim("Dependency check complete in "+formatOperationDuration(time.Since(operationStarted))))
		}
		if len(packages) == 0 {
			if len(args) == 1 {
				fmt.Fprintf(&removeOut, "%s %s from explicit profile requests; files remain referenced by a package dependency.\n", uvAccent("Removed"), uvPackageRef(name, version))
				if targetProfile, profileErr := loadEnvironmentSettingsWithOptions(paths, profile, options.dryRun); profileErr == nil {
					if why, whyErr := inspectPackageReverseDependencies(targetProfile, db, name); whyErr == nil && len(why.DeclaredBy) > 0 {
						fmt.Fprintf(&removeOut, "  %s %s\n", uvAccent("Declared by:"), uvText(strings.Join(why.DeclaredBy, ", ")))
					}
				}
			} else {
				fmt.Fprintf(&removeOut, "%s %s package requests; package files remain referenced by a package dependency.\n", uvAccent("Removed"), uvBold(fmt.Sprintf("%d", len(args))))
			}
		} else if options.dryRun {
			renderDryRunChangesTo(&removeOut, packages)
		} else {
			renderPackageChangesTo(&removeOut, packages, time.Since(resolvedAt))
		}
		if options.dryRun {
			fmt.Fprintln(&removeOut, uvDim("[dry-run] No changes were made."))
		}
		if progress != nil {
			progress.completeWithOutput(removeOut.String())
		} else {
			fmt.Print(removeOut.String())
		}
	case "env list":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(err)
		}
		if options.jsonOutput {
			pkgs := packagesForProfile(db, targetProfile.ProfileName)
			items := make([]InstalledPackage, 0, len(pkgs))
			for _, pkg := range pkgs {
				items = append(items, pkg)
			}
			if err := renderJSONOutput(items); err != nil {
				return reportError(err)
			}
			break
		}
		lines := listInstalled(databaseForProfile(db, targetProfile))
		if len(lines) == 0 {
			fmt.Printf("%s\n", uvDim("No packages are installed in profile "+strings.TrimSuffix(targetProfile.ProfileName, ".toml")+"."))
		}
		renderPackageListing(lines)
	case "env freeze", "env unfreeze":
		name, version, _ := parseFreezeSpec(arg)
		frozen := action == "freeze"
		if err := setFreezeForProfile(paths, arg, profile, frozen); err != nil {
			return reportError(err)
		}
		if version == "" {
			if targetProfile, err := loadEnvironmentSettings(paths, profile); err == nil {
				if curDB, err := loadDatabase(paths.Database); err == nil {
					if pkg, ok := packagesForProfile(curDB, targetProfile.ProfileName)[normalizePackageName(name)]; ok {
						version = pkg.Version
					}
				}
			}
		}
		verb := "Unfrozen"
		if frozen {
			verb = "Frozen"
		}
		renderSimpleSuccess(verb, name, version)
	case "env frozen":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(err)
		}
		lines := frozenPackages(databaseForProfile(db, targetProfile))
		if options.jsonOutput {
			if err := renderJSONOutput(lines); err != nil {
				return reportError(err)
			}
			break
		}
		if len(lines) == 0 {
			fmt.Println(uvDim("No frozen packages."))
			break
		}
		renderPackageListing(lines)
	case "env update":
		repoName, _, parseErr := parseUpdateSpec(arg)
		if parseErr != nil {
			return reportError(parseErr)
		}
		if _, exists := repositoryChannel(settings, repoName); !exists {
			return reportError(appError("channel_not_found", repoName))
		}
		updatePlan := envUpdatePlan{}
		operationStarted := time.Now()
		installStarted := operationStarted
		var progress *operationProgress
		stopActiveProgress = func() {
			if progress != nil {
				progress.pause()
			}
		}
		execOpts.OnResolveStart = func() {
			if progress != nil {
				return
			}
			title := fmt.Sprintf("Using profile %s (%s/%s)", profileDisplayName(profile), runtime.GOOS, runtime.GOARCH)
			progress = startLiveScreen("Updates", title)
			if progress != nil {
				progress.setResolving("Resolving package updates...")
			} else {
				fmt.Println(uvDim("Resolving package updates in the current profile..."))
			}
		}
		execOpts.OnResolveStep = func(name, version string) {
			if progress != nil {
				progress.setResolving(name + "==" + version)
			}
		}
		execOpts.OnDownloadStart = func(items []DownloadProgressItem) {
			if progress != nil {
				progress.startPreparing(items)
			}
		}
		execOpts.OnDownloadProgress = func(name string, done, total int64) {
			if progress != nil {
				progress.updateDownload(name, done, total)
			}
		}
		execOpts.OnInstallStart = func(total int) {
			installStarted = time.Now()
			if progress != nil {
				progress.startInstalling("Updating", total)
			}
		}
		execOpts.OnInstallProgress = func(done, total int) {
			if progress != nil {
				progress.updateInstall(done, total)
			}
		}
		updateErr := updateEnvironmentForProfileWithPlanWithOptions(paths, arg, profile, execOpts, nil, func(resolved envUpdatePlan) {
			updatePlan = resolved
			installStarted = time.Now()
		})
		if updateErr != nil {
			if progress != nil {
				progress.abort()
			}
			return reportError(updateErr)
		}
		var updateOut strings.Builder
		renderEnvironmentUpdateResultTo(&updateOut, updatePlan, time.Since(installStarted))
		if options.dryRun {
			fmt.Fprintln(&updateOut, uvDim("[dry-run] No changes were made."))
		}
		if progress != nil {
			progress.completeWithOutput(updateOut.String())
		} else {
			fmt.Print(updateOut.String())
		}
	case "env shellenv":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(err)
		}
		state, err := loadDatabaseWithOptions(paths.Database, readOnly)
		if err != nil {
			return reportError(err)
		}
		script, err := renderProfileShellEnvironment(paths, targetProfile, state, arg)
		if err != nil {
			return reportError(err)
		}
		fmt.Print(script)
	case "env search":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, readOnly)
		if err != nil {
			return reportError(err)
		}
		var progress *operationProgress
		if !options.installed {
			progress = startOperationProgress("Searching")
		}
		results, err := searchRepositoryPackagesWithOptions(cliCtx, targetProfile, db, strings.Join(args, " "), options.installed, cacheOpts)
		if progress != nil {
			if err != nil {
				progress.abort()
			} else {
				progress.finish()
			}
		}
		if err != nil {
			return reportError(err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(results); err != nil {
				return reportError(err)
			}
			break
		}
		renderSearchResults(results)
	case "env info", "env show":
		repoName, _, _, specErr := parseInstallSpec(arg)
		if specErr != nil {
			return reportError(specErr)
		}
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(err)
		}
		if _, exists := repositoryChannel(targetProfile, repoName); !exists {
			return reportError(appError("channel_not_found", repoName))
		}
		var progress *operationProgress
		progress = startOperationProgress("Fetching")
		info, err := inspectRepositoryPackageWithOptions(cliCtx, targetProfile, db, arg, cacheOpts)
		if progress != nil {
			if err != nil {
				progress.abort()
			} else {
				progress.finish()
			}
		}
		if err != nil {
			return reportError(err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(info); err != nil {
				return reportError(err)
			}
			break
		}
		renderPackageInfo(info)
	case "env files":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(err)
		}
		report, err := inspectInstalledPackageFiles(paths, targetProfile, db, arg)
		if err != nil {
			return reportError(err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(report); err != nil {
				return reportError(err)
			}
			break
		}
		renderPackageFilesReport(report)
	case "env owns":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(err)
		}
		matches, err := findPackageOwningCommand(paths, targetProfile, db, arg)
		if err != nil {
			return reportError(err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(matches); err != nil {
				return reportError(err)
			}
			break
		}
		renderPackageOwnerMatches(matches)
	case "env why", "env rdepends":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(err)
		}
		report, err := inspectPackageReverseDependencies(targetProfile, db, arg)
		if err != nil {
			return reportError(err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(report); err != nil {
				return reportError(err)
			}
			break
		}
		renderPackageWhyReport(report)
	default:
		switch group {
		case "channel":
			if command == "channel list" && options.jsonOutput {
				if err := renderJSONOutput(settings.Channels); err != nil {
					return reportError(err)
				}
				return 0
			}
			return dispatchChannelCommand(command, args, settings, paths, options.keyring, options.channelName, options.jsonOutput)
		case "profiles":
			if command == "profiles list" && options.jsonOutput {
				profiles, defaultProf, currentProf, err := listProfilesWithOptions(paths, readOnly)
				if err != nil {
					return reportError(err)
				}
				if err := renderJSONOutput(struct {
					Profiles []string `json:"profiles"`
					Current  string   `json:"current"`
					Default  string   `json:"default"`
				}{Profiles: profiles, Current: currentProf, Default: defaultProf}); err != nil {
					return reportError(err)
				}
				return 0
			}
			if command == "profiles generations" && options.jsonOutput {
				gens, currentGen, err := listProfileGenerations(paths, arg)
				if err != nil {
					return reportError(err)
				}
				items := make([]struct {
					Number  int  `json:"number"`
					Current bool `json:"current"`
					ProfileGeneration
				}, 0, len(gens))
				for i, gen := range gens {
					items = append(items, struct {
						Number  int  `json:"number"`
						Current bool `json:"current"`
						ProfileGeneration
					}{i + 1, gen.ID == currentGen, gen})
				}
				if err := renderJSONOutput(struct {
					Profile     string `json:"profile"`
					Current     string `json:"current_generation"`
					Generations any    `json:"generations"`
				}{arg, currentGen, items}); err != nil {
					return reportError(err)
				}
				return 0
			}
			return dispatchProfileCommand(command, args, paths, execOpts, readOnly)
		case "store", "system":
			if command == "system self-update" {
				if arg != "" && arg != "--check" {
					return reportError(appError("invalid_args", "self-update accepts only --check"))
				}
				report, err := runSelfUpdate(arg == "--check" || options.checkOnly, options.dryRun)
				if err != nil {
					return reportError(err)
				}
				if options.jsonOutput {
					if err := renderJSONOutput(report); err != nil {
						return reportError(err)
					}
					return 0
				}
				fmt.Fprintf(os.Stdout, "current: %s\n", report.Current)
				fmt.Fprintf(os.Stdout, "latest: %s\n", report.Latest)
				if report.InstalledPath != "" {
					fmt.Fprintf(os.Stdout, "updated: %s -> %s\n", report.Current, report.Latest)
				} else if report.UpdateAvail {
					fmt.Fprintf(os.Stdout, "update available: %s (run without --check to install)\n", report.Latest)
				} else {
					fmt.Fprintln(os.Stdout, "already up to date")
				}
				return 0
			}
			if command == "system doctor" {
				report := collectDoctorReport(paths, db, settings)
				if options.jsonOutput {
					if err := renderJSONOutput(report); err != nil {
						return reportError(err)
					}
					if report.Failures > 0 {
						return 1
					}
					return 0
				}
				return renderDoctorReport(report)
			}
			if !options.dryRun {
				preview, previewErr := collectStoreGC(paths, db, true)
				if previewErr != nil {
					return reportError(previewErr)
				}
				if confirmErr := confirmStoreGC(preview, execOpts); confirmErr != nil {
					return reportError(confirmErr)
				}
			}
			gcReport, err := collectStoreGC(paths, db, options.dryRun)
			if err != nil {
				return reportError(err)
			}
			renderStoreGCReport(gcReport)
		}
	}
	return 0
}

func dispatchChannelCommand(command string, args []string, settings Settings, paths AppPaths, keyring, channelName string, jsonOutput bool) int {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "channel install":
		if err := channelInstallManyWithOptions(paths, args, keyring, channelName); err != nil {
			return reportError(err)
		}
		for _, repoURL := range args {
			name := strings.TrimSpace(channelName)
			if name == "" {
				name = deriveChannelName(repoURL)
			}
			renderActionSuccess("Added channel", name, repoURL)
		}
	case "channel remove":
		if err := channelRemoveMany(paths, args); err != nil {
			return reportError(err)
		}
		for _, name := range args {
			renderActionSuccess("Removed channel", name, "")
		}
	case "channel list":
		if len(settings.Channels) == 0 {
			fmt.Println(uvDim("No package channels are configured."))
		}
		for _, entry := range settings.Channels {
			fmt.Printf("%s  %s\n", uvAccent(entry.Name), uvText(entry.URL))
			if entry.Keyring != "" {
				fmt.Printf("  %s %s\n", uvDim("Keyring"), uvText(entry.Keyring))
			}
		}
	case "channel fetch":
		targets := []Channel{}
		if arg == "" || strings.EqualFold(arg, "all") {
			targets = append(targets, settings.Channels...)
		} else {
			channel, ok := repositoryChannel(settings, arg)
			if !ok {
				return reportError(appError("channel_not_found", arg))
			}
			targets = append(targets, channel)
		}
		type channelFetchJSON struct {
			Channel Channel       `json:"channel"`
			Status  ChannelStatus `json:"status"`
		}
		var jsonResults []channelFetchJSON
		for _, channel := range targets {
			var progress *operationProgress
			if !jsonOutput {
				progress = startOperationProgress("Checking channel")
			}
			status, err := fetchChannelStatus(channel)
			if progress != nil {
				if err == nil {
					progress.complete()
				} else {
					progress.abort()
				}
			}
			if err != nil {
				return reportError(err)
			}
			if jsonOutput {
				jsonResults = append(jsonResults, channelFetchJSON{Channel: channel, Status: status})
			} else {
				renderChannelFetch(channel, status)
			}
		}
		if jsonOutput {
			if err := renderJSONOutput(jsonResults); err != nil {
				return reportError(err)
			}
		}
	}
	return 0
}

func dispatchProfileCommand(command string, args []string, paths AppPaths, execOpts ExecutionOptions, readOnly bool) int {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "profiles list":
		if err := renderProfiles(paths, readOnly); err != nil {
			return reportError(err)
		}
	case "profiles install":
		if err := installProfile(paths, arg); err != nil {
			return reportError(err)
		}
		renderActionSuccess("Created profile", arg, "")
	case "profiles remove":
		if err := removeProfile(paths, arg); err != nil {
			return reportError(err)
		}
		renderActionSuccess("Removed profile", arg, "")
	case "profiles default":
		if err := setDefaultProfile(paths, arg); err != nil {
			return reportError(err)
		}
		renderActionSuccess("Set default profile", arg, "")
	case "profiles prune":
		keep := 5
		if len(args) > 1 {
			keep, _ = strconv.Atoi(args[1])
		}
		removed, err := pruneProfileGenerations(paths, arg, keep)
		if err != nil {
			return reportError(err)
		}
		remaining, _, err := listProfileGenerations(paths, arg)
		if err != nil {
			return reportError(err)
		}
		fmt.Printf("%s %d profile generations; %d remain with current retained. Run %s to reclaim unreferenced Store files.\n", uvAccent("Pruned"), removed, len(remaining), uvAccent("snowman store gc"))
	case "profiles generations":
		if err := renderProfileGenerations(paths, arg); err != nil {
			return reportError(err)
		}
	case "profiles rollback":
		genID := ""
		if len(args) > 1 {
			genID = args[1]
		}
		var changes []PackageTransactionItem
		var progress *operationProgress
		operationStarted := time.Now()
		err := rollbackProfileWithPlan(paths, arg, genID, func(resolved []PackageTransactionItem) {
			changes = resolved
			progress = startOperationProgress("Updates")
			if progress == nil {
				fmt.Printf("%s\n", uvDim("Restoring profile generation..."))
			}
		})
		if progress != nil {
			if err == nil {
				progress.complete()
			} else {
				progress.abort()
			}
		}
		if err != nil {
			return reportError(err)
		}
		targetLabel := "to previous generation"
		if genID != "" {
			targetLabel = "to generation " + genID
		}
		if len(changes) == 0 {
			renderActionSuccess("Restored profile", arg, targetLabel+" (no package changes)")
		} else {
			renderPackageChanges(changes, time.Since(operationStarted))
			renderActionSuccess("Restored profile", arg, targetLabel)
		}
	case "profiles use", "profiles switch":
		if err := useProfile(paths, arg); err != nil {
			return reportError(err)
		}
		renderActionSuccess("Loaded profile", arg, "")
	case "profiles update":
		updatePlan := packageUpdatePlan{}
		operationStarted := time.Now()
		resolvedAt := operationStarted
		resolutionElapsed := time.Duration(0)
		var progress *operationProgress
		execOpts.OnResolveStart = func() {
			if progress != nil {
				return
			}
			title := fmt.Sprintf("Using profile %s (%s/%s)", profileDisplayName(arg), runtime.GOOS, runtime.GOARCH)
			progress = startLiveScreen("Updates", title)
			if progress != nil {
				progress.setResolving("Resolving packages in profile " + profileDisplayName(arg) + "...")
			} else {
				fmt.Printf("%s\n", uvDim("Resolving packages in profile "+profileDisplayName(arg)+"..."))
			}
		}
		execOpts.OnResolveStep = func(name, version string) {
			if progress != nil {
				progress.setResolving(name + "==" + version)
			}
		}
		execOpts.OnDownloadStart = func(items []DownloadProgressItem) {
			if progress != nil {
				progress.startPreparing(items)
			}
		}
		execOpts.OnDownloadProgress = func(name string, done, total int64) {
			if progress != nil {
				progress.updateDownload(name, done, total)
			}
		}
		execOpts.OnInstallStart = func(total int) {
			resolvedAt = time.Now()
			if progress != nil {
				progress.startInstalling("Updating", total)
			}
		}
		execOpts.OnInstallProgress = func(done, total int) {
			if progress != nil {
				progress.updateInstall(done, total)
			}
		}
		updateErr := updateProfileWithPlanWithOptions(paths, arg, true, execOpts, func(resolved packageUpdatePlan) {
			updatePlan = resolved
			resolutionElapsed = time.Since(operationStarted)
			resolvedAt = time.Now()
			if progress != nil {
				var buf strings.Builder
				renderResolvedTo(&buf, resolved.ResolvedCount, resolutionElapsed)
				progress.addLog(strings.TrimSuffix(buf.String(), "\n"))
			}
		})
		if updateErr != nil {
			if progress != nil {
				progress.abort()
			}
			return reportError(updateErr)
		}
		var updatedSettings Settings
		var err error
		if arg == "" {
			updatedSettings, err = loadDefaultSettingsWithOptions(paths, execOpts.DryRun)
		} else {
			updatedSettings, err = loadNamedSettingsWithOptions(paths, arg, execOpts.DryRun)
		}
		if err != nil {
			if progress != nil {
				progress.abort()
			}
			return reportError(err)
		}
		var profOut strings.Builder
		if progress == nil {
			renderResolvedTo(&profOut, updatePlan.ResolvedCount, resolutionElapsed)
		}
		if len(updatedSettings.Enabled) == 0 {
			fmt.Fprintf(&profOut, "%s %s %s\n", uvDim("Profile"), profileDisplayName(arg), uvDim("has no enabled packages to update."))
		} else {
			renderUpdateResultTo(&profOut, updatePlan, time.Since(resolvedAt))
		}
		if progress != nil {
			progress.completeWithOutput(profOut.String())
		} else {
			fmt.Print(profOut.String())
		}
	}
	return 0
}

func isKnownCLIGroup(group string) bool {
	for _, definition := range cliCommandDefinitions {
		if definition.Group == group {
			return true
		}
	}
	return false
}

func canonicalEnvAction(action string) string {
	switch action {
	case "i":
		return "install"
	case "r":
		return "remove"
	case "u":
		return "update"
	case "l":
		return "list"
	case "f":
		return "freeze"
	case "uf":
		return "unfreeze"
	case "lf":
		return "frozen"
	default:
		return action
	}
}

func profileDisplayName(name string) string {
	if name == "" {
		return "default"
	}
	return name
}

// RunCLI executes the Snowman command-line interface and returns its process exit code.
func RunCLI(argv []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runCLIInvocation(ctx, func() int {
		code := runCLI(argv)
		if ctx.Err() != nil {
			return reportError(context.Canceled)
		}
		return code
	})
}
