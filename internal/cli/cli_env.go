package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	repository "github.com/oversonv/snowman/internal/repository/spkg"
	"github.com/oversonv/snowman/internal/settingsformat"
	versionpkg "github.com/oversonv/snowman/internal/version"
)

// catalogsReport lists the catalog directories ensured by env catalogs.
type catalogsReport struct {
	Root     string   `json:"root"`
	Catalogs []string `json:"catalogs"`
}

// installedPackageJSON re-exposes the frozen flag in JSON output.
// Frozen state is the union of the global registry and per-profile
// pins; callers compute it via app.IsLoadedPackageFrozen.
type installedPackageJSON struct {
	InstalledPackage
	Frozen bool `json:"frozen"`
}

// environmentSettings returns the target profile's settings for an env
// command (PERF-11). active is the Bootstrap-loaded settings of the
// currently-loaded profile: when no profile is named, the target IS the
// active profile, so the already-loaded value is reused instead of
// reloading settings a second time in the same invocation. Callers must
// pass dryRun matching the Bootstrap mode for this command (read-only
// handlers: true; mutating handlers: options.dryRun, freeze: false), so
// the reused snapshot is exactly what a reload would have produced. A
// named profile is a different profile than Bootstrap loaded, so it is
// loaded here — once — with the given mode.
func environmentSettings(paths AppPaths, profile string, active Settings, dryRun bool) (Settings, error) {
	if profile == "" {
		return active, nil
	}
	return config.LoadEnvironmentSettingsWithOptions(paths, profile, dryRun)
}

func channelScopedSearch(settings Settings, raw string) (Settings, string, string, error) {
	raw = strings.TrimSpace(raw)
	channelName, query, scoped := strings.Cut(raw, "#")
	if !scoped {
		return settings, raw, "", nil
	}
	channelName = strings.TrimSpace(channelName)
	query = strings.TrimSpace(query)
	if channelName == "" {
		return settings, "", "", appError("invalid_args", "search channel#query requires a channel name")
	}
	if query == "" {
		return settings, "", "", appError("missing_args", "search query is required after channel#")
	}
	channel, ok := app.ChannelByName(settings, channelName)
	if !ok {
		return settings, "", "", appError("channel_not_found", channelName)
	}
	settings.Channels = []Channel{channel}
	return settings, query, channel.Name, nil
}

func dispatchEnvCommand(command, arg, action string, args []string, paths AppPaths, db Database, settings Settings, profile string, readOnly bool, options cliOptions, execOpts app.ExecutionOptions, cacheOpts repository.CacheOptions, cliCtx context.Context, stopActiveProgress *func()) int {
	switch command {
	case "env install":
		// All package specifications were parsed above, before disk or network
		// access. Configured-channel lookup is a separate semantic check.
		for _, spec := range args {
			repoName, _, _, _ := versionpkg.ParseInstallSpec(spec)
			if repoName != "" {
				if _, exists := app.ChannelByName(settings, repoName); !exists {
					return reportError(cliCtx, appError("channel_not_found", repoName))
				}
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
			title := fmt.Sprintf("Using profile %s", profileDisplayName(profile))
			progress = startLiveScreen("Resolving", title)
			if progress != nil {
				progress.setResolving("Resolving dependencies...")
			} else {
				fmt.Println(uvDim("Resolving dependencies..."))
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
		targetProfile, targetErr := environmentSettings(paths, profile, settings, options.dryRun)
		if targetErr != nil {
			return reportError(cliCtx, targetErr)
		}
		installErr := app.EnvInstallManyLoaded(paths, args, execOpts, nil, func(resolved app.PackageInstallPlan) {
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
		}, targetProfile, settings, db)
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
				fmt.Fprintf(&result, "%s %s\n", uvHeading("Dependencies provided by host:"), strings.Join(planSummary.HostDependencies, ", "))
			}
			if options.dryRun {
				fmt.Fprintln(&result, uvDim("[dry-run] No changes were made."))
			}
			progress.completeWithOutput(result.String())
		} else {
			renderResolved(planSummary.ResolvedCount, resolutionElapsed)
			if len(planSummary.HostDependencies) > 0 {
				fmt.Printf("%s %s\n", uvHeading("Dependencies provided by host:"), strings.Join(planSummary.HostDependencies, ", "))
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
		targetProfile, profileErr := environmentSettings(paths, profile, settings, options.dryRun)
		if profileErr != nil {
			return reportError(cliCtx, profileErr)
		}
		profilePkgs := app.PackagesForLoadedProfile(db, targetProfile.ProfileName)
		for idx, spec := range resolvedArgs {
			rChannel, rName, rVer, rErr := versionpkg.ParseRemoveSpecWithChannel(spec)
			if rErr == nil && strings.EqualFold(rVer, "latest") {
				if installed, exists := profilePkgs[versionpkg.NormalizePackageName(rName)]; exists {
					// Preserve any channel qualification so the app-layer
					// mismatch check still sees the user's named channel.
					resolvedArgs[idx] = versionpkg.FormatStoredSpec(rChannel, rName, installed.Version)
					if idx == 0 {
						version = installed.Version
					}
				}
			}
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
		removeErr := app.EnvRemoveManyLoaded(paths, resolvedArgs, execOpts, func() {
			title := fmt.Sprintf("Using profile %s", profileDisplayName(profile))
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
		}, targetProfile, settings, db)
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
				fmt.Fprintf(&removeOut, "%s %s from explicit profile requests; files remain referenced by a package dependency.\n", uvSummaryLabel("Removed"), uvPackageRef(name, version))
				// PERF-11: reuse the pre-op target settings and Bootstrap
				// DB instead of reloading both. Print safety: this branch
				// is the single-spec retained-by-dependency case; the
				// only field printed is DeclaredBy, which is computed
				// over packages other than the target — a retained
				// declarer is in both snapshots, and any package pruned
				// by this removal was reachable only via the target, so
				// declaring the target would close a dependency cycle
				// the strict closure check rejects. The Bootstrap DB
				// maps are not mutated by the remove commit (it clones
				// before writing), so the snapshot is intact here.
				if why, whyErr := app.InspectPackageReverseDependencies(targetProfile, db, name); whyErr == nil && len(why.DeclaredBy) > 0 {
					fmt.Fprintf(&removeOut, "%s %s\n", uvHeading("Declared by:"), formatPackageRefList(why.DeclaredBy))
				}
			} else {
				fmt.Fprintf(&removeOut, "%s %s package requests; package files remain referenced by a package dependency.\n", uvSummaryLabel("Removed"), uvBright(fmt.Sprintf("%d", len(args))))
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
	case "env autoremove":
		targetProfile, profileErr := environmentSettings(paths, profile, settings, options.dryRun)
		if profileErr != nil {
			return reportError(cliCtx, profileErr)
		}
		var resolvedItems []PackageTransactionItem
		operationStarted := time.Now()
		result, autoErr := app.EnvAutoremoveLoaded(paths, execOpts, nil, func(resolved []PackageTransactionItem) {
			resolvedItems = resolved
		}, targetProfile, settings, db)
		if autoErr != nil {
			return reportError(cliCtx, autoErr)
		}
		if len(resolvedItems) == 0 {
			for _, pkg := range result.Removed {
				resolvedItems = append(resolvedItems, PackageTransactionItem{Package: pkg, Action: "Remove"})
			}
		}
		var autoOut strings.Builder
		if len(result.Removed) == 0 {
			fmt.Fprintln(&autoOut, uvDim("Nothing to remove."))
		} else if options.dryRun {
			renderDryRunChangesTo(&autoOut, resolvedItems)
		} else {
			renderPackageChangesTo(&autoOut, resolvedItems, time.Since(operationStarted))
		}
		for _, pkg := range result.SkippedFrozen {
			fmt.Fprintf(&autoOut, "%s %s\n", uvDim("Skipped (frozen):"), uvPackageRef(pkg.Name, pkg.Version))
		}
		if options.dryRun {
			fmt.Fprintln(&autoOut, uvDim("[dry-run] No changes were made."))
		}
		fmt.Print(autoOut.String())
	case "env catalogs":
		// Single catalog-creation mechanism (platform.EnsureCatalogs):
		// manual `env catalogs`, first install (install.sh invokes the
		// installed binary), and self-update all funnel through it.
		ensure := func() ([]string, error) {
			dirs, err := platform.EnsureCatalogs(paths)
			if err != nil {
				return nil, appError("io_error", err.Error())
			}
			return dirs, nil
		}
		if options.jsonOutput {
			dirs, err := ensure()
			if err != nil {
				return reportError(cliCtx, err)
			}
			if err := renderJSONOutput(catalogsReport{Root: paths.Root, Catalogs: dirs}); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		ui := newInstallerUI(os.Stdout)
		ui.Begin()
		_, err := func() ([]string, error) {
			var dirs []string
			spinErr := ui.SpinnerCtx(cliCtx, "Preparation of Snowman catalogs", "Catalogs Snowman are built", func() error {
				var err error
				dirs, err = ensure()
				return err
			})
			// M-1 (PERF-E police): on a SpinnerCtx abandonment
			// (ctx.Err()) the work goroutine may still be writing
			// dirs — never read the capture on the error path. The
			// caller discards dirs on any error anyway.
			if spinErr != nil {
				return nil, spinErr
			}
			return dirs, nil
		}()
		ui.End()
		if err != nil {
			return reportError(cliCtx, err)
		}
		return 0
	case "env list":
		targetProfile, err := environmentSettings(paths, profile, settings, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		profileName := strings.TrimSuffix(strings.TrimSpace(targetProfile.ProfileName), ".toml")
		if profileName == "" {
			profileName = "default"
		}
		filename, profileErr := config.ProfileFilename(profileName)
		if profileErr != nil {
			return reportError(cliCtx, profileErr)
		}
		profilePath, profileErr := config.ProfilePath(paths, filename)
		if profileErr != nil {
			return reportError(cliCtx, profileErr)
		}
		profileExists := true
		if _, statErr := os.Lstat(profilePath); os.IsNotExist(statErr) {
			profileExists = false
			if profile != "" {
				generationsDir := filepath.Join(paths.Profiles, strings.TrimSuffix(filename, ".toml"))
				if _, dirErr := os.Stat(generationsDir); os.IsNotExist(dirErr) {
					return reportError(cliCtx, appError("profile_not_found", profile))
				} else if dirErr != nil {
					return reportError(cliCtx, appError("io_error", dirErr.Error()))
				}
			}
		} else if statErr != nil {
			return reportError(cliCtx, appError("io_error", statErr.Error()))
		}
		var fileEnabled []string
		var profileParseErr error
		var generations []domain.ProfileGeneration
		var currentID string
		if profileExists {
			if raw, readErr := os.ReadFile(profilePath); readErr == nil {
				if parsed, parseErr := settingsformat.ParseProfileTOML(string(raw)); parseErr == nil {
					fileEnabled = parsed
				} else {
					profileParseErr = parseErr
				}
			}
			var genErr error
			generations, currentID, genErr = profilefiles.List(paths.Profiles, profileName)
			if genErr != nil {
				return reportError(cliCtx, genErr)
			}
		}
		var currentGen domain.ProfileGeneration
		hasCurrentGen := false
		if len(generations) > 0 {
			resolved, resolveErr := config.ResolveGenerationSelector(generations, currentID, "", config.GenerationSelectorCurrent)
			if resolveErr == nil {
				currentGen = resolved
				hasCurrentGen = true
			}
		}
		if profileParseErr != nil {
			// A syntactically broken declaration is not a staged edit:
			// name the parse failure and its remedy instead of the
			// misleading "enabled differs" diff (whose advice —
			// profiles update — would itself refuse on the syntax).
			renderWarningTree(os.Stderr, "Profile file cannot be parsed", profilePath+": "+profileParseErr.Error(), fmt.Sprintf("fix profiles/%s, then run 'snowman profiles update'", filename), terminalColorsEnabled(os.Stderr))
		} else if !stringSlicesEqualUnordered(fileEnabled, currentGen.Enabled) {
			renderWarningTree(os.Stderr, "Profile file has unapplied changes", "profile enabled entries differ from current generation", "run 'snowman profiles update'", terminalColorsEnabled(os.Stderr))
		}
		enabledRoots := map[string]bool{}
		for _, entry := range currentGen.Enabled {
			if name := enabledEntryPackageName(entry); name != "" {
				enabledRoots[versionpkg.NormalizePackageName(name)] = true
			}
		}
		closureNames := make([]string, 0, len(currentGen.Closure))
		if hasCurrentGen {
			for name := range currentGen.Closure {
				closureNames = append(closureNames, name)
			}
			sort.Strings(closureNames)
		}
		if options.jsonOutput {
			type profilePackageJSON struct {
				installedPackageJSON
				Dependency bool `json:"dependency"`
			}
			items := make([]profilePackageJSON, 0, len(closureNames))
			for _, closureName := range closureNames {
				dir := currentGen.Closure[closureName]
				pkg, ok := db.Artifacts[dir]
				if !ok || pkg.Name == "" {
					pkg = InstalledPackage{Name: closureName, Dir: dir}
				}
				isDep := !enabledRoots[versionpkg.NormalizePackageName(pkg.Name)]
				items = append(items, profilePackageJSON{
					installedPackageJSON: installedPackageJSON{
						InstalledPackage: pkg,
						Frozen:           app.IsLoadedPackageFrozen(db, targetProfile.ProfileName, pkg.Name, pkg.Version),
					},
					Dependency: isDep,
				})
			}
			if err := renderJSONOutput(items); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		if len(closureNames) == 0 {
			fmt.Printf("%s\n", uvDim("No packages in this profile."))
			break
		}
		colored := uvColorsEnabled()
		for _, closureName := range closureNames {
			dir := currentGen.Closure[closureName]
			pkgName, pkgVersion := closureName, ""
			if pkg, ok := db.Artifacts[dir]; ok && pkg.Name != "" {
				pkgName, pkgVersion = pkg.Name, pkg.Version
			}
			ref := pkgName
			if pkgVersion != "" {
				ref = pkgName + "#" + pkgVersion
			}
			line := stylePackageListingRef(ref, colorUsageHeading, colored)
			if !enabledRoots[versionpkg.NormalizePackageName(pkgName)] {
				line += " " + styleUsage("(dependency)", colorUsageGray, colored)
			}
			fmt.Println(line)
		}
	case "env list-store":
		targetProfile, err := environmentSettings(paths, profile, settings, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		if profile != "" {
			filename, profileErr := config.ProfileFilename(profile)
			if profileErr != nil {
				return reportError(cliCtx, profileErr)
			}
			profilePath, profileErr := config.ProfilePath(paths, filename)
			if profileErr != nil {
				return reportError(cliCtx, profileErr)
			}
			if _, statErr := os.Lstat(profilePath); os.IsNotExist(statErr) {
				generationsDir := filepath.Join(paths.Profiles, strings.TrimSuffix(filename, ".toml"))
				if _, dirErr := os.Stat(generationsDir); os.IsNotExist(dirErr) {
					return reportError(cliCtx, appError("profile_not_found", profile))
				} else if dirErr != nil {
					return reportError(cliCtx, appError("io_error", dirErr.Error()))
				}
			} else if statErr != nil {
				return reportError(cliCtx, appError("io_error", statErr.Error()))
			}
		}
		if options.jsonOutput {
			pkgs := app.AllInstalledPackages(db)
			items := make([]installedPackageJSON, 0, len(pkgs))
			for _, pkg := range pkgs {
				items = append(items, installedPackageJSON{InstalledPackage: pkg, Frozen: app.IsLoadedPackageFrozen(db, targetProfile.ProfileName, pkg.Name, pkg.Version)})
			}
			if err := renderJSONOutput(items); err != nil {
				return reportError(cliCtx, err)
			}
			break
		}
		lines := app.StorePackageLines(db, targetProfile.ProfileName)
		if len(lines) == 0 {
			fmt.Printf("%s\n", uvDim("No packages are installed."))
		}
		renderPackageListing(lines)
	case "env freeze", "env unfreeze":
		name, version, _ := versionpkg.ParseFreezeSpec(arg)
		frozen := action == "freeze"
		if options.dryRun {
			// Flags lane F3 preview: same validation as the real
			// path, no registry write.
			targetProfile, targetErr := environmentSettings(paths, profile, settings, true)
			if targetErr != nil {
				return reportError(cliCtx, targetErr)
			}
			resolvedVersion, wouldChange, previewErr := app.PreviewFreezeForProfileLoaded(paths, arg, frozen, targetProfile, settings, db)
			if previewErr != nil {
				return reportError(cliCtx, previewErr)
			}
			if version == "" {
				version = resolvedVersion
			}
			verb := "unfreeze"
			if frozen {
				verb = "freeze"
			}
			if wouldChange {
				fmt.Printf("%s %s\n", uvDim("[dry-run] Would "+verb), uvPackageRef(name, version))
			} else {
				fmt.Printf("%s %s\n", uvDim("Already frozen:"), uvPackageRef(name, version))
			}
			fmt.Println(uvDim("[dry-run] No changes were made."))
			break
		}
		targetProfile, targetErr := environmentSettings(paths, profile, settings, false)
		if targetErr != nil {
			return reportError(cliCtx, targetErr)
		}
		// PERF-11: the app operation returns the resolved version, so
		// no post-op settings+DB reload is needed just to print it.
		resolvedVersion, err := app.SetFreezeForProfileLoaded(paths, arg, frozen, targetProfile, settings, db)
		if err != nil {
			return reportError(cliCtx, err)
		}
		if version == "" {
			version = resolvedVersion
		}
		verb := "Unfrozen"
		if frozen {
			verb = "Frozen"
		}
		renderSimpleSuccess(verb, name, version)
	case "env frozen":
		targetProfile, err := environmentSettings(paths, profile, settings, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		lines := app.FrozenPackageLines(db, targetProfile.ProfileName)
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
		if repoName != "" {
			if _, exists := app.ChannelByName(settings, repoName); !exists {
				return reportError(cliCtx, appError("channel_not_found", repoName))
			}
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
			title := fmt.Sprintf("Using profile %s", profileDisplayName(profile))
			progress = startLiveScreen("Updates", title)
			if progress != nil {
				progress.setResolving("Resolving package updates...")
			} else {
				fmt.Println(uvDim("Resolving package updates in the store..."))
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
		targetProfile, targetErr := environmentSettings(paths, profile, settings, options.dryRun)
		if targetErr != nil {
			return reportError(cliCtx, targetErr)
		}
		updateErr := app.UpdateEnvironmentLoaded(paths, arg, execOpts, nil, func(resolved app.EnvUpdatePlan) {
			updatePlan = resolved
			installStarted = time.Now()
		}, targetProfile, settings, db)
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
		targetProfile, err := environmentSettings(paths, profile, settings, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		// PERF-11: reuse the Bootstrap DB snapshot (same read-only mode
		// for this non-mutating command) instead of loading it again.
		script, err := app.RenderProfileShellEnvironment(paths, targetProfile, db, arg)
		if err != nil {
			return reportError(cliCtx, err)
		}
		fmt.Print(script)
	case "env search":
		targetProfile, err := environmentSettings(paths, profile, settings, readOnly)
		if err != nil {
			return reportError(cliCtx, err)
		}
		searchSettings, query, scopedChannel, err := channelScopedSearch(targetProfile, strings.Join(args, " "))
		if err != nil {
			return reportError(cliCtx, err)
		}
		var progress *operationProgress
		if !options.installed && !options.jsonOutput {
			progress = startOperationProgress("Searching")
		}
		results, err := app.SearchRepositoryPackagesWithOptions(cliCtx, searchSettings, db, query, options.installed, cacheOpts)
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
		if options.installed && scopedChannel != "" {
			filtered := results[:0]
			for _, result := range results {
				if result.Channel == scopedChannel {
					filtered = append(filtered, result)
				}
			}
			results = filtered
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
		targetProfile, err := environmentSettings(paths, profile, settings, true)
		if err != nil {
			return reportError(cliCtx, err)
		}
		if repoName != "" {
			if _, exists := app.ChannelByName(targetProfile, repoName); !exists {
				return reportError(cliCtx, appError("channel_not_found", repoName))
			}
		}
		var progress *operationProgress
		if !options.jsonOutput {
			progress = startOperationProgress("Fetching")
		}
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
		targetProfile, err := environmentSettings(paths, profile, settings, true)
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
		targetProfile, err := environmentSettings(paths, profile, settings, true)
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
		targetProfile, err := environmentSettings(paths, profile, settings, true)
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

func stringSlicesEqualUnordered(a, b []string) bool {
	counts := make(map[string]int, len(a))
	for _, s := range a {
		if t := strings.TrimSpace(s); t != "" {
			counts[t]++
		}
	}
	for _, s := range b {
		t := strings.TrimSpace(s)
		if t == "" {
			continue
		}
		counts[t]--
		if counts[t] < 0 {
			return false
		}
		if counts[t] == 0 {
			delete(counts, t)
		}
	}
	return len(counts) == 0
}

func enabledEntryPackageName(entry string) string {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return ""
	}
	parts := strings.Split(entry, "#")
	switch len(parts) {
	case 3:
		return strings.TrimSpace(parts[1])
	case 2:
		return strings.TrimSpace(parts[0])
	default:
		name, _, _ := strings.Cut(entry, "==")
		return strings.TrimSpace(name)
	}
}
