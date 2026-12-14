package cli

import (
	"context"
	"fmt"
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/repository/apt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

func dispatchChannelCommand(ctx context.Context, command string, args []string, settings Settings, paths AppPaths, keyring, channelName string, jsonOutput bool) int {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "channel install":
		if err := config.ChannelInstallManyWithOptions(paths, args, keyring, channelName); err != nil {
			return reportError(ctx, err)
		}
		for _, repoURL := range args {
			name := strings.TrimSpace(channelName)
			if name == "" {
				name = config.DeriveChannelName(repoURL)
			}
			renderActionSuccess("Added channel", name, repoURL)
		}
	case "channel remove":
		if err := config.ChannelRemoveMany(paths, args); err != nil {
			return reportError(ctx, err)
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
			channel, ok := apt.RepositoryChannel(settings, arg)
			if !ok {
				return reportError(ctx, appError("channel_not_found", arg))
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
			status, err := apt.FetchChannelStatus(ctx, channel)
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
			if jsonOutput {
				jsonResults = append(jsonResults, channelFetchJSON{Channel: channel, Status: status})
			} else {
				renderChannelFetch(channel, status)
			}
		}
		if jsonOutput {
			if err := renderJSONOutput(jsonResults); err != nil {
				return reportError(ctx, err)
			}
		}
	}
	return 0
}

func dispatchProfileCommand(ctx context.Context, command string, args []string, paths AppPaths, db Database, execOpts app.ExecutionOptions, readOnly bool, gc bool) int {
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
		if err := config.InstallProfile(paths, arg); err != nil {
			return reportError(ctx, err)
		}
		renderActionSuccess("Created profile", arg, "")
	case "profiles remove":
		if err := config.RemoveProfile(paths, arg); err != nil {
			return reportError(ctx, err)
		}
		renderActionSuccess("Removed profile", arg, "")
	case "profiles default":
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
			wouldRemove := countPrunableGenerations(generations, current, keep)
			fmt.Printf("%s %d profile generations; %d remain with current retained.\n", uvAccent("Would prune"), wouldRemove, len(generations)-wouldRemove)
			if gc {
				gcReport, err := app.CollectStoreGC(paths, db, true)
				if err != nil {
					return reportError(ctx, err)
				}
				renderStoreGCReport(gcReport)
			}
			return 0
		}
		removed, err := config.PruneProfileGenerations(paths, arg, keep)
		if err != nil {
			return reportError(ctx, err)
		}
		remaining, _, err := config.ListProfileGenerations(paths, arg)
		if err != nil {
			return reportError(ctx, err)
		}
		if gc {
			fmt.Printf("%s %d profile generations; %d remain with current retained.\n", uvAccent("Pruned"), removed, len(remaining))
			gcReport, err := app.CollectStoreGC(paths, db, execOpts.DryRun)
			if err != nil {
				return reportError(ctx, err)
			}
			renderStoreGCReport(gcReport)
		} else {
			fmt.Printf("%s %d profile generations; %d remain with current retained. Run %s to reclaim unreferenced Store files.\n", uvAccent("Pruned"), removed, len(remaining), uvAccent("snowman store gc"))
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
		renderProfileGeneration(generation, generation.ID == current)
	case "profiles generations":
		if err := renderProfileGenerations(paths, arg); err != nil {
			return reportError(ctx, err)
		}
	case "profiles rollback":
		genID := ""
		if len(args) > 1 {
			genID = args[1]
		}
		var changes []PackageTransactionItem
		var progress *operationProgress
		operationStarted := time.Now()
		err := config.RollbackProfileWithPlan(paths, arg, genID, func(resolved []PackageTransactionItem) {
			changes = resolved
			progress = startOperationProgress("Updates")
			if progress == nil {
				fmt.Printf("%s\n", uvDim("Restoring profile generation..."))
			}
		}, app.CommitConfigPlan, app.ConfigPlanChanges)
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
			renderPackageChanges(changes, time.Since(operationStarted))
			renderActionSuccess("Restored profile", arg, targetLabel)
		}
	case "profiles use", "profiles switch":
		if err := config.UseProfile(paths, arg, app.CommitConfigPlan); err != nil {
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
		updateErr := app.UpdateProfileWithPlanWithOptions(paths, arg, true, execOpts, func(resolved app.PackageUpdatePlan) {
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
			return reportError(ctx, updateErr)
		}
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

// resolveProfileGenerationSelector resolves a `profiles show` selector
// against the chronological generation list: empty means the current
// generation, a canonical positive number is a 1-based chronological
// index, and anything else must be an exact generation ID. This duplicates
// the minimal logic of the unexported config.resolveGenerationSelector
// (whose empty selector instead means "previous generation" for rollback),
// because that helper is not exported to this package.
func resolveProfileGenerationSelector(generations []ProfileGeneration, current, selector string) (ProfileGeneration, error) {
	if selector == "" {
		for _, generation := range generations {
			if generation.ID == current && current != "" {
				return generation, nil
			}
		}
		return ProfileGeneration{}, appError("invalid_database", "current profile generation is missing")
	}
	if number, err := strconv.Atoi(selector); err == nil && number > 0 && strconv.Itoa(number) == selector {
		if number > len(generations) {
			return ProfileGeneration{}, appError("profile_not_found", "generation "+selector)
		}
		return generations[number-1], nil
	}
	for _, generation := range generations {
		if generation.ID == selector {
			return generation, nil
		}
	}
	return ProfileGeneration{}, appError("profile_not_found", "generation "+selector)
}

func resolveProfileGenerationForShow(paths AppPaths, name, selector string) (ProfileGeneration, error) {
	generations, current, err := config.ListProfileGenerations(paths, name)
	if err != nil {
		return ProfileGeneration{}, err
	}
	return resolveProfileGenerationSelector(generations, current, selector)
}

// countPrunableGenerations mirrors the retention rule in
// config.PruneProfileGenerations (current always retained, then newest
// first up to keep) so a dry-run prune can report without mutating.
func countPrunableGenerations(generations []ProfileGeneration, current string, keep int) int {
	retain := map[string]bool{current: true}
	for i := len(generations) - 1; i >= 0 && len(retain) < keep; i-- {
		retain[generations[i].ID] = true
	}
	count := 0
	for _, generation := range generations {
		if !retain[generation.ID] {
			count++
		}
	}
	return count
}

func renderProfileGeneration(generation ProfileGeneration, current bool) {
	marker := ""
	if current {
		marker = " (current)"
	}
	fmt.Printf("%s %s%s\n", uvAccent("Generation:"), uvBold(generation.ID), uvAccent(marker))
	fmt.Printf("%s %s\n", uvDim("Created:"), uvText(generation.CreatedAt.UTC().Format("2006-01-02 15:04:05 MST")))
	fmt.Printf("%s\n", uvDim("Enabled:"))
	if len(generation.Enabled) == 0 {
		fmt.Printf("  %s\n", uvDim("(none)"))
	}
	for _, name := range generation.Enabled {
		fmt.Printf("  %s\n", uvText(name))
	}
	fmt.Printf("%s\n", uvDim("Closure:"))
	printSortedGenerationMap(generation.Closure)
	fmt.Printf("%s\n", uvDim("Frozen:"))
	printSortedGenerationMap(generation.Frozen)
}

func printSortedGenerationMap(values map[string]string) {
	if len(values) == 0 {
		fmt.Printf("  %s\n", uvDim("(none)"))
		return
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Printf("  %s -> %s\n", uvText(name), uvText(values[name]))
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
		return dispatchChannelCommand(ctx, command, args, settings, paths, options.keyring, options.channelName, options.jsonOutput)
	case "profiles":
		if command == "profiles list" && options.jsonOutput {
			profiles, defaultProf, currentProf, err := config.ListProfilesWithOptions(paths, readOnly)
			if err != nil {
				return reportError(ctx, err)
			}
			if err := renderJSONOutput(struct {
				Profiles []string `json:"profiles"`
				Current  string   `json:"current"`
				Default  string   `json:"default"`
			}{Profiles: profiles, Current: currentProf, Default: defaultProf}); err != nil {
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
		return dispatchProfileCommand(ctx, command, args, paths, db, execOpts, readOnly, options.gc)
	case "store", "system":
		if command == "system self-update" {
			if arg != "" && arg != "--check" {
				return reportError(ctx, appError("invalid_args", "self-update accepts only --check"))
			}
			report, err := runSelfUpdate(ctx, arg == "--check" || options.checkOnly, options.dryRun)
			if err != nil {
				return reportError(ctx, err)
			}
			if options.jsonOutput {
				if err := renderJSONOutput(report); err != nil {
					return reportError(ctx, err)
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
