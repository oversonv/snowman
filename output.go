package snowman

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

const resetColor = "\033[0m"

const (
	colorProgressWhite   = "37"
	colorUsageBlue       = "38;2;64;126;214"
	colorUsageBlueBold   = "1;38;2;64;126;214"
	colorUsageWhiteBold  = "1;97"
	colorUsageLightGray  = "38;2;180;186;196"
	progressTickInterval = 200 * time.Millisecond
)

var progressFrames = [...]string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func uvColorsEnabled() bool {
	return terminalColorsEnabled(os.Stdout)
}

func terminalColorsEnabled(file *os.File) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func uvText(value string) string   { return styleUsage(value, colorUsageLightGray, uvColorsEnabled()) }
func uvAccent(value string) string { return styleUsage(value, colorUsageBlue, uvColorsEnabled()) }

func uvDim(value string) string {
	if uvColorsEnabled() {
		return "\033[2m" + value + resetColor
	}
	return value
}

func uvPackageRef(name, version string) string {
	return fmt.Sprintf("%s#%s", name, uvDim(version))
}

func uvPackageChange(action string, pkg InstalledPackage) string {
	marker, color := "+", "37"
	switch action {
	case "Update", "Reinstall":
		marker, color = "~", "38;2;129;199;132"
	case "Downgrade":
		marker, color = "~", "33"
	case "Remove":
		marker, color = "-", "37"
	}
	if uvColorsEnabled() {
		marker = fmt.Sprintf("\033[%sm%s%s", color, marker, resetColor)
		return fmt.Sprintf(" %s %s", marker, uvPackageRef(pkg.Name, pkg.Version))
	}
	return fmt.Sprintf(" %s %s==%s", marker, pkg.Name, pkg.Version)
}

func formatOperationDuration(duration time.Duration) string {
	if duration < time.Second {
		return fmt.Sprintf("%dms", duration.Round(time.Millisecond).Milliseconds())
	}
	return fmt.Sprintf("%.2fs", duration.Seconds())
}

func packageCountLabel(count int) string {
	if count == 1 {
		return "1 package"
	}
	return fmt.Sprintf("%d packages", count)
}

func uvErrorLabel(value string) string {
	if uvColorsEnabled() {
		return "\033[38;2;64;126;214m" + value + resetColor
	}
	return value
}

func uvStatusLabel(value string) string {
	if uvColorsEnabled() {
		return "\033[32m" + value + resetColor
	}
	return value
}

type operationProgress struct {
	label    string
	started  time.Time
	stop     chan progressResult
	done     chan struct{}
	stopOnce sync.Once
}

type progressResult struct {
	success bool
	output  string
}

func progressCompletionLabel(label string) string {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "install":
		return "Installation"
	case "remove":
		return "Removal"
	case "updates":
		return "Update"
	case "checking channel":
		return "Channel Check"
	default:
		return label
	}
}

func progressCompletionText(label string, success bool) string {
	text := progressCompletionLabel(label)
	if success {
		return text + " Complete"
	}
	return text + " Failed"
}

func progressActiveLabel(label string) string {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "install":
		return "Installing"
	case "remove":
		return "Removing"
	case "updates":
		return "Updating"
	default:
		return label
	}
}

func progressLine(marker, message string) string {
	if marker == "" {
		return message
	}
	return marker + " " + message
}

func startOperationProgress(label string) *operationProgress {
	info, err := os.Stdout.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return nil
	}
	progress := &operationProgress{label: label, started: time.Now(), stop: make(chan progressResult, 1), done: make(chan struct{})}
	go func() {
		defer close(progress.done)
		ticker := time.NewTicker(progressTickInterval)
		defer ticker.Stop()
		colorEnabled := uvColorsEnabled()
		render := func(frame int) {
			spinner := progressFrames[frame%len(progressFrames)]
			if colorEnabled {
				spinner = "\033[" + colorProgressWhite + "m" + spinner + resetColor
			}
			message := progressActiveLabel(label)
			if colorEnabled {
				message = "\033[2m" + message + resetColor
			}
			fmt.Fprintf(os.Stdout, "\r\033[K%s", progressLine(spinner, message))
		}
		for frame := 0; ; frame++ {
			render(frame)
			select {
			case result := <-progress.stop:
				fmt.Fprint(os.Stdout, "\r\033[K")
				if result.output != "" {
					fmt.Fprint(os.Stdout, result.output)
					if !strings.HasSuffix(result.output, "\n") {
						fmt.Fprintln(os.Stdout)
					}
				}
				if result.success && currentCLIContext().Err() == nil {
					message := progressCompletionText(progress.label, result.success)
					if colorEnabled && !result.success {
						message = uvErrorLabel(message)
					}
					fmt.Fprintln(os.Stdout, message)
				}
				return
			case <-ticker.C:
			}
		}
	}()
	return progress
}

func (progress *operationProgress) finish() {
	progress.stopWithResult(progressResult{})
}

func (progress *operationProgress) complete() {
	progress.stopWithResult(progressResult{success: true})
}

func (progress *operationProgress) completeWithOutput(output string) {
	progress.stopWithResult(progressResult{success: true, output: output})
}

func (progress *operationProgress) stopWithResult(result progressResult) {
	if progress == nil {
		return
	}
	progress.stopOnce.Do(func() {
		progress.stop <- result
	})
	<-progress.done
}

type PackageTransactionItem = domain.PackageTransactionItem

func renderResolved(count int, elapsed time.Duration) {
	renderResolvedTo(os.Stdout, count, elapsed)
}

func renderResolvedTo(writer io.Writer, count int, elapsed time.Duration) {
	if count == 0 {
		fmt.Fprintln(writer, uvDim("No packages to resolve."))
		return
	}
	fmt.Fprintf(writer, "%s %s %s %s\n", uvAccent("Resolved"), uvText(packageCountLabel(count)), uvDim("in"), uvDim(formatOperationDuration(elapsed)))
}

func renderPackageChanges(packages []PackageTransactionItem, elapsed time.Duration) {
	renderPackageChangesTo(os.Stdout, packages, elapsed)
}

func renderDryRunChangesTo(writer io.Writer, packages []PackageTransactionItem) {
	if len(packages) == 0 {
		return
	}
	ordered := append([]PackageTransactionItem(nil), packages...)
	sort.Slice(ordered, func(i, j int) bool {
		return strings.ToLower(ordered[i].Package.Name) < strings.ToLower(ordered[j].Package.Name)
	})
	fmt.Fprintf(writer, "%s %s:\n", uvAccent("Would apply changes to"), uvText(packageCountLabel(len(ordered))))
	for _, item := range ordered {
		fmt.Fprintln(writer, uvPackageChange(item.Action, item.Package))
	}
	if dl := totalDownloadSize(ordered); dl > 0 {
		fmt.Fprintf(writer, "%s %s\n", uvAccent("Download size:"), uvText(formatHumanBytes(dl)))
	}
}

func renderPackageChangesTo(writer io.Writer, packages []PackageTransactionItem, elapsed time.Duration) {
	if len(packages) == 0 {
		return
	}
	ordered := append([]PackageTransactionItem(nil), packages...)
	sort.Slice(ordered, func(i, j int) bool {
		return strings.ToLower(ordered[i].Package.Name) < strings.ToLower(ordered[j].Package.Name)
	})
	verb := map[string]string{"Install": "Installed", "Update": "Updated", "Downgrade": "Downgraded", "Reinstall": "Reinstalled", "Remove": "Uninstalled"}[ordered[0].Action]
	if verb == "" {
		verb = "Installed"
	}
	for _, item := range ordered[1:] {
		if item.Action != ordered[0].Action {
			verb = "Applied changes to"
			break
		}
	}
	fmt.Fprintf(writer, "%s %s %s %s\n", uvAccent(verb), uvText(packageCountLabel(len(ordered))), uvDim("in"), uvDim(formatOperationDuration(elapsed)))
	for _, item := range ordered {
		fmt.Fprintln(writer, uvPackageChange(item.Action, item.Package))
	}
}

func renderInstallNoop(plan packageInstallPlan) {
	renderInstallNoopTo(os.Stdout, plan)
}

func renderInstallNoopTo(writer io.Writer, plan packageInstallPlan) {
	if len(plan.Roots) > 1 {
		for _, root := range plan.Roots {
			switch {
			case root.HadPrevious && root.Root.Dir == root.Previous.Dir && !root.ExplicitlyAdded:
				fmt.Fprintf(writer, "%s %s\n", uvAccent("Already up to date:"), uvPackageRef(root.Root.Name, root.Root.Version))
			case root.HadPrevious && root.Root.Dir == root.Previous.Dir:
				fmt.Fprintf(writer, "%s %s to the profile; package files were already available.\n", uvAccent("Added"), uvPackageRef(root.Root.Name, root.Root.Version))
			default:
				fmt.Fprintf(writer, "%s %s; no download was needed.\n", uvDim("Using stored files for"), uvPackageRef(root.Root.Name, root.Root.Version))
			}
		}
		return
	}
	if plan.HadPrevious && plan.Root.Dir == plan.Previous.Dir && !plan.ExplicitlyAdded {
		fmt.Fprintf(writer, "%s %s\n", uvAccent("Already up to date:"), uvPackageRef(plan.Root.Name, plan.Root.Version))
		return
	}
	if plan.HadPrevious && plan.Root.Dir == plan.Previous.Dir {
		fmt.Fprintf(writer, "%s %s to the profile; package files were already available.\n", uvAccent("Added"), uvPackageRef(plan.Root.Name, plan.Root.Version))
		return
	}
	fmt.Fprintf(writer, "%s %s; no download was needed.\n", uvDim("Using stored files for"), uvPackageRef(plan.Root.Name, plan.Root.Version))
}

func renderUpdateResult(plan packageUpdatePlan, elapsed time.Duration) {
	if len(plan.Changes) == 0 {
		if plan.ResolvedCount == 0 {
			fmt.Println(uvDim("No packages to update."))
			return
		}
		fmt.Println(uvDim("No updates available."))
		return
	}
	renderPackageChanges(plan.Changes, elapsed)
}

func renderEnvironmentUpdateResult(plan envUpdatePlan, elapsed time.Duration) {
	profileLabel := "current profile"
	if plan.Profile != "" {
		profileLabel = "profile " + plan.Profile
	}
	if plan.TargetCount == 0 {
		fmt.Printf("%s %s in %s.\n", uvDim("No enabled packages from channel"), uvText(plan.Channel), uvText(profileLabel))
	} else if len(plan.Changes) > 0 {
		renderPackageChanges(plan.Changes, elapsed)
	} else if len(plan.Frozen) > 0 || len(plan.Unavailable) > 0 {
		fmt.Println(uvDim("No package updates were applied."))
	} else {
		fmt.Printf("%s\n", uvDim("No updates available in "+profileLabel+"."))
	}
	for _, pkg := range plan.Frozen {
		fmt.Printf("%s %s\n", uvDim("Skipped frozen:"), uvPackageRef(pkg.Name, pkg.Version))
	}
	for _, pkg := range plan.Unavailable {
		fmt.Printf("%s %s\n", uvDim("Unavailable in channel:"), uvPackageRef(pkg.Name, pkg.Version))
	}
}

func renderSimpleSuccess(action, name, version string) {
	item := name
	if version != "" {
		item = uvPackageRef(name, version)
	}
	fmt.Printf("%s %s\n", uvAccent(action), item)
}

func renderActionSuccess(action, subject, detail string) {
	if detail == "" {
		fmt.Printf("%s %s\n", uvAccent(action), uvText(subject))
		return
	}
	fmt.Printf("%s %s %s\n", uvAccent(action), uvText(subject), uvDim(detail))
}

func renderPackageListing(lines []string) {
	for _, line := range lines {
		parts := strings.SplitN(line, "#", 2)
		if len(parts) != 2 {
			fmt.Println(uvText(line))
			continue
		}
		name := parts[0]
		rest := strings.Fields(parts[1])
		if len(rest) == 0 {
			fmt.Println(uvPackageRef(name, parts[1]))
			continue
		}
		fmt.Printf("%s#%s", name, uvDim(rest[0]))
		if len(rest) > 1 {
			fmt.Printf(" %s", uvDim(strings.Join(rest[1:], " ")))
		}
		fmt.Println()
	}
}

func renderChannelFetch(entry Channel, status ChannelStatus) {
	finalURL := status.FinalURL
	if finalURL == "" {
		finalURL = entry.URL
	}
	fmt.Printf("%s %s\n", uvDim("Channel"), uvText(entry.Name))
	fmt.Printf("%s %s\n", uvDim("URL"), uvText(entry.URL))
	statusCode := fmt.Sprintf("%d", status.Status)
	if status.Status >= 200 && status.Status < 400 {
		statusCode = uvStatusLabel(statusCode)
	} else {
		statusCode = uvErrorLabel(statusCode)
	}
	fmt.Printf("%s %s %s\n", uvDim("Status"), uvText(statusCode), uvText(status.Reason))
	fmt.Printf("%s %s\n", uvDim("Type"), uvText(status.ContentType))
	fmt.Printf("%s %s\n", uvDim("Packages"), uvText(fmt.Sprintf("%d", status.PackageCount)))
	fmt.Printf("%s %s\n", uvDim("Fetched in"), uvText(formatOperationDuration(time.Duration(status.ElapsedMS)*time.Millisecond)))
	if finalURL != entry.URL {
		fmt.Printf("%s %s\n", uvDim("Final URL"), uvText(finalURL))
	}
}

func reportWarning(message string) {
	if terminalColorsEnabled(os.Stderr) {
		fmt.Fprintf(os.Stderr, "\033[33mwarning\033[0m: %s\n", message)
		return
	}
	fmt.Fprintf(os.Stderr, "warning: %s\n", message)
}

func reportError(err error) int {
	if err == nil {
		return 0
	}
	logDebugError(currentCLIDebugLogger(), err)
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, uvText("Interrupted."))
		return 130
	}
	appErr, ok := apperrors.As(err)
	if !ok {
		appErr = &apperrors.AppError{Code: "internal_error"}
	}
	if terminalColorsEnabled(os.Stderr) {
		fmt.Fprintf(os.Stderr, "\033[38;2;64;126;214merror\033[0m: %s\n", appErr.UserMessage())
	} else {
		fmt.Fprintf(os.Stderr, "error: %s\n", appErr.UserMessage())
	}
	if apperrors.IsUsageCode(appErr.Code) {
		if terminalColorsEnabled(os.Stderr) {
			fmt.Fprintf(os.Stderr, "\033[%smhint: run 'snowman help' for usage%s\n", colorUsageLightGray, resetColor)
		} else {
			fmt.Fprintln(os.Stderr, "hint: run 'snowman help' for usage")
		}
		return 2
	}
	return 1
}

type usageEntry struct {
	name string
	args string
	desc string
}

func styleUsage(value, color string, colored bool) string {
	if !colored || value == "" {
		return value
	}
	return "\033[" + color + "m" + value + resetColor
}

func formatUsageLine(name, args, desc string, padWidth int, colored bool) string {
	var b strings.Builder
	b.WriteString("  ")
	b.WriteString(styleUsage(name, colorUsageWhiteBold, colored))
	plainLen := len(name)
	if args != "" {
		b.WriteByte(' ')
		b.WriteString(styleUsage(args, colorUsageBlue, colored))
		plainLen += 1 + len(args)
	}
	if desc != "" {
		gap := 2
		if padWidth > plainLen {
			gap = padWidth - plainLen
		}
		b.WriteString(strings.Repeat(" ", gap))
		b.WriteString(styleUsage(desc, colorUsageLightGray, colored))
	}
	b.WriteByte('\n')
	return b.String()
}

func formatUsage(colored bool) string {
	var b strings.Builder

	b.WriteString(styleUsage("Usage:", colorUsageBlueBold, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("snowman", colorUsageWhiteBold, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("[-h] [-n] [-y] [--refresh] [--json] [--version] [--debug] [--profile NAME]", colorUsageLightGray, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("<command> [argument]", colorUsageBlue, colored))
	b.WriteString("\n\n")

	commands := []usageEntry{
		{name: "help"},
		{name: "version"},
		{name: "doctor"},
		{name: "clean"},
		{name: "completion", args: "<bash|zsh|fish>"},
		{name: "env install", args: "[channel#]<name>[#version]..."},
		{name: "env remove", args: "<name>[#version|latest]..."},
		{name: "env list"},
		{name: "env search", args: "[--installed] [query...]"},
		{name: "env shellenv", args: "<bash|zsh|fish>"},
		{name: "env info", args: "[channel#]<name>[#version]"},
		{name: "env files", args: "<name>[#version]"},
		{name: "env owns", args: "<command|path>"},
		{name: "env why", args: "<name>[#version]"},
		{name: "env freeze", args: "<name>[#version]"},
		{name: "env unfreeze", args: "<name>[#version]"},
		{name: "env frozen"},
		{name: "env update", args: "[channel#][package|all][#latest]"},
		{name: "channel install", args: "[--keyring path] <url>..."},
		{name: "channel remove", args: "<name>..."},
		{name: "channel list"},
		{name: "channel fetch", args: "[name|all]"},
		{name: "profiles list"},
		{name: "profiles install", args: "<name>"},
		{name: "profiles default", args: "<name>"},
		{name: "profiles remove", args: "<name>"},
		{name: "profiles use", args: "<name>"},
		{name: "profiles generations", args: "<name>"},
		{name: "profiles rollback", args: "<name> [generation-number|id]"},
		{name: "profiles prune", args: "<name> [keep-count>=1]"},
		{name: "profiles update", args: "[name]"},
		{name: "store gc"},
	}

	b.WriteString(styleUsage("Commands:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range commands {
		b.WriteString(formatUsageLine(entry.name, entry.args, "", 0, colored))
	}
	b.WriteByte('\n')

	aliases := []usageEntry{
		{name: "install, i", args: "<spec>...", desc: "alias for env install"},
		{name: "remove, r", args: "<spec>...", desc: "alias for env remove"},
		{name: "update, u", args: "[spec]", desc: "alias for env update"},
		{name: "list, l", desc: "alias for env list"},
		{name: "search, s", args: "[--installed] [query...]", desc: "alias for env search"},
		{name: "info, show", args: "<spec>", desc: "alias for env info"},
		{name: "files", args: "<spec>", desc: "alias for env files"},
		{name: "owns", args: "<command|path>", desc: "alias for env owns"},
		{name: "why, rdepends", args: "<spec>", desc: "alias for env why"},
		{name: "freeze, f", args: "<spec>", desc: "alias for env freeze"},
		{name: "unfreeze, uf", args: "<spec>", desc: "alias for env unfreeze"},
		{name: "frozen, lf", desc: "alias for env frozen"},
		{name: "profiles switch", args: "<name>", desc: "alias for profiles use"},
	}

	b.WriteString(styleUsage("Aliases:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range aliases {
		b.WriteString(formatUsageLine(entry.name, entry.args, entry.desc, 26, colored))
	}
	b.WriteByte('\n')

	b.WriteString(styleUsage("Options:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	b.WriteString(formatUsageLine("--profile", "NAME", "target an environment profile (env commands; default: current)", 16, colored))
	b.WriteByte('\n')

	flags := []usageEntry{
		{name: "-h, --help", desc: "show this message and exit"},
		{name: "-n, --dry-run", desc: "preview supported package changes without writing state"},
		{name: "-y, --yes", desc: "skip interactive confirmation prompts"},
		{name: "--refresh", desc: "bypass cached repository indexes"},
		{name: "--keyring path", desc: "scope a keyring to a channel (channel install)"},
		{name: "--installed", desc: "filter search results to installed packages"},
		{name: "--json", desc: "emit JSON for supported read-only queries"},
		{name: "--version", desc: "show version and exit"},
		{name: "--debug", desc: "write diagnostic details to ~/snow/logs/debug.log"},
	}

	b.WriteString(styleUsage("Flags:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range flags {
		b.WriteString(formatUsageLine(entry.name, entry.args, entry.desc, 16, colored))
	}

	return strings.TrimSuffix(b.String(), "\n")
}

func renderUsage(file *os.File) {
	fmt.Fprintln(file, formatUsage(terminalColorsEnabled(file)))
}

func formatGroupUsage(topic string, colored bool) string {
	group := strings.ToLower(strings.TrimSpace(topic))
	if canonical := topLevelEnvShortcuts[group]; canonical != "" {
		group = "env"
	}
	var entries []usageEntry
	switch group {
	case "env":
		entries = []usageEntry{
			{name: "env install", args: "[channel#]<name>[#version]..."},
			{name: "env remove", args: "<name>[#version|latest]..."},
			{name: "env list"},
			{name: "env search", args: "[--installed] [query...]"},
			{name: "env shellenv", args: "<bash|zsh|fish>"},
			{name: "env info", args: "[channel#]<name>[#version]"},
			{name: "env files", args: "<name>[#version]"},
			{name: "env owns", args: "<command|path>"},
			{name: "env why", args: "<name>[#version]"},
			{name: "env freeze", args: "<name>[#version]"},
			{name: "env unfreeze", args: "<name>[#version]"},
			{name: "env frozen"},
			{name: "env update", args: "[channel#][package|all][#latest]"},
		}
	case "channel":
		entries = []usageEntry{
			{name: "channel install", args: "[--keyring path] <url>..."},
			{name: "channel remove", args: "<name>..."},
			{name: "channel list"},
			{name: "channel fetch", args: "[name|all]"},
		}
	case "profiles":
		entries = []usageEntry{
			{name: "profiles list"},
			{name: "profiles install", args: "<name>"},
			{name: "profiles default", args: "<name>"},
			{name: "profiles remove", args: "<name>"},
			{name: "profiles use", args: "<name>"},
			{name: "profiles generations", args: "<name>"},
			{name: "profiles rollback", args: "<name> [generation-number|id]"},
			{name: "profiles prune", args: "<name> [keep-count>=1]"},
			{name: "profiles update", args: "[name]"},
		}
	case "store":
		entries = []usageEntry{
			{name: "store gc"},
			{name: "clean"},
		}
	default:
		return formatUsage(colored)
	}
	var b strings.Builder
	b.WriteString(styleUsage("Usage:", colorUsageBlueBold, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("snowman", colorUsageWhiteBold, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage(group+" <action> [argument]", colorUsageBlue, colored))
	b.WriteString("\n\n")
	b.WriteString(styleUsage("Commands:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range entries {
		b.WriteString(formatUsageLine(entry.name, entry.args, entry.desc, 0, colored))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func formatHumanBytes(size int64) string {
	const (
		kib = 1024
		mib = 1024 * kib
	)
	switch {
	case size >= mib:
		return fmt.Sprintf("%.2f MiB", float64(size)/float64(mib))
	case size >= kib:
		return fmt.Sprintf("%.1f KiB", float64(size)/float64(kib))
	default:
		return fmt.Sprintf("%d B", size)
	}
}

func renderSearchResults(results []SearchResult) {
	colored := uvColorsEnabled()
	if len(results) == 0 {
		fmt.Println(styleUsage("No matching packages found.", colorUsageLightGray, colored))
		return
	}
	for _, item := range results {
		header := fmt.Sprintf("%s/%s %s",
			styleUsage(item.Channel, colorUsageBlue, colored),
			styleUsage(item.Name, colorUsageWhiteBold, colored),
			styleUsage(item.Version, colorUsageLightGray, colored),
		)
		if item.Installed {
			header += " " + styleUsage("[installed]", colorUsageBlueBold, colored)
		}
		fmt.Println(header)
		if item.Description != "" {
			fmt.Printf("  %s\n", styleUsage(item.Description, colorUsageLightGray, colored))
		}
	}
}

func renderPackageInfo(info PackageInfo) {
	colored := uvColorsEnabled()
	printField := func(label, value string) {
		if value == "" {
			return
		}
		fmt.Printf("%s %s\n", styleUsage(fmt.Sprintf("%-14s", label+":"), colorUsageBlueBold, colored), styleUsage(value, colorUsageWhiteBold, colored))
	}
	printField("Package", info.Name)
	printField("Version", info.Version)
	printField("Channel", info.Channel)
	printField("Architecture", info.Architecture)
	if info.Size > 0 {
		printField("Size", formatHumanBytes(info.Size))
	}
	if info.InstalledVersion != "" {
		printField("Status", "installed ("+info.InstalledVersion+")")
	} else {
		printField("Status", "available")
	}
	printField("Depends", info.Dependencies)
	if len(info.HostDependencies) > 0 {
		printField("Host deps", strings.Join(info.HostDependencies, ", "))
	}
	printField("Provides", info.Provides)
	if len(info.AvailableVersions) > 0 {
		printField("Versions", strings.Join(info.AvailableVersions, ", "))
	}
	if info.Description != "" {
		fmt.Printf("%s\n", styleUsage("Description:", colorUsageBlueBold, colored))
		for _, line := range strings.Split(info.Description, "\n") {
			fmt.Printf("  %s\n", styleUsage(strings.TrimSpace(line), colorUsageLightGray, colored))
		}
	}
}

func isInteractiveFile(file *os.File) bool {
	if file == nil {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func confirmTransactionChanges(changes []PackageTransactionItem, opts ExecutionOptions) error {
	if opts.DryRun {
		return nil
	}
	if opts.Yes || len(changes) == 0 || !isInteractiveFile(os.Stdin) || !isInteractiveFile(os.Stdout) {
		return nil
	}
	if opts.StopProgress != nil {
		opts.StopProgress()
	}
	for _, item := range changes {
		fmt.Println(uvPackageChange(item.Action, item.Package))
	}
	if dl := totalDownloadSize(changes); dl > 0 {
		fmt.Printf("%s %s\n", uvDim("Download size:"), uvText(formatHumanBytes(dl)))
	}
	fmt.Printf("%s ", uvAccent("Proceed? [Y/n]"))
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer != "" && answer != "y" && answer != "yes" {
		return appError("operation_cancelled", "aborted by user")
	}
	return nil
}

func renderJSONOutput(value any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return appError("io_error", err.Error())
	}
	return nil
}

func renderPackageFilesReport(report PackageFilesReport) {
	colored := uvColorsEnabled()
	fmt.Printf("%s %s (%s)\n",
		styleUsage(report.Name, colorUsageWhiteBold, colored),
		styleUsage(report.Version, colorUsageBlue, colored),
		styleUsage(report.StoreDir, colorUsageLightGray, colored),
	)
	for _, f := range report.Files {
		fmt.Printf("  %s\n", styleUsage(f, colorUsageLightGray, colored))
	}
}

func renderPackageOwnerMatches(matches []PackageOwnerMatch) {
	colored := uvColorsEnabled()
	for _, m := range matches {
		fmt.Printf("%s is owned by %s==%s (profile: %s)\n",
			styleUsage(m.Query, colorUsageWhiteBold, colored),
			styleUsage(m.Package, colorUsageBlueBold, colored),
			styleUsage(m.Version, colorUsageBlue, colored),
			styleUsage(m.Profile, colorUsageLightGray, colored),
		)
		fmt.Printf("  %s\n", styleUsage(m.MatchedFile, colorUsageLightGray, colored))
		if m.Launcher != "" {
			fmt.Printf("  launcher: %s\n", styleUsage(m.Launcher, colorUsageLightGray, colored))
		}
		if m.ProfileLauncher != "" {
			fmt.Printf("  profile launcher: %s\n", styleUsage(m.ProfileLauncher, colorUsageLightGray, colored))
		}
	}
}

func renderPackageWhyReport(report PackageWhyReport) {
	colored := uvColorsEnabled()
	fmt.Printf("%s==%s (profile: %s)\n",
		styleUsage(report.Name, colorUsageWhiteBold, colored),
		styleUsage(report.Version, colorUsageBlue, colored),
		styleUsage(report.ProfileName, colorUsageLightGray, colored),
	)
	if report.Explicit {
		fmt.Printf("  %s\n", styleUsage("explicitly requested in profile", colorUsageBlue, colored))
	}
	if len(report.DeclaredBy) > 0 {
		fmt.Printf("  %s %s\n", styleUsage("declares dependency on:", colorUsageBlueBold, colored), strings.Join(report.DeclaredBy, ", "))
	} else if !report.Explicit {
		fmt.Printf("  %s\n", styleUsage("no installed packages declare a dependency on it", colorUsageLightGray, colored))
	}
	if len(report.DependsOn) > 0 {
		fmt.Printf("  %s %s\n", styleUsage("depends on:", colorUsageBlueBold, colored), strings.Join(report.DependsOn, ", "))
	}
}

func renderProfileGenerations(paths AppPaths, name string) error {
	generations, current, err := listProfileGenerations(paths, name)
	if err != nil {
		return err
	}
	if len(generations) == 0 {
		fmt.Println(uvText("No generations."))
		return nil
	}
	for index, generation := range generations {
		marker := ""
		if generation.ID == current {
			marker = " " + "(current)"
		}
		rootLabel := "roots"
		if len(generation.Enabled) == 1 {
			rootLabel = "root"
		}
		fmt.Printf("%s  %s  %s  %s %s%s\n", uvAccent(fmt.Sprintf("%3d", index+1)), uvText(generation.ID), uvDim(generation.CreatedAt.UTC().Format("2006-01-02 15:04:05 MST")), uvText(fmt.Sprintf("%d", len(generation.Enabled))), uvDim(rootLabel), uvAccent(marker))
	}
	return nil
}

func renderProfiles(paths AppPaths) error {
	profiles, defaultProfile, currentProfile, err := listProfiles(paths)
	if err != nil {
		return err
	}
	if len(profiles) == 0 {
		fmt.Println(uvDim("No profiles."))
		return nil
	}
	for _, filename := range profiles {
		name := strings.TrimSuffix(filename, ".toml")
		markers := []string{}
		if filename == currentProfile {
			markers = append(markers, "active")
		}
		if filename == defaultProfile {
			markers = append(markers, "default")
		}
		if len(markers) > 0 {
			fmt.Printf("%s %s\n", uvText(name), uvAccent("("+strings.Join(markers, ", ")+")"))
		} else {
			fmt.Println(uvText(name))
		}
	}
	return nil
}

func renderDoctorReport(report doctorReport) int {
	colored := uvColorsEnabled()
	okTag := styleUsage("[ok]  ", colorUsageBlueBold, colored)
	warnTag := styleUsage("[warn]", colorUsageLightGray, colored)
	failTag := styleUsage("[fail]", colorUsageWhiteBold, colored)
	for _, item := range report.Items {
		tag := okTag
		switch item.Status {
		case doctorWarn:
			tag = warnTag
		case doctorFail:
			tag = failTag
		}
		if item.Detail != "" {
			fmt.Printf("%s %s (%s)\n", tag, uvText(item.Label), styleUsage(item.Detail, colorUsageLightGray, colored))
		} else {
			fmt.Printf("%s %s\n", tag, uvText(item.Label))
		}
	}
	if report.Failures > 0 {
		return 1
	}
	return 0
}

func renderStoreGCReport(report storeGCReport) {
	colored := uvColorsEnabled()
	prefix := "Cleaned"
	if report.DryRun {
		prefix = "Would clean"
	}
	fmt.Printf("%s %d items (%s)\n",
		styleUsage(prefix, colorUsageBlueBold, colored),
		report.RemovedItems,
		styleUsage(formatHumanBytes(report.ReclaimedBytes), colorUsageWhiteBold, colored),
	)
}
