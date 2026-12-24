package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/console"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/profilefiles"
)

const resetColor = "\033[0m"

const (
	colorProgressWhite  = "37"
	colorUsageLightGray = "2"
	// colorErrorPrefix is the dim gray (ANSI 2) used for the "error:"
	// prefix and summary labels — same gray as the "Resolved" verb in
	// operation summaries (single canonical gray for status text).
	colorErrorPrefix  = "2"
	colorUsageHeading = "38;2;138;178;204"
	colorUsageCyan    = "96"
	colorUsageBright  = "97"
	colorUsageGray    = "37"
	colorTrackMuted   = "30;2"
	colorResetFg      = "\033[39m"
	// C-6: tick aligned with the 80ms spinner frame interval. At 40ms
	// half the ticks drew byte-identical (coalesced) frames while still
	// contending on progress.mu; 80ms halves that lock churn with no
	// visible difference (spinner glyphs only change every 80ms).
	// Residual: progress.mu is still held during the terminal write in
	// drawLinesLocked — snapshot-and-write-after-unlock was rejected
	// here because the pause/abort/complete clear-draw sequencing makes
	// lock-free writes order-unsafe without an extra write serializer.
	progressTickInterval = 80 * time.Millisecond
	spinnerFrameInterval = 80 * time.Millisecond
	// progressWidthCacheTTL bounds how long a live progress instance reuses
	// its cached terminal width between TIOCGWINSZ ioctls (PERF-12). A
	// terminal resize is reflected within this window.
	progressWidthCacheTTL = 500 * time.Millisecond
	snowWidth             = 5
	snowDelay             = 180 * time.Millisecond
)

func terminalColumns() int {
	if cols, _, ok := queryTerminalSize(os.Stdout); ok && cols > 0 {
		return cols
	}
	if raw := strings.TrimSpace(os.Getenv("COLUMNS")); raw != "" {
		if cols, err := strconv.Atoi(raw); err == nil && cols > 0 {
			return cols
		}
	}
	return 80
}

// Flags lane F3 (spec 02 §A): run-scoped output settings set by runCLI
// from the parsed --quiet/-q and --no-color flags. Package-level (rather
// than threaded through every render helper) to match the existing
// uv* render-function pattern; runCLI resets them on every invocation.
// Tests that bypass runCLI must reset via t.Cleanup.
var (
	outputNoColor bool
	outputQuiet   bool
)

func uvColorsEnabled() bool {
	return terminalColorsEnabled(os.Stdout)
}

func terminalColorsEnabled(file *os.File) bool {
	if file == nil || outputNoColor || os.Getenv("NO_COLOR") != "" {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func renderErrorTree(w io.Writer, headline, cause, correction string, colored bool) {
	console.RenderErrorTree(w, headline, cause, correction, colored)
}

func renderWarningTree(w io.Writer, headline, cause, correction string, colored bool) {
	console.RenderWarningTree(w, headline, cause, correction, colored)
}

// uvHeading is the canonical heading/label style: installer truecolor
// blue (138,178,204) via colorUsageHeading, no bold.
func uvHeading(value string) string {
	return styleUsage(value, colorUsageHeading, uvColorsEnabled())
}

// uvBright is the canonical value style: bright white (97), no bold.
func uvBright(value string) string {
	return styleUsage(value, colorUsageBright, uvColorsEnabled())
}

func uvDim(value string) string {
	return styleUsage(value, colorUsageLightGray, uvColorsEnabled())
}

func uvPackageRef(name, version string) string {
	// B/W display form: package name in bright white (97), the
	// `#version` suffix in regular gray (37) — name reads whiter
	// than its version. Never the legacy `name==version` spelling.
	return styleUsage(name, colorUsageBright, uvColorsEnabled()) + styleUsage("#"+version, colorUsageGray, uvColorsEnabled())
}

// uvSummaryLabel is the dim-gray label style for install/remove/
// update summary lines — same gray as `error:` and "Resolved".
func uvSummaryLabel(value string) string {
	return styleUsage(value, colorErrorPrefix, uvColorsEnabled())
}

func uvPackageChange(action string, pkg InstalledPackage) string {
	return formatPackageChange(action, pkg, uvColorsEnabled())
}

func formatPackageChange(action string, pkg InstalledPackage, colored bool) string {
	// New installs use bold cyan; update and removal markers retain their
	// neutral styles.
	marker, color := "+", colorUsageBright
	switch action {
	case "Update", "Reinstall":
		marker, color = "~", colorUsageBright
	case "Downgrade":
		marker, color = "~", colorUsageBright
	case "Remove":
		marker, color = "-", colorErrorPrefix
	}
	if colored && action == "Install" {
		return fmt.Sprintf(" %s %s",
			styleUsage(marker, "1;"+colorUsageHeading, true),
			styleUsage(pkg.Name, colorUsageHeading, true)+styleUsage("#"+pkg.Version, colorUsageBright, true))
	}
	if colored {
		return fmt.Sprintf(" \033[%sm%s%s %s", color, marker, colorResetFg, uvPackageRef(pkg.Name, pkg.Version))
	}
	return fmt.Sprintf(" %s %s#%s", marker, pkg.Name, pkg.Version)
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

func formatSummaryLine(verb string, count int, duration time.Duration) string {
	spent := formatOperationDuration(duration)
	label := packageCountLabel(count)
	if uvColorsEnabled() {
		return fmt.Sprintf("\033[2m%s \033[%sm%s\033[0m \033[2min %s\033[0m\033[0m", verb, colorUsageBright, label, spent)
	}
	return fmt.Sprintf("%s %s in %s", verb, label, spent)
}

func statusCodeStyleColored(code string, status int, colored bool) string {
	color := colorErrorPrefix
	switch {
	case status >= 200 && status < 300:
		color = colorUsageBright
	case status >= 300 && status < 400:
		color = colorUsageGray
	}
	return styleUsage(code, color, colored)
}

// formatPackageRefList renders name#version strings with uvPackageRef
// (parity between the declares/depends-on branches); entries without a
// "#" separator stay verbatim bright so qualified three-part refs are
// preserved untouched.
func formatPackageRefList(refs []string) string {
	formatted := make([]string, 0, len(refs))
	for _, dep := range refs {
		if n, v, ok := strings.Cut(dep, "#"); ok && !strings.Contains(v, "#") {
			formatted = append(formatted, uvPackageRef(n, v))
		} else {
			formatted = append(formatted, uvBright(dep))
		}
	}
	return strings.Join(formatted, ", ")
}

func renderResolved(count int, elapsed time.Duration) {
	renderResolvedTo(os.Stdout, count, elapsed)
}

func renderResolvedTo(writer io.Writer, count int, elapsed time.Duration) {
	if outputQuiet {
		// Flags lane F3: the "Resolved N packages" line is progress
		// narration, not the final result; suppressed under --quiet.
		return
	}
	if count == 0 {
		fmt.Fprintln(writer, uvDim("No packages to resolve."))
		return
	}
	fmt.Fprintln(writer, formatSummaryLine("Resolved", count, elapsed))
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
	fmt.Fprintf(writer, "%s %s:\n", uvDim("Would apply changes to"), uvBright(packageCountLabel(len(ordered))))
	for _, item := range ordered {
		fmt.Fprintln(writer, uvPackageChange(item.Action, item.Package))
		renderMaintainerScriptNoticeTo(writer, item)
	}
	if dl := app.TotalDownloadSize(ordered); dl > 0 {
		fmt.Fprintf(writer, "%s %s\n", uvDim("Download size:"), uvBright(formatHumanBytes(dl)))
	}
}

func renderRollbackPackageChanges(packages []PackageTransactionItem, elapsed time.Duration) {
	renderPackageChangesToWithRemoveVerb(os.Stdout, packages, elapsed, "Removed from profile")
}

func renderPackageChangesTo(writer io.Writer, packages []PackageTransactionItem, elapsed time.Duration) {
	renderPackageChangesToWithRemoveVerb(writer, packages, elapsed, "Uninstalled")
}

func renderPackageChangesToWithRemoveVerb(writer io.Writer, packages []PackageTransactionItem, elapsed time.Duration, removeVerb string) {
	if len(packages) == 0 {
		return
	}
	ordered := append([]PackageTransactionItem(nil), packages...)
	sort.Slice(ordered, func(i, j int) bool {
		return strings.ToLower(ordered[i].Package.Name) < strings.ToLower(ordered[j].Package.Name)
	})
	verb := map[string]string{
		"Install":   "Installed",
		"Update":    "Updated",
		"Downgrade": "Downgraded",
		"Reinstall": "Reinstalled",
		"Remove":    removeVerb,
	}[ordered[0].Action]
	if verb == "" {
		verb = "Installed"
	}
	for _, item := range ordered[1:] {
		if item.Action != ordered[0].Action {
			verb = "Applied changes to"
			break
		}
	}
	fmt.Fprintln(writer, formatSummaryLine(verb, len(ordered), elapsed))
	for _, item := range ordered {
		fmt.Fprintln(writer, uvPackageChange(item.Action, item.Package))
		renderMaintainerScriptNoticeTo(writer, item)
	}
}

// renderMaintainerScriptNoticeTo renders the "scripts are not
// executed" note for one install-like item. Coverage (residuals
// Item 4 recon): every summary flow funnels through here —
// install/remove/autoremove (renderPackageChangesTo), dry-run
// (renderDryRunChangesTo), env update and profiles update
// (renderEnvironmentUpdateResultTo / renderUpdateResultTo, both via
// renderPackageChangesTo), rollback (renderRollbackPackageChanges),
// and no-download installs (renderInstallNoopTo). Remove items are
// excluded (nothing was installed). --quiet deliberately does NOT
// suppress this notice: --quiet silences progress narration only
// (renderResolvedTo, progress objects), while summaries stay
// visible — and "maintainer scripts never execute" is
// result-relevant safety information, not narration. The mutating
// ops are not --json commands; their JSON-free summaries carry the
// notice as text, and env info exposes the same fact as a field.
func renderMaintainerScriptNoticeTo(writer io.Writer, item PackageTransactionItem) {
	if len(item.Package.MaintainerScripts) == 0 || item.Action == "Remove" {
		return
	}
	fmt.Fprintf(writer, "%s %s: maintainer scripts (%s) are not executed.\n",
		uvSummaryLabel("Note:"), uvPackageRef(item.Package.Name, item.Package.Version),
		strings.Join(item.Package.MaintainerScripts, ", "))
}

func renderInstallNoop(plan app.PackageInstallPlan) {
	renderInstallNoopTo(os.Stdout, plan)
}

func renderInstallNoopTo(writer io.Writer, plan app.PackageInstallPlan) {
	// Maintainer-script notice (residuals Item 4 gap): a
	// no-download install is still an install of the root's
	// scripts — the summary must not silently skip the notice
	// just because no package changed.
	notice := func(pkg InstalledPackage) {
		renderMaintainerScriptNoticeTo(writer, PackageTransactionItem{Action: "Install", Package: pkg})
	}
	if len(plan.Roots) > 1 {
		for _, root := range plan.Roots {
			switch {
			case root.HadPrevious && root.Root.Dir == root.Previous.Dir && !root.ExplicitlyAdded:
				fmt.Fprintf(writer, "%s %s\n", uvSummaryLabel("Already up to date:"), uvPackageRef(root.Root.Name, root.Root.Version))
			case root.HadPrevious && root.Root.Dir == root.Previous.Dir:
				fmt.Fprintf(writer, "%s %s to the profile; package files were already available.\n", uvSummaryLabel("Added"), uvPackageRef(root.Root.Name, root.Root.Version))
			default:
				fmt.Fprintf(writer, "%s %s; no download was needed.\n", uvDim("Using stored files for"), uvPackageRef(root.Root.Name, root.Root.Version))
			}
			notice(root.Root)
		}
		return
	}
	if plan.HadPrevious && plan.Root.Dir == plan.Previous.Dir && !plan.ExplicitlyAdded {
		fmt.Fprintf(writer, "%s %s\n", uvSummaryLabel("Already up to date:"), uvPackageRef(plan.Root.Name, plan.Root.Version))
		notice(plan.Root)
		return
	}
	if plan.HadPrevious && plan.Root.Dir == plan.Previous.Dir {
		fmt.Fprintf(writer, "%s %s to the profile; package files were already available.\n", uvSummaryLabel("Added"), uvPackageRef(plan.Root.Name, plan.Root.Version))
		notice(plan.Root)
		return
	}
	fmt.Fprintf(writer, "%s %s; no download was needed.\n", uvDim("Using stored files for"), uvPackageRef(plan.Root.Name, plan.Root.Version))
	notice(plan.Root)
}

func renderUpdateResultTo(writer io.Writer, plan app.PackageUpdatePlan, elapsed time.Duration) {
	if len(plan.Changes) == 0 {
		if plan.ResolvedCount == 0 {
			fmt.Fprintln(writer, uvDim("No packages to update."))
			return
		}
		fmt.Fprintln(writer, uvDim("No updates available."))
		return
	}
	renderPackageChangesTo(writer, plan.Changes, elapsed)
}

func renderEnvironmentUpdateResultTo(writer io.Writer, plan app.EnvUpdatePlan, elapsed time.Duration) {
	// env update is store-wide: it applies in every referencing
	// profile, not just the loaded one.
	if plan.TargetCount == 0 {
		fmt.Fprintf(writer, "%s %s in the store.\n", uvDim("No packages from channel"), uvBright(plan.Channel))
	} else if len(plan.Changes) > 0 {
		renderPackageChangesTo(writer, plan.Changes, elapsed)
	} else if len(plan.Frozen) > 0 || len(plan.Unavailable) > 0 {
		fmt.Fprintln(writer, uvDim("No package updates were applied."))
	} else {
		fmt.Fprintf(writer, "%s\n", uvDim("No updates available in the store."))
	}
	for _, pkg := range plan.Frozen {
		fmt.Fprintf(writer, "%s %s\n", uvDim("Skipped frozen:"), uvPackageRef(pkg.Name, pkg.Version))
	}
	for _, pkg := range plan.Unavailable {
		fmt.Fprintf(writer, "%s %s\n", uvDim("Unavailable in channel:"), uvPackageRef(pkg.Name, pkg.Version))
	}
}

func renderSimpleSuccess(action, name, version string) {
	item := name
	if version != "" {
		item = uvPackageRef(name, version)
	}
	fmt.Printf("%s %s\n", uvSummaryLabel(action), item)
}

func renderActionSuccess(action, subject, detail string) {
	// Canonical success line mirroring renderSimpleSuccess (the
	// freeze/unfreeze style): dim summary label, bright-white subject,
	// dim detail. This also resolves the dry-run split personality:
	// "[dry-run] Would ..." actions now render dim like the
	// "[dry-run] No changes were made." trailer beneath them.
	if detail == "" {
		fmt.Printf("%s %s\n", uvSummaryLabel(action), uvBright(subject))
		return
	}
	fmt.Printf("%s %s %s\n", uvSummaryLabel(action), uvBright(subject), uvDim(detail))
}

func renderPackageListing(lines []string) {
	colored := uvColorsEnabled()
	for _, line := range lines {
		fmt.Println(formatPackageListingLine(line, colored))
	}
}

func formatPackageListingLine(line string, colored bool) string {
	packageStyle := colorUsageHeading
	if base, suffix, ok := strings.Cut(line, " [frozen]"); ok && suffix == "" {
		return stylePackageListingRef(base, packageStyle, colored) + " " + styleUsage("[frozen]", colorUsageGray, colored)
	}
	return stylePackageListingRef(line, packageStyle, colored)
}

func stylePackageListingRef(value, packageStyle string, colored bool) string {
	name, version, ok := strings.Cut(value, "#")
	if !ok {
		return styleUsage(value, packageStyle, colored)
	}
	return styleUsage(name, packageStyle, colored) + styleUsage("#"+version, colorUsageBright, colored)
}

func renderChannelFetch(entry Channel, status ChannelStatus) {
	colored := uvColorsEnabled()
	field := func(label, value string) {
		if value != "" {
			fmt.Printf("  %s %s\n", styleUsage(label+":", colorUsageHeading, colored), styleUsage(value, colorUsageBright, colored))
		}
	}
	fmt.Println(styleUsage("Channel: "+entry.Name, colorUsageHeading, colored))
	field("URL", entry.URL)
	if status.Status != 0 || status.Reason != "" {
		field("Status", strings.TrimSpace(fmt.Sprintf("%d %s", status.Status, status.Reason)))
	}
	field("Type", status.ContentType)
	if status.Status != 0 || status.Reason != "" {
		field("Packages", fmt.Sprintf("%d", status.PackageCount))
		field("Fetched in", formatOperationDuration(time.Duration(status.ElapsedMS)*time.Millisecond))
	}
	if status.FinalURL != "" && status.FinalURL != entry.URL {
		field("Final URL", status.FinalURL)
	}
}

// warningSeen dedupes identical warning messages within one CLI
// invocation: a single run loads the profile more than once
// (bootstrap + gate re-reads), and identical warnings must not
// repeat. Reset per RunCLI; direct loader calls in tests bypass
// this sink and are unaffected.
var warningSeen = map[string]bool{}

func resetWarningDedupe() {
	warningSeen = map[string]bool{}
}

func reportWarning(message string) {
	if warningSeen[message] {
		return
	}
	warningSeen[message] = true
	renderWarningTree(os.Stderr, message, "", "", terminalColorsEnabled(os.Stderr))
}

// reportWarningTree is reportWarning for the full warning-tree form
// (headline + cause + correction), deduped on the composite message.
func reportWarningTree(headline, cause, correction string) {
	key := headline + "\x00" + cause + "\x00" + correction
	if warningSeen[key] {
		return
	}
	warningSeen[key] = true
	renderWarningTree(os.Stderr, headline, cause, correction, terminalColorsEnabled(os.Stderr))
}

// closestKnownFlag suggests a known flag for an unknown_flag error
// (spec 02 §B.5) when the offending token, sans dashes, is a near
// miss: within Levenshtein distance 2 of a known flag token of
// comparable length, or sharing a prefix of at least 5 characters with
// one. The prefix rule exists because the pure distance-2 rule cannot
// reach the canonical example --no-dependency -> --no-deps (7 edits
// apart), while the length floor keeps short noise such as -z from
// matching -h/-n/-y/-q at distance 1. Far tokens (--invalidflag,
// --no-reqimuirements) match neither rule and keep byte-identical
// output. Returns "" when nothing is close enough.
func closestKnownFlag(code, detail string) string {
	if code != "unknown_flag" {
		return ""
	}
	token := strings.TrimLeft(detail, "-")
	if token == "" {
		return ""
	}
	bestPrefix, bestPrefixLen := "", 0
	for _, candidate := range knownFlagTokens {
		known := strings.TrimLeft(candidate, "-")
		if n := commonPrefixLen(token, known); n >= 5 && n > bestPrefixLen {
			bestPrefix, bestPrefixLen = candidate, n
		}
	}
	if bestPrefix != "" {
		return bestPrefix
	}
	best, bestDistance := "", 3 // distance <= 2 qualifies
	for _, candidate := range knownFlagTokens {
		known := strings.TrimLeft(candidate, "-")
		if len(token) < 3 || len(known) < 3 {
			continue
		}
		if d := levenshtein(token, known); d < bestDistance {
			best, bestDistance = candidate, d
		}
	}
	return best
}

func commonPrefixLen(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// levenshtein is a local byte-level edit distance (stdlib only; the
// flag vocabulary is ASCII).
func levenshtein(a, b string) int {
	if a == b {
		return 0
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del, ins, sub := prev[j]+1, curr[j-1]+1, prev[j-1]+cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func reportError(ctx context.Context, err error) int {
	return reportErrorWithCorrection(ctx, err, "")
}

func reportErrorWithCorrection(ctx context.Context, err error, correction string) int {
	if err == nil {
		return 0
	}
	logDebugError(debugLoggerFromContext(ctx), err)
	if errors.Is(err, context.Canceled) {
		cause := ""
		if appErr, ok := apperrors.As(err); ok {
			cause = appErr.Detail
		}
		renderErrorTree(os.Stderr, "Interrupted.", cause, correction, terminalColorsEnabled(os.Stderr))
		return 130
	}
	appErr, ok := apperrors.As(err)
	if !ok {
		// Uncoded (e.g. fmt.Errorf) error: keep the internal_error headline
		// and exit code, but preserve the original message as detail instead
		// of discarding it (it was previously only in the debug log).
		appErr = &apperrors.AppError{Code: apperrors.CodeInternalError, Detail: err.Error()}
	}
	colored := terminalColorsEnabled(os.Stderr)
	headline, cause := appErr.Headline(), appErr.Detail
	// The tree's cause slot carries a REASON, never a bare echo of
	// the user's input. Several legacy detail payloads are pure
	// echoes (the token, the raw spec, or a bare identifier);
	// normalize the echo-shaped ones into a real cause sentence
	// here, at the single rendering choke point, so every call
	// site benefits without folding into a one-liner. Unknown-*
	// tokens keep the headline-parenthesis form (they identify the
	// offending input, and the correction line carries the fix).
	switch appErr.Code {
	case apperrors.CodeUnknownFlag, apperrors.CodeUnknownCommand, apperrors.CodeUnknownSubcommand:
		if cause != "" {
			headline += " (" + cause + ")"
			cause = ""
		}
	case apperrors.CodePackageNotFound:
		if cause != "" {
			cause = "package " + cause + " was not found in any configured channel"
		}
	case apperrors.CodeVersionNotFound:
		if cause != "" && !strings.Contains(cause, ";") {
			cause = "version " + cause + " was not found in any configured channel"
		}
	case apperrors.CodeChannelNotFound:
		if cause != "" {
			cause = "channel " + cause + " is not configured in channels.json"
		}
	case apperrors.CodeProfileNotFound:
		if cause != "" {
			cause = "profile " + cause + " does not exist"
		}
	case apperrors.CodePackageNotInstalled:
		if cause != "" {
			cause = "package " + cause + " is not installed in the active profile"
		}
	case "invalid_env_install_format", "invalid_env_update_format",
		"invalid_env_remove_format", "invalid_package_spec":
		// Detail is the raw user-typed spec, echoed verbatim. Name
		// it as the offending input instead of repeating it bare.
		if cause != "" {
			cause = "invalid package specification: " + cause
		}
	}
	if apperrors.IsUsageCode(appErr.Code) {
		hint := "run 'snowman help' for usage"
		switch appErr.Code {
		case "invalid_env_install_format":
			hint = "expected format: [repo#]package#version"
		case "invalid_env_update_format":
			hint = "expected format: [repo#]package#latest"
		case "invalid_env_remove_format":
			hint = "expected format: [repo#]package#version or [repo#]package#latest"
		case "invalid_package_spec":
			hint = "expected format: [repo#]package#version"
		}
		if suggestion := closestKnownFlag(appErr.Code, appErr.Detail); suggestion != "" {
			hint = "did you mean " + suggestion + "? (run 'snowman help' for usage)"
		}
		if correction != "" {
			hint = correction
		}
		renderErrorTree(os.Stderr, headline, cause, hint, colored)
		return 2
	}
	// Post-usage hints for non-usage codes (D4): same whole-line-gray
	// rendering and stderr destination as the error/usage lines; exit
	// code stays 1. Shared codes (not_found, http_error,
	// checksum_mismatch, invalid_json) are deliberately operation-neutral
	// so SPKG repository and package operations share the same advice.
	var hint string
	switch appErr.Code {
	case "network_error":
		hint = "check your internet connection, then try again"
	case "timeout":
		hint = "your connection may be slow; try again in a few minutes"
	case "not_found":
		hint = "check the name and version, or try again later"
	case "http_error":
		hint = "wait a few minutes, then try again"
	case "redirect_rejected":
		hint = "do not retry on this network; try again on a trusted connection"
	case "checksum_mismatch":
		hint = "the download may have been corrupted; try again"
	case "invalid_json":
		hint = "try again in a few minutes"
	case "binary_conflict":
		// PROFILE-P3 package-vs-package destination collisions name
		// both owners in the detail ("bin/x owned by a#p, b#v");
		// foreign-file conflicts keep the bare-name detail, no hint.
		if strings.Contains(appErr.Detail, " owned by ") {
			hint = "remove one of the conflicting packages from the profile, or fix the package that ships the same file"
		}
	case "invalid_config":
		// PROFILE-P1 profile-gate refusals name the offending
		// entries (and the profile file) in the detail; other
		// invalid_config errors (channels, markers) keep no hint.
		if strings.Contains(appErr.Detail, "duplicate package in profile") ||
			strings.Contains(appErr.Detail, "enabled entry must be name#version") ||
			strings.Contains(appErr.Detail, "must be a concrete name#version") {
			hint = "edit the profile file named above to fix the enabled entries, then try again"
		}
	}
	if correction != "" {
		hint = correction
	}
	renderErrorTree(os.Stderr, headline, cause, hint, colored)
	return 1
}

func renderSearchResults(results []SearchResult) {
	colored := uvColorsEnabled()
	if len(results) == 0 {
		fmt.Println(styleUsage("No matching packages found.", colorUsageLightGray, colored))
		return
	}
	// Grouped listing like `pkg search`, colored like info.py:
	// blue "<Channel> channel:" headings, then one `name#version`
	// line per package at column zero in bright white (97), with a
	// gray [installed] suffix. No indentation/alignment.
	order := []string{}
	byChannel := map[string][]SearchResult{}
	for _, item := range results {
		if _, seen := byChannel[item.Channel]; !seen {
			order = append(order, item.Channel)
		}
		byChannel[item.Channel] = append(byChannel[item.Channel], item)
	}
	for _, channel := range order {
		fmt.Println(styleUsage(channelHeading(channel), colorUsageHeading, colored))
		for _, item := range byChannel[channel] {
			fmt.Println(formatSearchResultLine(item, colored))
		}
	}
}

func formatSearchResultLine(item SearchResult, colored bool) string {
	line := styleUsage(item.Name+"#"+item.Version, colorUsageBright, colored)
	if item.Installed {
		line += " " + styleUsage("[installed]", colorUsageGray, colored)
	}
	return line
}

// channelHeading renders a search group heading: first letter
// capitalized, e.g. "termux" -> "Termux channel:".
func channelHeading(channel string) string {
	if channel == "" {
		return "Channel:"
	}
	first, rest := channel[:1], channel[1:]
	if first >= "a" && first <= "z" {
		first = strings.ToUpper(first)
	}
	return first + rest + " channel:"
}

func renderPackageInfo(info PackageInfo) {
	colored := uvColorsEnabled()
	// Layout per info.py demo: blue label+colon, single space,
	// bright-white value; lists are a blue heading followed by
	// bright-white items at column zero. No padding, no bold codes
	// beyond the plain bright colors themselves.
	printField := func(label, value string) {
		if value == "" {
			return
		}
		fmt.Printf("%s %s\n", styleUsage(label+":", colorUsageHeading, colored), styleUsage(value, colorUsageBright, colored))
	}
	printInlineList := func(label string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Printf("%s %s\n",
			styleUsage(label+":", colorUsageHeading, colored),
			styleUsage(strings.Join(items, ", "), colorUsageBright, colored))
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
	if info.Dependencies != "" {
		deps := []string{}
		for _, dep := range strings.Split(info.Dependencies, ",") {
			if dep = strings.TrimSpace(dep); dep != "" {
				deps = append(deps, dep)
			}
		}
		printInlineList("Depends", deps)
	}
	if len(info.MaintainerScripts) > 0 {
		// Scripts are listed for visibility only — they are never
		// executed (INT-01), same fact the install summaries note.
		fmt.Printf("%s %s %s\n",
			styleUsage("Maintainer scripts:", colorUsageHeading, colored),
			styleUsage(strings.Join(info.MaintainerScripts, ", "), colorUsageBright, colored),
			styleUsage("(never executed)", colorUsageLightGray, colored))
	}

	printInlineList("Versions", info.AvailableVersions)
	if info.Description != "" {
		lines := []string{}
		for _, line := range strings.Split(info.Description, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				lines = append(lines, line)
			}
		}
		if len(lines) > 0 {
			fmt.Printf("%s %s\n", styleUsage("Description:", colorUsageHeading, colored), styleUsage(lines[0], colorUsageBright, colored))
			for _, line := range lines[1:] {
				fmt.Println(styleUsage(line, colorUsageBright, colored))
			}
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

func confirmProfileRemoval(opts app.ExecutionOptions) error {
	return confirmProfileRemovalIO(opts, os.Stdin, os.Stdout, isInteractiveFile(os.Stdin) && isInteractiveFile(os.Stdout))
}

func confirmProfileRemovalIO(opts app.ExecutionOptions, in io.Reader, out io.Writer, interactive bool) error {
	if opts.DryRun || opts.Yes {
		return nil
	}
	if !interactive {
		return appError("operation_cancelled", "confirmation required in non-interactive mode")
	}
	fmt.Fprintf(out, "%s ", uvHeading("Confirm profile deletion? y/N:"))
	reader := bufio.NewReader(in)
	line, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return appError("operation_cancelled", "aborted by user")
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer != "y" && answer != "yes" {
		return appError("operation_cancelled", "aborted by user")
	}
	return nil
}

func confirmStoreGC(report app.StoreGCReport, opts app.ExecutionOptions) error {
	return confirmStoreGCIO(report, opts, os.Stdin, os.Stdout, isInteractiveFile(os.Stdin) && isInteractiveFile(os.Stdout), false)
}

// confirmStoreGCRequired is confirmStoreGC for profiles prune --gc:
// the same preview prompt, but a non-interactive invocation without
// --yes is refused instead of proceeding silently (the audit W2
// asymmetry: prune --gc deleted where store gc asked).
func confirmStoreGCRequired(report app.StoreGCReport, opts app.ExecutionOptions) error {
	return confirmStoreGCIO(report, opts, os.Stdin, os.Stdout, isInteractiveFile(os.Stdin) && isInteractiveFile(os.Stdout), true)
}

func confirmStoreGCIO(report app.StoreGCReport, opts app.ExecutionOptions, in io.Reader, out io.Writer, interactive bool, requireConfirmation bool) error {
	if opts.DryRun || opts.Yes || report.RemovedItems == 0 {
		return nil
	}
	if !interactive {
		if requireConfirmation {
			return appError("operation_cancelled", "confirmation required in non-interactive mode")
		}
		return nil
	}
	fmt.Fprintf(out, "%s %d items (%s)\n", uvDim("Would clean"), report.RemovedItems, uvBright(formatHumanBytes(report.ReclaimedBytes)))
	fmt.Fprintf(out, "%s ", uvHeading("Proceed? [Y/n]"))
	reader := bufio.NewReader(in)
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
	fmt.Printf("%s (%s)\n",
		uvPackageRef(report.Name, report.Version),
		styleUsage(report.StoreDir, colorUsageLightGray, colored),
	)
	for _, f := range report.Files {
		// Column-zero bright-cyan list items, like env info lists.
		fmt.Println(styleUsage(f, colorUsageCyan, colored))
	}
}

func renderPackageOwnerMatches(matches []PackageOwnerMatch) {
	colored := uvColorsEnabled()
	for _, m := range matches {
		fmt.Printf("%s is owned by %s (profile: %s)\n",
			styleUsage(m.Query, colorUsageBright, colored),
			uvPackageRef(m.Package, m.Version),
			styleUsage(m.Profile, colorUsageGray, colored),
		)
		fmt.Println(styleUsage(m.MatchedFile, colorUsageCyan, colored))
		if m.Launcher != "" {
			fmt.Printf("%s %s\n", styleUsage("launcher:", colorUsageHeading, colored), styleUsage(m.Launcher, colorUsageBright, colored))
		}
		if m.ProfileLauncher != "" {
			fmt.Printf("%s %s\n", styleUsage("profile launcher:", colorUsageHeading, colored), styleUsage(m.ProfileLauncher, colorUsageBright, colored))
		}
	}
}

func renderPackageWhyReport(report PackageWhyReport) {
	colored := uvColorsEnabled()
	fmt.Printf("%s (profile: %s)\n",
		uvPackageRef(report.Name, report.Version),
		styleUsage(report.ProfileName, colorUsageLightGray, colored),
	)
	if report.Explicit {
		fmt.Println(styleUsage("explicitly requested in profile", colorErrorPrefix, colored))
	}
	if len(report.DeclaredBy) > 0 {
		fmt.Printf("%s %s\n", styleUsage("declares dependency on:", colorUsageHeading, colored), formatPackageRefList(report.DeclaredBy))
	} else if !report.Explicit {
		fmt.Println(styleUsage("no installed packages declare a dependency on it", colorUsageLightGray, colored))
	}
	if len(report.DependsOn) > 0 {
		fmt.Printf("%s %s\n", styleUsage("depends on:", colorUsageHeading, colored), formatPackageRefList(report.DependsOn))
	}
}

func renderProfileGenerations(paths AppPaths, name string) error {
	generations, current, err := config.ListProfileGenerations(paths, name)
	if err != nil {
		return err
	}
	if len(generations) == 0 {
		fmt.Println(uvDim("No generations."))
		return nil
	}
	// Canonical field lines per generation (channel-list style):
	// heading-color label+colon, single space, bright value, column
	// zero, no padding. The displayed number is the effective sequence
	// (B9), identical to the selector number ResolveGenerationSelector
	// accepts; legacy generations display their derived virtual seq.
	colored := uvColorsEnabled()
	field := func(label, value string) {
		fmt.Printf("%s %s\n", styleUsage(label+":", colorUsageHeading, colored), styleUsage(value, colorUsageBright, colored))
	}
	for index, generation := range generations {
		marker := ""
		if generation.ID == current {
			marker = " (current)"
		}
		rootLabel := "roots"
		if len(generation.Enabled) == 1 {
			rootLabel = "root"
		}
		field("Generation", fmt.Sprintf("%d", profilefiles.EffectiveSeq(generation, int64(index+1))))
		field("ID", generation.ID+marker)
		field("Created", generation.CreatedAt.UTC().Format("2006-01-02 15:04:05 MST"))
		field("Roots", fmt.Sprintf("%d %s", len(generation.Enabled), rootLabel))
	}
	return nil
}

func renderProfiles(paths AppPaths, readOnly ...bool) error {
	inspectOnly := len(readOnly) > 0 && readOnly[0]
	profiles, defaultProfile, currentProfile, err := config.ListProfilesWithOptions(paths, inspectOnly)
	if err != nil {
		return err
	}
	// Orphaned generations (generations dir without a declaration
	// file) are visible here so users can see/manage the leftover
	// state; they are not selectable profiles (see
	// config.ListOrphanGenerationProfileNames).
	orphans, err := config.ListOrphanGenerationProfileNames(paths)
	if err != nil {
		return err
	}
	if len(profiles) == 0 && len(orphans) == 0 {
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
			fmt.Printf("%s %s\n", uvBright(name), styleUsage("("+strings.Join(markers, ", ")+")", colorUsageGray, uvColorsEnabled()))
		} else {
			fmt.Println(uvBright(name))
		}
	}
	for _, name := range orphans {
		fmt.Printf("%s %s\n", uvBright(name), styleUsage("(orphaned generations)", colorUsageGray, uvColorsEnabled()))
	}
	return nil
}

// doctorTag renders one doctor status tag on the B/W ladder:
// ok bright (97), warn gray (37), fail dim (2, same as `error:`).
func doctorTag(status app.DoctorCheckStatus, colored bool) string {
	switch status {
	case app.DoctorWarn:
		return styleUsage("[warn]", colorUsageGray, colored)
	case app.DoctorFail:
		return styleUsage("[fail]", colorErrorPrefix, colored)
	default:
		return styleUsage("[ok]", colorUsageBright, colored)
	}
}

func renderDoctorReport(report app.DoctorReport) int {
	colored := uvColorsEnabled()
	// B/W ladder, tags at column zero with a single-space separator
	// (no fake padding column): ok bright (97), warn gray (37),
	// fail dim (2) — the same dim as `error:`. No red/green/yellow.
	for _, item := range report.Items {
		tag := doctorTag(item.Status, colored)
		label := styleUsage(item.Label, colorUsageBright, colored)
		if item.Detail != "" {
			fmt.Printf("%s %s (%s)\n", tag, label, styleUsage(item.Detail, colorUsageLightGray, colored))
		} else {
			fmt.Printf("%s %s\n", tag, label)
		}
	}
	if report.Failures > 0 {
		return 1
	}
	return 0
}

func renderStoreGCReport(report app.StoreGCReport) {
	colored := uvColorsEnabled()
	prefix := "Cleaned"
	if report.DryRun {
		prefix = "Would clean"
	}
	// Canonical summary style (formatSummaryLine): dim verb, bright
	// count and size — no blue-bold, no bold.
	fmt.Printf("%s %s items (%s)\n",
		styleUsage(prefix, colorErrorPrefix, colored),
		styleUsage(fmt.Sprintf("%d", report.RemovedItems), colorUsageBright, colored),
		styleUsage(formatHumanBytes(report.ReclaimedBytes), colorUsageBright, colored),
	)
}
