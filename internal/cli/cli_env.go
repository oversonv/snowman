package cli

import (
	"context"
	"fmt"
	"github.com/oversonv/snowman/internal/store"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/repository/apt"
	versionpkg "github.com/oversonv/snowman/internal/version"
)

// installedPackageJSON re-exposes the computed Frozen flag in JSON output.
// The InstalledPackage.Frozen field itself is not persisted (json:"-")
// because frozen state is per-profile and canonical in
// Database.ProfileFrozen; PackagesForProfile computes it on read.
type installedPackageJSON struct {
	InstalledPackage
	Frozen bool `json:"frozen"`
}

func dispatchEnvCommand(command, arg, action string, args []string, paths AppPaths, db Database, settings Settings, profile string, readOnly bool, options cliOptions, execOpts app.ExecutionOptions, cacheOpts apt.CacheOptions, cliCtx context.Context, stopActiveProgress *func()) int {
	switch command {
	case "env install":
		// All package specifications were parsed above, before disk or network
		// access. Configured-channel lookup is a separate semantic check.
		for _, spec := range args {
			repoName, _, _, _ := versionpkg.ParseInstallSpec(spec)
			if _, exists := apt.RepositoryChannel(settings, repoName); !exists {
				return reportError(cliCtx, appError("channel_not_found", repoName))
			}
		}
		packages := []PackageTransactionItem{}
		var planSummary app.PackageInstallPlan
		operationStarted := time.Now()
		resolvedAt := operationStarted
		installStarted := operationStarted
		resolutionElapsed := time.Duration(0)
		var progress *operationProgress
		*stopActiveProgress = func() {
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
		installErr := app.EnvInstallManyForProfileWithProgressWithOptions(paths, args, profile, execOpts, nil, func(resolved app.PackageInstallPlan) {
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
			return reportError(cliCtx, installErr)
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
		name, version, _ := versionpkg.ParseRemoveSpec(arg)
		if targetProfile, profileErr := config.LoadEnvironmentSettingsWithOptions(paths, profile, options.dryRun); profileErr == nil {
			profilePkgs := store.PackagesForProfile(db, targetProfile.ProfileName)
			for idx, spec := range resolvedArgs {
				rName, rVer, rErr := versionpkg.ParseRemoveSpec(spec)
				if rErr == nil && strings.EqualFold(rVer, "latest") {
					if installed, exists := profilePkgs[versionpkg.NormalizePackageName(rName)]; exists {
						resolvedArgs[idx] = versionpkg.FormatPackageVersion(rName, installed.Version)
						if idx == 0 {
							version = installed.Version
						}
					}
				}
			}
		} else {
			return reportError(cliCtx, profileErr)
		}
		packages := []PackageTransactionItem{}
		operationStarted := time.Now()
		resolvedAt := operationStarted
		var progress *operationProgress
		*stopActiveProgress = func() {
			if progress != nil {
				progress.pause()
			}
		}
		removeErr := app.EnvRemoveManyForProfileWithProgressWithOptions(paths, resolvedArgs, profile, execOpts, func() {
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
			return reportError(cliCtx, removeErr)
		}
		var removeOut strings.Builder
		if progress == nil {
			fmt.Fprintf(&removeOut, "%s\n", uvDim("Dependency check complete in "+formatOperationDuration(time.Since(operationStarted))))
		}
		if len(packages) == 0 {
			if len(args) == 1 {
				fmt.Fprintf(&removeOut, "%s %s from explicit profile requests; files remain referenced by a package dependency.\n", uvAccent("Removed"), uvPackageRef(name, version))
				if targetProfile, profileErr := config.LoadEnvironmentSettingsWithOptions(paths, profile, options.dryRun); profileErr == nil {
					if why, whyErr := app.InspectPackageReverseDependencies(targetProfile, db, name); whyErr == nil && len(why.DeclaredBy) > 0 {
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
		targetProfile, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		if options.jsonOutput {
			pkgs := store.PackagesForProfile(db, targetProfile.ProfileName)
			items := make([]installedPackageJSON, 0, len(pkgs))
			for _, pkg := range pkgs {
				items = append(items, installedPackageJSON{InstalledPackage: pkg, Frozen: pkg.Frozen})
			}
			if err := renderJSONOutput(items); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		lines := store.ListInstalled(store.DatabaseForProfile(db, targetProfile))
		if len(lines) == 0 {
			fmt.Printf("%s\n", uvDim("No packages are installed in profile "+strings.TrimSuffix(targetProfile.ProfileName, ".toml")+"."))
		}
		renderPackageListing(lines)
	case "env freeze", "env unfreeze":
		name, version, _ := versionpkg.ParseFreezeSpec(arg)
		frozen := action == "freeze"
		if err := app.SetFreezeForProfile(paths, arg, profile, frozen); err != nil {
			return reportError(cliCtx, err)
		}
		if version == "" {
			if targetProfile, err := config.LoadEnvironmentSettings(paths, profile); err == nil {
				if curDB, err := store.LoadDatabase(paths.Database); err == nil {
					if pkg, ok := store.PackagesForProfile(curDB, targetProfile.ProfileName)[versionpkg.NormalizePackageName(name)]; ok {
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
		targetProfile, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		lines := store.FrozenPackages(store.DatabaseForProfile(db, targetProfile))
		if options.jsonOutput {
			if err := renderJSONOutput(lines); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		if len(lines) == 0 {
			fmt.Println(uvDim("No frozen packages."))
			break
		}
		renderPackageListing(lines)
	case "env update":
		repoName, _, parseErr := versionpkg.ParseUpdateSpec(arg)
		if parseErr != nil {
			return reportError(cliCtx, parseErr)
		}
		if _, exists := apt.RepositoryChannel(settings, repoName); !exists {
			return reportError(cliCtx, appError("channel_not_found", repoName))
		}
		updatePlan := app.EnvUpdatePlan{}
		operationStarted := time.Now()
		installStarted := operationStarted
		var progress *operationProgress
		*stopActiveProgress = func() {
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
		updateErr := app.UpdateEnvironmentForProfileWithPlanWithOptions(paths, arg, profile, execOpts, nil, func(resolved app.EnvUpdatePlan) {
			updatePlan = resolved
			installStarted = time.Now()
		})
		if updateErr != nil {
			if progress != nil {
				progress.abort()
			}
			return reportError(cliCtx, updateErr)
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
		targetProfile, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		state, err := store.LoadDatabaseWithOptions(paths.Database, readOnly)
		if err != nil {
			return reportError(cliCtx, err)
		}
		script, err := app.RenderProfileShellEnvironment(paths, targetProfile, state, arg)
		if err != nil {
			return reportError(cliCtx, err)
		}
		fmt.Print(script)
	case "env search":
		targetProfile, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, readOnly)
		if err != nil {
			return reportError(cliCtx, err)
		}
		var progress *operationProgress
		if !options.installed {
			progress = startOperationProgress("Searching")
		}
		results, err := app.SearchRepositoryPackagesWithOptions(cliCtx, targetProfile, db, strings.Join(args, " "), options.installed, cacheOpts)
		if progress != nil {
			if err != nil {
				progress.abort()
			} else {
				progress.finish()
			}
		}
		if err != nil {
			return reportError(cliCtx, err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(results); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		renderSearchResults(results)
	case "env info", "env show":
		repoName, _, _, specErr := versionpkg.ParseInstallSpec(arg)
		if specErr != nil {
			return reportError(cliCtx, specErr)
		}
		targetProfile, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		if _, exists := apt.RepositoryChannel(targetProfile, repoName); !exists {
			return reportError(cliCtx, appError("channel_not_found", repoName))
		}
		var progress *operationProgress
		progress = startOperationProgress("Fetching")
		info, err := app.InspectRepositoryPackageWithOptions(cliCtx, targetProfile, db, arg, cacheOpts)
		if progress != nil {
			if err != nil {
				progress.abort()
			} else {
				progress.finish()
			}
		}
		if err != nil {
			return reportError(cliCtx, err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(info); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		renderPackageInfo(info)
	case "env files":
		targetProfile, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		report, err := app.InspectInstalledPackageFiles(paths, targetProfile, db, arg)
		if err != nil {
			return reportError(cliCtx, err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(report); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		renderPackageFilesReport(report)
	case "env owns":
		targetProfile, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		matches, err := app.FindPackageOwningCommand(paths, targetProfile, db, arg)
		if err != nil {
			return reportError(cliCtx, err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(matches); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		renderPackageOwnerMatches(matches)
	case "env why", "env rdepends":
		targetProfile, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		report, err := app.InspectPackageReverseDependencies(targetProfile, db, arg)
		if err != nil {
			return reportError(cliCtx, err)
		}
		if options.jsonOutput {
			if err := renderJSONOutput(report); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		renderPackageWhyReport(report)
	}
	return 0
}
