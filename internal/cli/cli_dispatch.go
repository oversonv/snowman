package cli

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	repository "github.com/oversonv/snowman/internal/repository/spkg"
)

func dispatchChannelCommand(ctx context.Context, command string, args []string, settings Settings, paths AppPaths, keyring, channelName string, jsonOutput bool) int {
	return dispatchChannelCommandWithFlags(ctx, command, args, settings, paths, keyring, channelName, jsonOutput, false, false)
}

func dispatchChannelCommandWithFlags(ctx context.Context, command string, args []string, settings Settings, paths AppPaths, keyring, channelName string, jsonOutput bool, dryRun bool, force bool) int {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "channel install":
		added, overwritten, err := config.ChannelInstallManyWithForceDryRun(paths, args, keyring, channelName, force, dryRun)
		if err != nil {
			return reportError(ctx, err)
		}
		if dryRun {
			// Local validation only (no network/keyring fetch is
			// previewed); say so honestly.
			for _, channel := range added {
				renderActionSuccess("[dry-run] Would add channel", channel.Name, channel.URL)
			}
			for _, channel := range overwritten {
				renderActionSuccess("[dry-run] Would overwrite channel", channel.Name, channel.URL)
			}
			fmt.Println(uvDim("[dry-run] No changes were made. Channel URL/keyring reachability was not checked."))
			break
		}
		for _, channel := range append(append([]Channel{}, added...), overwritten...) {
			renderActionSuccess("Added channel", channel.Name, channel.URL)
		}
	case "channel remove":
		removed, err := config.ChannelRemoveManyWithOptions(paths, args, force, dryRun)
		if err != nil {
			return reportError(ctx, err)
		}
		if dryRun {
			for _, name := range removed {
				renderActionSuccess("[dry-run] Would remove channel", name, "")
			}
			fmt.Println(uvDim("[dry-run] No changes were made."))
			break
		}
		for _, name := range removed {
			renderActionSuccess("Removed channel", name, "")
		}
	case "channel list":
		if len(settings.Channels) == 0 {
			fmt.Println(uvDim("No package channels are configured."))
		}
		// Compact two-line form per channel: blue "Name:"/"Repo:"
		// labels (installer truecolor) + bright-white values, column
		// zero, no blank lines. Keyring stays available via --json.
		colored := uvColorsEnabled()
		printField := func(label, value string) {
			fmt.Printf("%s %s\n", styleUsage(label+":", colorUsageHeading, colored), styleUsage(value, colorUsageBright, colored))
		}
		for _, entry := range settings.Channels {
			printField("Name", entry.Name)
			printField("Repo", entry.URL)
		}
	case "channel fetch":
		targets := []Channel{}
		if arg == "" || strings.EqualFold(arg, "all") {
			targets = append(targets, settings.Channels...)
		} else {
			channel, ok := app.ChannelByName(settings, arg)
			if !ok {
				return reportError(ctx, appError("channel_not_found", arg))
			}
			targets = append(targets, channel)
		}
		type channelFetchJSON struct {
			Channel Channel                `json:"channel"`
			Status  ChannelStatus          `json:"status"`
			Error   *channelFetchErrorJSON `json:"error,omitempty"`
		}
		var successes, failures int
		jsonResults := make([]channelFetchJSON, 0, len(targets))
		for _, channel := range targets {
			fetchErr := channelFetchKeyringError(channel)
			var progress *operationProgress
			if !jsonOutput && fetchErr == nil {
				progress = startOperationProgress("Checking channel")
			}
			status := ChannelStatus{}
			if fetchErr == nil {
				status, fetchErr = app.FetchChannelStatus(ctx, channel)
			}
			if progress != nil {
				if fetchErr == nil {
					progress.complete()
				} else {
					progress.abort()
				}
			}
			result := channelFetchJSON{Channel: channel, Status: status}
			if fetchErr != nil {
				failures++
				fetchErr = channelFetchErrorWithContext(channel, fetchErr)
				if jsonOutput {
					result.Error = channelFetchErrorDetails(fetchErr)
				} else {
					renderChannelFetchFailure(ctx, channel, fetchErr, channelFetchKeyringErrorCorrection(fetchErr))
				}
			} else {
				successes++
			}
			if jsonOutput {
				jsonResults = append(jsonResults, result)
			} else if fetchErr == nil {
				renderChannelFetch(channel, status)
			}
		}
		if jsonOutput {
			if err := renderJSONOutput(jsonResults); err != nil {
				return reportError(ctx, err)
			}
		}
		if len(targets) > 1 && !jsonOutput {
			fmt.Printf("%s %s\n", uvSummaryLabel("Fetched:"), uvBright(fmt.Sprintf("%d succeeded, %d failed", successes, failures)))
		}
		if failures > 0 {
			return 1
		}
	}
	return 0
}

type channelFetchErrorJSON struct {
	Code     string `json:"code"`
	Headline string `json:"headline"`
	Detail   string `json:"detail"`
}

func channelFetchKeyringError(channel Channel) error {
	path := repository.ChannelKeyringPath(channel)
	if path == "" {
		return apperrors.New("repository_signature", fmt.Sprintf("channel %q: repository keyring %q is unavailable: no keyring path is configured", channel.Name, path))
	}
	if _, err := os.Stat(path); err != nil {
		return apperrors.New("repository_signature", fmt.Sprintf("channel %q: repository keyring %q is unavailable: %v", channel.Name, path, err))
	}
	return nil
}

func channelFetchKeyringErrorCorrection(err error) string {
	if appErr, ok := apperrors.As(err); ok && strings.Contains(appErr.Detail, "repository keyring") {
		return "install the channel keyring (re-run Snowman install, or use 'snowman channel install --keyring <path> ...')"
	}
	return ""
}

func channelFetchErrorWithContext(channel Channel, err error) error {
	if appErr, ok := apperrors.As(err); ok {
		if strings.Contains(appErr.Detail, fmt.Sprintf("channel %q", channel.Name)) {
			return err
		}
		return &apperrors.AppError{
			Code:   appErr.Code,
			Detail: fmt.Sprintf("channel %q: %s", channel.Name, appErr.Detail),
			Cause:  appErr.Cause,
		}
	}
	return &apperrors.AppError{
		Code:   apperrors.CodeInternalError,
		Detail: fmt.Sprintf("channel %q: %v", channel.Name, err),
		Cause:  err,
	}
}

func channelFetchErrorDetails(err error) *channelFetchErrorJSON {
	appErr, ok := apperrors.As(err)
	if !ok {
		appErr = &apperrors.AppError{Code: apperrors.CodeInternalError, Detail: err.Error()}
	}
	return &channelFetchErrorJSON{
		Code:     appErr.Code,
		Headline: appErr.Headline(),
		Detail:   appErr.Detail,
	}
}

func renderChannelFetchFailure(ctx context.Context, channel Channel, err error, correction string) {
	colored := uvColorsEnabled()
	fmt.Println(styleUsage("Channel: "+channel.Name, colorUsageHeading, colored))
	if channel.URL != "" {
		fmt.Printf("  %s %s\n", styleUsage("URL:", colorUsageHeading, colored), styleUsage(channel.URL, colorUsageBright, colored))
	}
	reportErrorWithCorrection(ctx, err, correction)
}

func dispatchProfileCommand(ctx context.Context, command string, args []string, paths AppPaths, db Database, settings Settings, execOpts app.ExecutionOptions, readOnly bool, gc bool) int {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "profiles list":
		if err := renderProfiles(paths, readOnly); err != nil {
			return reportError(ctx, err)
		}
	case "profiles install":
		if execOpts.DryRun {
			filename, filenameErr := config.ProfileFilename(arg)
			if filenameErr != nil {
				return reportError(ctx, filenameErr)
			}
			profilePath, pathErr := config.ProfilePath(paths, filename)
			if pathErr != nil {
				return reportError(ctx, pathErr)
			}
			if _, statErr := os.Lstat(profilePath); statErr == nil {
				return reportError(ctx, appError("profile_exists", arg))
			} else if !os.IsNotExist(statErr) {
				return reportError(ctx, appError("io_error", statErr.Error()))
			}
			renderActionSuccess("[dry-run] Would create profile", arg, "")
			fmt.Println(uvDim("[dry-run] No changes were made."))
			break
		}
		if err := app.InstallProfile(paths, arg); err != nil {
			return reportError(ctx, err)
		}
		renderActionSuccess("Created profile", arg, "")
	case "profiles remove":
		if execOpts.DryRun {
			generations, _, genErr := config.ListProfileGenerations(paths, arg)
			if genErr != nil {
				return reportError(ctx, genErr)
			}
			renderActionSuccess("[dry-run] Would remove profile", arg, fmt.Sprintf("%d generations", len(generations)))
			fmt.Println(uvDim("[dry-run] No changes were made."))
			break
		}
		if confirmErr := confirmProfileRemoval(execOpts); confirmErr != nil {
			if strings.Contains(confirmErr.Error(), "non-interactive") {
				return reportErrorWithCorrection(ctx, confirmErr, "run with -y to confirm")
			}
			return reportError(ctx, confirmErr)
		}
		if err := app.RemoveProfile(paths, arg); err != nil {
			return reportError(ctx, err)
		}
		renderActionSuccess("Removed profile", arg, "")
	case "profiles default":
		if execOpts.DryRun {
			if _, loadErr := config.LoadNamedSettingsWithOptions(paths, arg, true); loadErr != nil {
				return reportError(ctx, loadErr)
			}
			renderActionSuccess("[dry-run] Would set default profile", arg, "")
			fmt.Println(uvDim("[dry-run] No changes were made."))
			break
		}
		if err := config.SetDefaultProfile(paths, arg); err != nil {
			return reportError(ctx, err)
		}
		renderActionSuccess("Set default profile", arg, "")
	case "profiles prune":
		keep := 5
		if len(args) > 1 {
			parsedKeep, parseErr := strconv.Atoi(args[1])
			if parseErr != nil || parsedKeep < 1 {
				return reportError(ctx, appError("invalid_args", "generation retention count must be at least one"))
			}
			keep = parsedKeep
		}
		if execOpts.DryRun {
			generations, current, err := config.ListProfileGenerations(paths, arg)
			if err != nil {
				return reportError(ctx, err)
			}
			wouldRemove := app.CountPrunableGenerations(generations, current, keep)
			fmt.Printf("%s %d profile generations; %d remain with current retained.\n", uvSummaryLabel("Would prune"), wouldRemove, len(generations)-wouldRemove)
			if gc {
				gcReport, err := app.CollectStoreGC(paths, db, true)
				if err != nil {
					return reportError(ctx, err)
				}
				renderStoreGCReport(gcReport)
			}
			return 0
		}
		removed, err := app.PruneProfileGenerations(paths, arg, keep)
		if err != nil {
			return reportError(ctx, err)
		}
		remaining, _, err := config.ListProfileGenerations(paths, arg)
		if err != nil {
			return reportError(ctx, err)
		}
		if gc {
			fmt.Printf("%s %d profile generations; %d remain with current retained.\n", uvSummaryLabel("Pruned"), removed, len(remaining))
			// Same confirmation as store gc (audit W2): preview the
			// reclaimable set, then confirm before collecting. -y
			// skips; non-interactive without -y refuses the GC half
			// (the prune itself has already been applied above).
			preview, previewErr := app.CollectStoreGC(paths, db, true)
			if previewErr != nil {
				return reportError(ctx, previewErr)
			}
			if confirmErr := confirmStoreGCRequired(preview, execOpts); confirmErr != nil {
				if strings.Contains(confirmErr.Error(), "non-interactive") {
					return reportErrorWithCorrection(ctx, confirmErr, "run with -y to confirm")
				}
				return reportError(ctx, confirmErr)
			}
			gcReport, err := app.CollectStoreGC(paths, db, execOpts.DryRun)
			if err != nil {
				return reportError(ctx, err)
			}
			renderStoreGCReport(gcReport)
		} else {
			fmt.Printf("%s %d profile generations; %d remain with current retained. Run %s to reclaim unreferenced Store files.\n", uvSummaryLabel("Pruned"), removed, len(remaining), uvBright("snowman store gc"))
		}
	case "profiles show":
		selector := ""
		if len(args) > 1 {
			selector = args[1]
		}
		generation, err := resolveProfileGenerationForShow(paths, arg, selector)
		if err != nil {
			return reportError(ctx, err)
		}
		_, current, err := config.ListProfileGenerations(paths, arg)
		if err != nil {
			return reportError(ctx, err)
		}
		renderProfileGeneration(generation, generation.ID == current, debugLoggerFromContext(ctx) != nil)
	case "profiles diff":
		selectorA, selectorB := "", ""
		if len(args) > 1 {
			selectorA = args[1]
		}
		if len(args) > 2 {
			selectorB = args[2]
		}
		diff, err := app.DiffProfileGenerations(paths, arg, selectorA, selectorB)
		if err != nil {
			return reportError(ctx, err)
		}
		renderProfileGenerationDiff(diff)
	case "profiles clone":
		dst := args[1]
		if execOpts.DryRun {
			if err := app.PreviewCloneProfileDeclaration(paths, arg, dst); err != nil {
				return reportError(ctx, err)
			}
			renderActionSuccess("[dry-run] Would copy profile declaration", arg+" -> "+dst, "")
			fmt.Println(uvDim("[dry-run] No changes were made."))
			break
		}
		if err := app.CloneProfileDeclaration(paths, arg, dst); err != nil {
			return reportError(ctx, err)
		}
		renderActionSuccess("Cloned profile", arg+" -> "+dst, "")
	case "profiles edit":
		changed, err := app.EditProfileWithEditor(ctx, paths, arg, os.Getenv("EDITOR"), os.Stdin, os.Stdout, os.Stderr)
		if err != nil {
			return reportError(ctx, err)
		}
		renderActionSuccess("Edited profile", arg, "")
		if changed {
			fmt.Printf("%s %s %s\n", uvDim("Profile"), uvBright(arg), uvDim("changed; run 'profiles update "+arg+"' to apply."))
		}
	case "profiles generations":
		if err := renderProfileGenerations(paths, arg); err != nil {
			return reportError(ctx, err)
		}
	case "profiles rollback":
		genID := ""
		if len(args) > 1 {
			genID = args[1]
		}
		if execOpts.DryRun {
			generations, currentID, genErr := config.ListProfileGenerations(paths, arg)
			if genErr != nil {
				return reportError(ctx, genErr)
			}
			target, resolveErr := config.ResolveGenerationSelector(generations, currentID, genID, config.GenerationSelectorPrevious)
			if resolveErr != nil {
				return reportError(ctx, resolveErr)
			}
			for _, artifactID := range target.Closure {
				if _, ok := db.Artifacts[artifactID]; !ok {
					return reportError(ctx, appError("invalid_database", "generation references a missing Store artifact: "+artifactID))
				}
			}
			renderActionSuccess("[dry-run] Would restore profile", arg, "to generation "+target.ID)
			fmt.Println(uvDim("[dry-run] No changes were made."))
			break
		}
		var changes []PackageTransactionItem
		var progress *operationProgress
		operationStarted := time.Now()
		err := app.RollbackProfileWithPlan(paths, arg, genID, func(resolved []PackageTransactionItem) {
			changes = resolved
			if progress != nil {
				return
			}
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
			return reportError(ctx, err)
		}
		targetLabel := "to previous generation"
		if genID != "" {
			targetLabel = "to generation " + genID
		}
		if len(changes) == 0 {
			renderActionSuccess("Restored profile", arg, targetLabel+" (no package changes)")
		} else {
			renderRollbackPackageChanges(changes, time.Since(operationStarted))
			renderActionSuccess("Restored profile", arg, targetLabel)
		}
	case "profiles use":
		if execOpts.DryRun {
			if _, loadErr := config.LoadNamedSettingsWithOptions(paths, arg, true); loadErr != nil {
				return reportError(ctx, loadErr)
			}
			renderActionSuccess("[dry-run] Would load profile", arg, "")
			fmt.Println(uvDim("[dry-run] No changes were made."))
			break
		}
		if err := app.UseProfile(paths, arg); err != nil {
			return reportError(ctx, err)
		}
		renderActionSuccess("Loaded profile", arg, "")
	case "profiles update":
		updatePlan := app.PackageUpdatePlan{}
		operationStarted := time.Now()
		resolvedAt := operationStarted
		resolutionElapsed := time.Duration(0)
		var progress *operationProgress
		execOpts.OnResolveStart = func() {
			if progress != nil {
				return
			}
			title := fmt.Sprintf("Using profile %s", profileDisplayName(arg))
			progress = startLiveScreen("Updates", title)
			if progress != nil {
				progress.setResolving("Resolving packages in profile " + profileDisplayName(arg) + "...")
			} else {
				fmt.Printf("%s\n", uvDim("Resolving packages in profile "+profileDisplayName(arg)+"..."))
			}
		}
		execOpts.OnResolveStep = func(name, version string) {
			if progress != nil {
				progress.setResolving(name + "#" + version)
			}
		}
		execOpts.OnDownloadStart = func(items []app.DownloadProgressItem) {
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
		// PERF-11: load the target profile settings once here and pass
		// them with the Bootstrap active settings + DB snapshot. The
		// target is the default profile when arg is empty (not
		// necessarily the active one), so it cannot reuse settings.
		var targetSettings Settings
		var targetErr error
		if arg == "" {
			targetSettings, targetErr = config.LoadDefaultSettingsWithOptions(paths, execOpts.DryRun)
		} else {
			targetSettings, targetErr = config.LoadNamedSettingsWithOptions(paths, arg, execOpts.DryRun)
		}
		if targetErr != nil {
			return reportError(ctx, targetErr)
		}
		updateErr := app.UpdateProfileLoaded(paths, true, execOpts, func(resolved app.PackageUpdatePlan) {
			updatePlan = resolved
			resolutionElapsed = time.Since(operationStarted)
			resolvedAt = time.Now()
			if progress != nil {
				var buf strings.Builder
				renderResolvedTo(&buf, resolved.ResolvedCount, resolutionElapsed)
				progress.addLog(strings.TrimSuffix(buf.String(), "\n"))
			}
		}, targetSettings, settings, db)
		if updateErr != nil {
			if progress != nil {
				progress.abort()
			}
			return reportError(ctx, updateErr)
		}
		// Intentionally reload target settings AFTER the update: this
		// reads post-mutation Enabled state to report whether the
		// profile has enabled packages (PERF-11 census: legitimate).
		var updatedSettings Settings
		var err error
		if arg == "" {
			updatedSettings, err = config.LoadDefaultSettingsWithOptions(paths, execOpts.DryRun)
		} else {
			updatedSettings, err = config.LoadNamedSettingsWithOptions(paths, arg, execOpts.DryRun)
		}
		if err != nil {
			if progress != nil {
				progress.abort()
			}
			return reportError(ctx, err)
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

func resolveProfileGenerationForShow(paths AppPaths, name, selector string) (ProfileGeneration, error) {
	generations, current, err := config.ListProfileGenerations(paths, name)
	if err != nil {
		return ProfileGeneration{}, err
	}
	// Empty selector means the current generation for `profiles show`
	// (rollback uses GenerationSelectorPrevious; see config).
	return config.ResolveGenerationSelector(generations, current, selector, config.GenerationSelectorCurrent)
}

func renderProfileGeneration(generation ProfileGeneration, current, showHashes bool) {
	marker := ""
	if current {
		marker = " (current)"
	}
	// Canonical field lines: heading-color labels, bright values,
	// column zero. Enabled entries are package refs (uvPackageRef
	// for two-part name#version; qualified three-part refs verbatim
	// bright via formatPackageRefList).
	fmt.Printf("%s %s%s\n", uvHeading("Generation:"), uvBright(generation.ID), styleUsage(marker, colorUsageGray, uvColorsEnabled()))
	fmt.Printf("%s %s\n", uvHeading("Created:"), uvBright(generation.CreatedAt.UTC().Format("2006-01-02 15:04:05 MST")))
	fmt.Println(uvHeading("Enabled:"))
	if len(generation.Enabled) == 0 {
		fmt.Println(uvDim("(none)"))
	}
	for _, name := range generation.Enabled {
		fmt.Println(formatPackageRefList([]string{name}))
	}
	fmt.Println(uvHeading("Closure:"))
	printSortedGenerationMap(generation.Closure, showHashes)
	fmt.Println(uvHeading("Frozen:"))
	printSortedGenerationMap(generation.Frozen, showHashes)
}

func diffChangeMarker(marker string) string {
	if !uvColorsEnabled() {
		return marker
	}
	color := colorUsageBright
	if marker == "-" {
		color = colorErrorPrefix
	}
	return fmt.Sprintf("\033[%sm%s%s", color, marker, colorResetFg)
}

func renderProfileGenerationDiff(diff app.ProfileGenerationDiff) {
	enabledDiff := len(diff.EnabledAdded) > 0 || len(diff.EnabledRemoved) > 0 || len(diff.EnabledChanged) > 0
	if len(diff.Added) == 0 && len(diff.Removed) == 0 && len(diff.Changed) == 0 && !enabledDiff {
		fmt.Printf("%s between generation %s and %s (%d unchanged).\n", uvDim("No differences"), uvBright(diff.From), uvBright(diff.To), diff.Unchanged)
		return
	}
	fmt.Printf("%s %s -> %s\n", uvHeading("Generation diff:"), uvBright(diff.From), uvBright(diff.To))
	for _, pkg := range diff.Added {
		fmt.Println(uvPackageChange("Install", InstalledPackage{Name: pkg.Name, Version: pkg.Version}))
	}
	for _, pkg := range diff.Removed {
		fmt.Println(uvPackageChange("Remove", InstalledPackage{Name: pkg.Name, Version: pkg.Version}))
	}
	for _, pkg := range diff.Changed {
		fmt.Printf(" %s %s -> %s\n", diffChangeMarker("~"), uvPackageRef(pkg.Name, pkg.OldVersion), uvPackageRef(pkg.Name, pkg.NewVersion))
	}
	if enabledDiff {
		fmt.Println(uvHeading("Enabled:"))
		// Enabled refs verbatim bright (qualified three-part refs
		// stay intact; two-part refs via uvPackageRef).
		for _, change := range diff.EnabledChanged {
			fmt.Printf(" %s %s -> %s\n", diffChangeMarker("~"), formatPackageRefList([]string{change.Old}), formatPackageRefList([]string{change.New}))
		}
		for _, entry := range diff.EnabledAdded {
			fmt.Printf(" %s %s\n", diffChangeMarker("+"), formatPackageRefList([]string{entry}))
		}
		for _, entry := range diff.EnabledRemoved {
			fmt.Printf(" %s %s\n", diffChangeMarker("-"), formatPackageRefList([]string{entry}))
		}
	}
	summary := fmt.Sprintf("%d added, %d removed, %d changed, %d unchanged", len(diff.Added), len(diff.Removed), len(diff.Changed), diff.Unchanged)
	if enabledDiff {
		summary += fmt.Sprintf("; enabled: %d added, %d removed, %d changed", len(diff.EnabledAdded), len(diff.EnabledRemoved), len(diff.EnabledChanged))
	}
	fmt.Printf("%s %s\n", uvHeading("Summary:"), uvBright(summary))
}

func printSortedGenerationMap(values map[string]string, showHashes bool) {
	if len(values) == 0 {
		fmt.Println(uvDim("(none)"))
		return
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	colored := uvColorsEnabled()
	for _, name := range names {
		if showHashes {
			// Column zero: bright name, gray " -> value".
			fmt.Printf("%s -> %s\n", styleUsage(name, colorUsageBright, colored), styleUsage(values[name], colorUsageGray, colored))
		} else {
			fmt.Println(styleUsage(name, colorUsageBright, colored))
		}
	}
}

func dispatchGroupCommand(ctx context.Context, group, command, arg string, args []string, paths AppPaths, db Database, settings Settings, options cliOptions, execOpts app.ExecutionOptions, readOnly bool) int {
	switch group {
	case "channel":
		if command == "channel list" && options.jsonOutput {
			if err := renderJSONOutput(settings.Channels); err != nil {
				return reportError(ctx, err)
			}
			return 0
		}
		return dispatchChannelCommandWithFlags(ctx, command, args, settings, paths, options.keyring, options.channelName, options.jsonOutput, options.dryRun, options.force)
	case "profiles":
		if command == "profiles list" && options.jsonOutput {
			profiles, defaultProf, currentProf, err := config.ListProfilesWithOptions(paths, readOnly)
			if err != nil {
				return reportError(ctx, err)
			}
			// JSON emits profile names, matching the text renderer;
			// ListProfilesWithOptions returns "*.toml" filenames.
			names := make([]string, len(profiles))
			for i, filename := range profiles {
				names[i] = strings.TrimSuffix(filename, ".toml")
			}
			// Additive field (existing shape otherwise unchanged):
			// bare names with orphaned generations (generations dir
			// present, declaration file gone), matching the text
			// renderer's "(orphaned generations)" marker. Always
			// emitted (empty array when none) so consumers need not
			// probe for key presence.
			orphans, orphanErr := config.ListOrphanGenerationProfileNames(paths)
			if orphanErr != nil {
				return reportError(ctx, orphanErr)
			}
			if err := renderJSONOutput(struct {
				Profiles         []string `json:"profiles"`
				Current          string   `json:"current"`
				Default          string   `json:"default"`
				OrphanedProfiles []string `json:"orphaned_profiles"`
			}{Profiles: names, Current: strings.TrimSuffix(currentProf, ".toml"), Default: strings.TrimSuffix(defaultProf, ".toml"), OrphanedProfiles: orphans}); err != nil {
				return reportError(ctx, err)
			}
			return 0
		}
		if command == "profiles generations" && options.jsonOutput {
			gens, currentGen, err := config.ListProfileGenerations(paths, arg)
			if err != nil {
				return reportError(ctx, err)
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
				return reportError(ctx, err)
			}
			return 0
		}
		if command == "profiles diff" && options.jsonOutput {
			selectorA, selectorB := "", ""
			if len(args) > 1 {
				selectorA = args[1]
			}
			if len(args) > 2 {
				selectorB = args[2]
			}
			diff, err := app.DiffProfileGenerations(paths, arg, selectorA, selectorB)
			if err != nil {
				return reportError(ctx, err)
			}
			if err := renderJSONOutput(diff); err != nil {
				return reportError(ctx, err)
			}
			return 0
		}
		if command == "profiles show" && options.jsonOutput {
			selector := ""
			if len(args) > 1 {
				selector = args[1]
			}
			generation, err := resolveProfileGenerationForShow(paths, arg, selector)
			if err != nil {
				return reportError(ctx, err)
			}
			if err := renderJSONOutput(generation); err != nil {
				return reportError(ctx, err)
			}
			return 0
		}
		return dispatchProfileCommand(ctx, command, args, paths, db, settings, execOpts, readOnly, options.gc)
	case "store", "system":
		if command == "system self-update" {
			if arg != "" && arg != "--check" {
				return reportError(ctx, appError("invalid_args", "self-update accepts only --check"))
			}
			// Human mode uses the unified installer UI (same
			// primitives/wording as install.sh); JSON stays silent.
			var ui *installerUI
			if !options.jsonOutput {
				ui = newInstallerUI(os.Stdout)
				ui.Begin()
			}
			report, err := runSelfUpdateUI(ctx, arg == "--check" || options.checkOnly, options.dryRun, ui)
			if ui != nil {
				ui.End()
			}
			if err != nil {
				return reportError(ctx, err)
			}
			if options.jsonOutput {
				if err := renderJSONOutput(report); err != nil {
					return reportError(ctx, err)
				}
				return 0
			}
			if report.InstalledPath != "" {
				ui.PrintReady()
			} else if report.UpdateAvail {
				fmt.Fprintf(os.Stdout, "%s %s (run without --check to install)\n", uvHeading("update available:"), uvBright(report.Latest))
			} else {
				fmt.Fprintln(os.Stdout, uvDim("already up to date"))
			}
			return 0
		}
		if command == "system spkg-key" {
			// Contract-dispatched like every other command (audit
			// D6): gating/bootstrap happened in runCLI; the keyring
			// path derives from the fetched home as before.
			home, homeErr := platform.FetchHome()
			if homeErr != nil {
				return reportError(ctx, appError("io_error", homeErr.Error()))
			}
			keyring, keyErr := spkgKeyringPathForHome(home)
			if keyErr != nil {
				return reportError(ctx, appError("invalid_config", keyErr.Error()))
			}
			return runSpkgKeyCommand(ctx, keyring)
		}
		if command == "system doctor" {
			report := app.CollectDoctorReport(paths, db, settings)
			if options.jsonOutput {
				if err := renderJSONOutput(report); err != nil {
					return reportError(ctx, err)
				}
				if report.Failures > 0 {
					return 1
				}
				return 0
			}
			return renderDoctorReport(report)
		}
		if !options.dryRun {
			preview, previewErr := app.CollectStoreGC(paths, db, true)
			if previewErr != nil {
				return reportError(ctx, previewErr)
			}
			if confirmErr := confirmStoreGC(preview, execOpts); confirmErr != nil {
				return reportError(ctx, confirmErr)
			}
		}
		gcReport, err := app.CollectStoreGC(paths, db, options.dryRun)
		if err != nil {
			return reportError(ctx, err)
		}
		renderStoreGCReport(gcReport)
	}
	return 0
}
