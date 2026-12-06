package snowman

import (
	"context"
	"fmt"
	"os"
	"os/signal"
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

var commandArgumentCounts = map[string]int{
	"env install": 1, "env remove": 1, "env list": 0, "env freeze": 1, "env unfreeze": 1, "env frozen": 0, "env update": 0,
	"env search": 0, "env shellenv": 1, "env info": 1, "env show": 1, "env files": 1, "env owns": 1, "env why": 1, "env rdepends": 1,
	"channel install": 1, "channel remove": 1, "channel list": 0, "channel fetch": 0,
	"profiles list": 0, "profiles install": 1, "profiles remove": 1, "profiles generations": 1, "profiles rollback": 1, "profiles update": 0, "profiles use": 1, "profiles switch": 1, "profiles default": 1, "profiles prune": 1,
	"store gc": 0, "system doctor": 0, "system clean": 0,
}

var dryRunMutatingCommands = map[string]bool{
	"env install": true, "env remove": true, "env update": true, "store gc": true, "system clean": true,
}

func isMutatingCommand(command string) bool {
	switch command {
	case "env install", "env remove", "env update", "env freeze", "env unfreeze", "channel install", "channel remove", "profiles install", "profiles remove", "profiles use", "profiles switch", "profiles default", "profiles update", "profiles rollback", "profiles prune", "store gc", "system clean":
		return true
	default:
		return false
	}
}

var jsonOutputCommands = map[string]bool{
	"env list": true, "env frozen": true, "env search": true, "env info": true, "env show": true,
	"env files": true, "env owns": true, "env why": true, "env rdepends": true,
	"channel list": true, "profiles list": true, "profiles generations": true,
}

var topLevelEnvShortcuts = map[string]string{
	"install": "install", "i": "install",
	"remove": "remove", "r": "remove",
	"update": "update", "u": "update",
	"list": "list", "l": "list",
	"freeze": "freeze", "f": "freeze",
	"unfreeze": "unfreeze", "uf": "unfreeze",
	"frozen": "frozen", "lf": "frozen",
	"search": "search", "s": "search",
	"info": "info", "show": "show",
	"files": "files",
	"owns":  "owns",
	"why":   "why", "rdepends": "why",
}

type cliOptions struct {
	positional []string
	profile    string
	debug      bool
	dryRun     bool
	yes        bool
	refresh    bool
	installed  bool
	jsonOutput bool
	keyring    string
	handled    bool
}

func parseArguments(argv []string) (cliOptions, error) {
	options := cliOptions{positional: []string{}}
	ended := false
	for i := 0; i < len(argv); i++ {
		token := argv[i]
		if ended || token == "-" || !strings.HasPrefix(token, "-") {
			options.positional = append(options.positional, token)
			continue
		}
		switch token {
		case "--":
			ended = true
		case "--keyring":
			if i+1 >= len(argv) || strings.TrimSpace(argv[i+1]) == "" {
				return options, appError("missing_args", "--keyring requires a path")
			}
			options.keyring = argv[i+1]
			i++
		case "--profile":
			if i+1 >= len(argv) || strings.TrimSpace(argv[i+1]) == "" {
				return options, appError("missing_args", "--profile requires a name")
			}
			if options.profile != "" {
				return options, appError("too_many_args", "--profile was specified more than once")
			}
			options.profile = argv[i+1]
			i++
		case "-h", "--help":
			renderUsage(os.Stdout)
			options.handled = true
			return options, nil
		case "--version":
			if err := renderLegacyVersion(os.Stdout); err != nil {
				return cliOptions{}, err
			}
			options.handled = true
			return options, nil
		case "--debug":
			options.debug = true
		case "-n", "--dry-run":
			options.dryRun = true
		case "-y", "--yes":
			options.yes = true
		case "--refresh":
			options.refresh = true
		case "--installed":
			options.installed = true
		case "--json":
			options.jsonOutput = true
		default:
			if strings.HasPrefix(token, "--keyring=") {
				options.keyring = strings.TrimPrefix(token, "--keyring=")
				if strings.TrimSpace(options.keyring) == "" {
					return options, appError("missing_args", "--keyring requires a path")
				}
				continue
			}
			if strings.HasPrefix(token, "--profile=") {
				value := strings.TrimPrefix(token, "--profile=")
				if strings.TrimSpace(value) == "" {
					return options, appError("missing_args", "--profile requires a name")
				}
				if options.profile != "" {
					return options, appError("too_many_args", "--profile was specified more than once")
				}
				options.profile = value
				continue
			}
			if strings.HasPrefix(token, "--") && !strings.Contains(token, "=") {
				return options, appError("unknown_flag", token)
			}
			return options, appError("unknown_option", token)
		}
	}
	return options, nil
}

func runCLI(argv []string) (exitCode int) {
	options, err := parseArguments(argv)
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
	if options.handled {
		return 0
	}
	if err != nil {
		return reportError(err)
	}
	positional, profile := options.positional, options.profile
	if len(positional) == 0 {
		renderUsage(os.Stderr)
		return 2
	}
	if len(positional) >= 1 && positional[0] == "help" {
		if len(positional) == 1 {
			renderUsage(os.Stdout)
		} else {
			fmt.Fprintln(os.Stdout, formatGroupUsage(positional[1], terminalColorsEnabled(os.Stdout)))
		}
		return 0
	}
	if len(positional) >= 1 && positional[0] == "completion" {
		if options.jsonOutput {
			return reportError(appError("unsupported_output", "completion scripts are not JSON output"))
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
	if len(positional) == 1 && positional[0] == "version" {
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
		case "env", "channel", "profiles", "store":
			fmt.Fprintln(os.Stderr, formatGroupUsage(positional[0], terminalColorsEnabled(os.Stderr)))
			return 2
		}
	}
	if len(positional) == 1 && positional[0] == "doctor" {
		positional = []string{"system", "doctor"}
	} else if len(positional) == 1 && positional[0] == "clean" {
		positional = []string{"system", "clean"}
	} else if action, isShortcut := topLevelEnvShortcuts[positional[0]]; isShortcut {
		expanded := make([]string, 0, len(positional)+1)
		expanded = append(expanded, "env", action)
		expanded = append(expanded, positional[1:]...)
		positional = expanded
	}
	if len(positional) < 2 {
		return reportError(appError("missing_args", ""))
	}
	group, action := positional[0], positional[1]
	if group == "env" {
		action = canonicalEnvAction(action)
	}
	command := group + " " + action
	if logger := currentCLIDebugLogger(); logger != nil {
		logger.printf("command selected: %s", command)
	}
	expected, ok := commandArgumentCounts[command]
	if !ok {
		return reportError(appError("unknown_command", command))
	}
	if options.keyring != "" && command != "channel install" {
		return reportError(appError("invalid_config", "--keyring can only be used with channel install"))
	}
	if options.jsonOutput && !jsonOutputCommands[command] {
		return reportError(appError("unsupported_output", "--json is available for read-only query commands and version"))
	}
	if options.dryRun && isMutatingCommand(command) && !dryRunMutatingCommands[command] {
		return reportError(appError("unsupported_option", "--dry-run is unavailable for this operation"))
	}
	if profile != "" {
		if !strings.HasPrefix(command, "env ") {
			return reportError(appError("invalid_config", "--profile can only be used with env commands"))
		}
		if _, err := profileFilename(profile); err != nil {
			return reportError(err)
		}
	}
	args := positional[2:]
	if (command == "profiles update" || command == "env update" || command == "channel fetch") && len(args) > 1 {
		return reportError(appError("too_many_args", strings.Join(args[1:], " ")))
	}
	if (command == "profiles rollback" || command == "profiles prune") && len(args) > 2 {
		return reportError(appError("too_many_args", strings.Join(args[2:], " ")))
	}
	if len(args) < expected {
		return reportError(appError("missing_args", ""))
	}
	variadic := command == "env install" || command == "env remove" || command == "env search" || command == "channel install" || command == "channel remove"
	if command != "profiles update" && command != "profiles rollback" && command != "profiles prune" && command != "env update" && command != "channel fetch" && !variadic && len(args) > expected {
		return reportError(appError("too_many_args", strings.Join(args[expected:], " ")))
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
	case "env shellenv":
		if !validShellName(arg) {
			return reportError(appError("invalid_config", "shell must be bash, zsh, or fish"))
		}
	case "env info", "env show":
		if _, _, _, err := parseInstallSpec(arg); err != nil {
			return reportError(err)
		}
	case "channel install":
		for _, value := range args {
			if strings.TrimSpace(value) == "" {
				return reportError(appError("invalid_config", "channel URL cannot be empty"))
			}
		}
	case "channel remove":
		for _, value := range args {
			if !channelNamePattern.MatchString(value) {
				return reportError(appError("invalid_config", "invalid channel name"))
			}
		}
	case "channel fetch":
		if arg != "" && !strings.EqualFold(arg, "all") && !channelNamePattern.MatchString(arg) {
			return reportError(appError("invalid_config", "invalid channel name"))
		}
	case "profiles install", "profiles remove", "profiles update", "profiles use", "profiles switch", "profiles default", "profiles prune", "profiles generations", "profiles rollback":
		if arg != "" {
			if _, err := profileFilename(arg); err != nil {
				return reportError(err)
			}
		}
		if command == "profiles rollback" && len(args) > 1 && !generationIDPattern.MatchString(args[1]) {
			return reportError(appError("invalid_config", "generation must be a number or generation ID"))
		}
		if command == "profiles prune" && len(args) > 1 {
			keep, parseErr := strconv.Atoi(args[1])
			if parseErr != nil || keep < 1 {
				return reportError(appError("invalid_config", "generation retention count must be at least one"))
			}
		}
	}
	home, err := fetchPathHome()
	if err != nil {
		return reportError(appError("io_error", err.Error()))
	}
	paths := prepareWritablePaths(pathsForHome(home))
	if paths.Bin == "" {
		return reportError(appError("invalid_config", "PREFIX must be an absolute Termux prefix on Android"))
	}
	cliCtx := currentCLIContext()
	cacheOpts := apt.CacheOptions{
		CacheDir:     paths.Cache,
		ForceRefresh: options.refresh || command == "channel fetch",
		DryRun:       options.dryRun,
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
	if options.dryRun {
		if _, statErr := os.Lstat(paths.Transaction); statErr == nil {
			return reportError(appError("transaction_failed", "a pending transaction must be recovered before a dry-run; rerun without --dry-run"))
		} else if !os.IsNotExist(statErr) {
			return reportError(appError("io_error", statErr.Error()))
		}
		if info, statErr := os.Lstat(paths.Lock); statErr == nil {
			if !info.Mode().IsRegular() {
				return reportError(appError("invalid_config", "lock path is not a regular file"))
			}
			unlock, err = acquireLock(paths.Lock)
			if err != nil {
				return reportError(appError("io_error", err.Error()))
			}
		} else if !os.IsNotExist(statErr) {
			return reportError(appError("io_error", statErr.Error()))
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
	db, err := loadDatabase(paths.Database)
	if err != nil {
		return reportError(err)
	}
	settings, err := loadSettingsWithOptions(paths, options.dryRun)
	if err != nil {
		return reportError(err)
	}
	if paths.SystemRoot && !options.dryRun {
		if err := migrateLegacyCommandLinks(paths, db, settings); err != nil {
			return reportError(err)
		}
	}
	if strings.HasPrefix(command, "env ") && profile == "" && command != "env install" && !options.dryRun {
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
		packages := []PackageTransactionItem{}
		var planSummary packageInstallPlan
		operationStarted := time.Now()
		resolvedAt := operationStarted
		resolutionElapsed := time.Duration(0)
		var progress *operationProgress
		stopActiveProgress = func() {
			if progress != nil {
				progress.finish()
				progress = nil
			}
		}
		installErr := envInstallManyForProfileWithProgressWithOptions(paths, args, profile, execOpts, func() {
			progress = startOperationProgress("Resolving")
			if progress == nil {
				fmt.Println(uvDim("Resolving dependencies..."))
			}
		}, func(resolved packageInstallPlan) {
			planSummary = resolved
			packages = resolved.Changes
			resolutionElapsed = time.Since(operationStarted)
			resolvedAt = time.Now()
		})
		if installErr != nil {
			if progress != nil {
				progress.finish()
			}
			return reportError(installErr)
		}
		if progress != nil {
			var result strings.Builder
			renderResolvedTo(&result, planSummary.ResolvedCount, resolutionElapsed)
			if len(packages) == 0 {
				renderInstallNoopTo(&result, planSummary)
			} else if options.dryRun {
				renderDryRunChangesTo(&result, packages)
			} else {
				renderPackageChangesTo(&result, packages, time.Since(resolvedAt))
			}
			if len(planSummary.HostDependencies) > 0 {
				fmt.Fprintf(&result, "%s %s\n", uvAccent("Dependencies provided by host:"), uvText(strings.Join(planSummary.HostDependencies, ", ")))
			}
			if options.dryRun {
				progress.finish()
				fmt.Print(result.String())
			} else {
				progress.completeWithOutput(result.String())
			}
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
		}
		if options.dryRun {
			fmt.Println(uvDim("[dry-run] No changes were made."))
		}
	case "env remove":
		name, version, _ := parseRemoveSpec(arg)
		if strings.EqualFold(version, "latest") {
			targetProfile, profileErr := loadEnvironmentSettingsWithOptions(paths, profile, options.dryRun)
			if profileErr != nil {
				return reportError(profileErr)
			}
			if installed, exists := packagesForProfile(db, targetProfile.ProfileName)[normalizePackageName(name)]; exists {
				version = installed.Version
			}
		}
		packages := []PackageTransactionItem{}
		operationStarted := time.Now()
		resolvedAt := operationStarted
		var progress *operationProgress
		stopActiveProgress = func() {
			if progress != nil {
				progress.finish()
				progress = nil
			}
		}
		removeErr := envRemoveManyForProfileWithProgressWithOptions(paths, args, profile, execOpts, func() {
			progress = startOperationProgress("Remove")
			if progress == nil {
				fmt.Println(uvDim("Checking dependent packages..."))
			}
		}, func(resolved []PackageTransactionItem) {
			packages = resolved
			resolvedAt = time.Now()
		})
		if progress != nil {
			if removeErr == nil {
				progress.complete()
			} else {
				progress.finish()
			}
		}
		if removeErr != nil {
			return reportError(removeErr)
		}
		fmt.Printf("%s %s\n", uvDim("Dependency check complete in"), uvText(formatOperationDuration(time.Since(operationStarted))))
		if len(packages) == 0 {
			if len(args) == 1 {
				fmt.Printf("%s %s from explicit profile requests; files remain referenced by a package dependency.\n", uvAccent("Removed"), uvPackageRef(name, version))
				if targetProfile, profileErr := loadEnvironmentSettingsWithOptions(paths, profile, options.dryRun); profileErr == nil {
					if why, whyErr := inspectPackageReverseDependencies(targetProfile, db, name); whyErr == nil && len(why.DeclaredBy) > 0 {
						fmt.Printf("  %s %s\n", uvAccent("Declared by:"), uvText(strings.Join(why.DeclaredBy, ", ")))
					}
				}
			} else {
				fmt.Printf("%s %s package requests; package files remain referenced by a package dependency.\n", uvAccent("Removed"), uvText(fmt.Sprintf("%d", len(args))))
			}
		} else if options.dryRun {
			renderDryRunChangesTo(os.Stdout, packages)
		} else {
			renderPackageChanges(packages, time.Since(resolvedAt))
		}
		if options.dryRun {
			fmt.Println(uvDim("[dry-run] No changes were made."))
		}
	case "env list":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, options.dryRun)
		if err != nil {
			return reportError(err)
		}
		db, err := loadDatabase(paths.Database)
		if err != nil {
			return reportError(err)
		}
		if err := ensureProfileClosure(paths, &db, targetProfile); err != nil {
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
		targetProfile, err := loadEnvironmentSettings(paths, profile)
		if err != nil {
			return reportError(err)
		}
		db, err := loadDatabase(paths.Database)
		if err != nil {
			return reportError(err)
		}
		if err := ensureProfileClosure(paths, &db, targetProfile); err != nil {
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
		updatePlan := envUpdatePlan{}
		operationStarted := time.Now()
		var progress *operationProgress
		stopActiveProgress = func() {
			if progress != nil {
				progress.finish()
				progress = nil
			}
		}
		updateErr := updateEnvironmentForProfileWithPlanWithOptions(paths, arg, profile, execOpts, func() {
			progress = startOperationProgress("Updates")
			if progress == nil {
				fmt.Println(uvDim("Resolving package updates in the current profile..."))
			}
		}, func(resolved envUpdatePlan) {
			updatePlan = resolved
		})
		if progress != nil {
			if updateErr == nil {
				progress.complete()
			} else {
				progress.finish()
			}
		}
		if updateErr != nil {
			return reportError(updateErr)
		}
		renderEnvironmentUpdateResult(updatePlan, time.Since(operationStarted))
		if options.dryRun {
			fmt.Println(uvDim("[dry-run] No changes were made."))
		}
	case "env shellenv":
		targetProfile, err := loadEnvironmentSettings(paths, profile)
		if err != nil {
			return reportError(err)
		}
		state, err := loadDatabase(paths.Database)
		if err != nil {
			return reportError(err)
		}
		script, err := renderProfileShellEnvironment(paths, targetProfile, state, arg)
		if err != nil {
			return reportError(err)
		}
		fmt.Print(script)
	case "env search":
		targetProfile, err := loadEnvironmentSettingsWithOptions(paths, profile, options.dryRun)
		if err != nil {
			return reportError(err)
		}
		var progress *operationProgress
		if !options.installed {
			progress = startOperationProgress("Searching")
		}
		results, err := searchRepositoryPackagesWithOptions(cliCtx, targetProfile, db, strings.Join(args, " "), options.installed, cacheOpts)
		if progress != nil {
			progress.finish()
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
		targetProfile, err := loadEnvironmentSettings(paths, profile)
		if err != nil {
			return reportError(err)
		}
		repoName, packageName, requestedVersion, _ := parseInstallSpec(arg)
		local := false
		if repoName == "" {
			if installed, ok := packagesForProfile(db, targetProfile.ProfileName)[normalizePackageName(packageName)]; ok {
				local = requestedVersion == "" || strings.EqualFold(requestedVersion, "latest") || versionsEqual(installed.Version, requestedVersion)
			}
		}
		var progress *operationProgress
		if !local {
			progress = startOperationProgress("Fetching")
		}
		info, err := inspectRepositoryPackageWithOptions(cliCtx, targetProfile, db, arg, cacheOpts)
		if progress != nil {
			progress.finish()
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
		targetProfile, err := loadEnvironmentSettings(paths, profile)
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
		targetProfile, err := loadEnvironmentSettings(paths, profile)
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
		targetProfile, err := loadEnvironmentSettings(paths, profile)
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
			return dispatchChannelCommand(command, args, settings, paths, options.keyring)
		case "profiles":
			if command == "profiles list" && options.jsonOutput {
				profiles, defaultProf, currentProf, err := listProfiles(paths)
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
			return dispatchProfileCommand(command, args, paths, execOpts)
		case "store", "system":
			if command == "system doctor" {
				return renderDoctorReport(collectDoctorReport(paths, db, settings))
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

func dispatchChannelCommand(command string, args []string, settings Settings, paths AppPaths, keyring string) int {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "channel install":
		if err := channelInstallManyWithKeyring(paths, args, keyring); err != nil {
			return reportError(err)
		}
		for _, repoURL := range args {
			renderActionSuccess("Added channel", deriveChannelName(repoURL), repoURL)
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
		for _, channel := range targets {
			progress := startOperationProgress("Checking channel")
			status, err := fetchChannelStatus(channel)
			if err == nil {
				progress.complete()
			} else {
				progress.finish()
			}
			if err != nil {
				return reportError(err)
			}
			renderChannelFetch(channel, status)
		}
	}
	return 0
}

func dispatchProfileCommand(command string, args []string, paths AppPaths, execOpts ExecutionOptions) int {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "profiles list":
		if err := renderProfiles(paths); err != nil {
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
				progress.finish()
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
		progress := startOperationProgress("Updates")
		if progress == nil {
			fmt.Printf("%s\n", uvDim("Resolving packages in profile "+profileDisplayName(arg)+"..."))
		}
		updateErr := updateProfileWithPlanWithOptions(paths, arg, true, execOpts, func(resolved packageUpdatePlan) {
			updatePlan = resolved
			resolutionElapsed = time.Since(operationStarted)
			resolvedAt = time.Now()
		})
		if updateErr == nil {
			progress.complete()
		} else {
			progress.finish()
		}
		if updateErr != nil {
			return reportError(updateErr)
		}
		renderResolved(updatePlan.ResolvedCount, resolutionElapsed)
		var updatedSettings Settings
		var err error
		if arg == "" {
			updatedSettings, err = loadDefaultSettingsWithOptions(paths, execOpts.DryRun)
		} else {
			updatedSettings, err = loadNamedSettingsWithOptions(paths, arg, execOpts.DryRun)
		}
		if err != nil {
			return reportError(err)
		}
		if len(updatedSettings.Enabled) == 0 {
			fmt.Printf("%s %s %s\n", uvDim("Profile"), profileDisplayName(arg), uvDim("has no enabled packages to update."))
		} else {
			renderUpdateResult(updatePlan, time.Since(resolvedAt))
		}
	}
	return 0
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
