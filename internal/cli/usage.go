package cli

import (
	"fmt"
	"os"
	"strings"
)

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

// formatUsageLine renders one compact help entry with a two-space gap
// before its description. The root help uses formatUsageTable instead.
func formatUsageLine(name, args, desc string, colored bool) string {
	var b strings.Builder
	b.WriteString(styleUsage(name, colorUsageCyan, colored))
	if args != "" {
		b.WriteByte(' ')
		b.WriteString(styleUsage(args, colorUsageGray, colored))
	}
	if desc != "" {
		b.WriteString("  ")
		b.WriteString(styleUsage(desc, colorUsageGray, colored))
	}
	b.WriteByte('\n')
	return b.String()
}

func formatUsageTable(entries []usageEntry, colored bool) string {
	indent := "  "
	column := 0
	for _, entry := range entries {
		label := entry.name
		if entry.args != "" {
			label += " " + entry.args
		}
		if len(label) > column {
			column = len(label)
		}
	}
	descriptionColumn := len(indent) + column + 2
	width := terminalColumns()
	descriptionWidth := width - descriptionColumn
	if descriptionWidth < 1 {
		descriptionWidth = 1
	}

	var b strings.Builder
	for _, entry := range entries {
		label := entry.name
		if entry.args != "" {
			label += " " + entry.args
		}
		b.WriteString(indent)
		b.WriteString(styleUsage(label, colorUsageCyan, colored))
		if entry.desc != "" {
			b.WriteString(strings.Repeat(" ", column-len(label)+2))
			lines := wrapUsageDescription(entry.desc, descriptionWidth)
			b.WriteString(styleUsage(lines[0], colorUsageGray, colored))
			for _, line := range lines[1:] {
				b.WriteByte('\n')
				b.WriteString(strings.Repeat(" ", descriptionColumn))
				b.WriteString(styleUsage(line, colorUsageGray, colored))
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func wrapUsageDescription(description string, width int) []string {
	words := strings.Fields(description)
	if len(words) == 0 {
		return nil
	}
	lines := []string{words[0]}
	for _, word := range words[1:] {
		last := len(lines) - 1
		if len(lines[last])+1+len(word) > width {
			lines = append(lines, word)
		} else {
			lines[last] += " " + word
		}
	}
	return lines
}

func formatUsageParagraph(value string, colored bool) string {
	indent := "  "
	width := terminalColumns() - len(indent)
	if width < 1 {
		width = 1
	}
	var b strings.Builder
	for _, line := range wrapUsageDescription(value, width) {
		b.WriteString(indent)
		b.WriteString(styleUsage(line, colorUsageGray, colored))
		b.WriteByte('\n')
	}
	return b.String()
}

func formatUsage(colored bool) string {
	return formatUsageMode(colored, false)
}

// formatUsageFull renders the complete flat command list (help all).
func formatUsageFull(colored bool) string {
	return formatUsageMode(colored, true)
}

func formatUsageMode(colored bool, full bool) string {
	var b strings.Builder
	b.WriteString(styleUsage("Environment and channel package manager.", colorUsageBright, colored))
	b.WriteString("\n\n")
	b.WriteString(styleUsage("Usage:", colorUsageHeading, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("snowman", colorUsageBright, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("[options]", colorUsageCyan, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("<command> [argument]", colorUsageGray, colored))
	b.WriteString("\n\n")

	b.WriteString(styleUsage("Commands:", colorUsageHeading, colored))
	b.WriteByte('\n')
	if full {
		// Top-level commands are ordinary commands (like help/version,
		// which have no grouped form): bare doctor/clean/self-update/
		// shellenv and the env shortcuts are listed inline in Commands
		// with no Aliases block and no deprecation labelling.
		commands := []usageEntry{
			{name: "help"}, {name: "version"},
			{name: "doctor"},
			{name: "clean"},
			{name: "self-update", args: "[--check]"},
			{name: "spkg-key"},
			{name: "shellenv", args: "<bash|zsh|fish>"},
			{name: "completion", args: "<bash|zsh|fish>"},
		}
		commands = append(commands, cliAliasUsageEntries()...)
		for _, definition := range cliCommandDefinitions {
			commands = append(commands, usageEntry{name: definition.Name, args: definition.Args})
		}
		b.WriteString(formatUsageTable(commands, colored))
	} else {
		groups := []usageEntry{
			{name: "env", args: "<command>", desc: "install, remove, update, list, list-store, search, info, files, freeze"},
			{name: "channel", args: "<command>", desc: "install, remove, list, fetch"},
			{name: "profiles", args: "<command>", desc: "list, install, use, show, generations, rollback, update, diff"},
			{name: "store", args: "<command>", desc: "gc"},
			{name: "system", args: "<command>", desc: "doctor, clean, self-update, spkg-key"},
			{name: "help", args: "[topic]", desc: "show help for a group or command ('help all' lists every command)"},
			{name: "version", desc: "show version"},
			{name: "shellenv", args: "<bash|zsh|fish>", desc: "print shell environment setup"},
			{name: "completion", args: "<bash|zsh|fish>", desc: "generate shell completion"},
		}
		b.WriteString(formatUsageTable(groups, colored))
		b.WriteByte('\n')
		b.WriteString(styleUsage("Shortcuts:", colorUsageHeading, colored))
		b.WriteByte('\n')
		b.WriteString(formatUsageParagraph("install, remove, update, search, info, show, files, owns, why, rdepends, freeze, unfreeze, frozen, catalogs, doctor, clean, self-update", colored))
	}
	b.WriteByte('\n')

	b.WriteString(styleUsage("Options:", colorUsageHeading, colored))
	b.WriteByte('\n')
	profileEntry := flagHelpEntries["--profile"]
	b.WriteString(formatUsageTable([]usageEntry{profileEntry}, colored))
	b.WriteByte('\n')
	// Flags grouped by scope (uv-style subsections instead of one
	// flat block): package operations, output control, global.
	flagGroups := []struct {
		title  string
		tokens []string
	}{
		{"Package options:", []string{"--dry-run", "--yes", "--refresh", "--installed", "--gc", "--no-deps", "--reinstall", "--force"}},
		{"Output options:", []string{"--json", "--quiet", "--no-color"}},
		{"Global options:", []string{"--help", "--keyring", "--name", "--format", "--version", "--debug"}},
	}
	for gi, group := range flagGroups {
		if gi > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(styleUsage(group.title, colorUsageHeading, colored))
		b.WriteByte('\n')
		entries := make([]usageEntry, 0, len(group.tokens))
		for _, token := range group.tokens {
			entries = append(entries, flagHelpEntries[token])
		}
		b.WriteString(formatUsageTable(entries, colored))
	}
	b.WriteString("\n")
	b.WriteString(styleUsage("Use 'snowman help <group>', 'snowman help <command>', or 'snowman help all' for details.", colorUsageGray, colored))
	return strings.TrimSuffix(b.String(), "\n")
}

// flagHelpEntries maps each flag token to the help entry shared by the
// global Flags block and per-command help (single source of truth for
// flag descriptions; the gated-per-command set lives in the contract).
var flagHelpEntries = map[string]usageEntry{
	"--help":      {name: "-h, --help", desc: "show this message and exit"},
	"--dry-run":   {name: "-n, --dry-run", desc: "preview supported package changes without writing state"},
	"--yes":       {name: "-y, --yes", desc: "skip supported interactive confirmation prompts"},
	"--refresh":   {name: "--refresh", desc: "bypass cached repository indexes and locks; profiles update resolves exact versions against the live index"},
	"--keyring":   {name: "--keyring path", desc: "scope a keyring to a channel (channel install)"},
	"--name":      {name: "--name name", desc: "set custom channel name (channel install)"},
	"--format":    {name: "--format apt|spkg", desc: "set channel format (channel install; default apt)"},
	"--suite":     {name: "--suite suite", desc: "set APT distribution/suite (channel install; default stable)"},
	"--installed": {name: "--installed", desc: "filter search results to installed packages"},
	"--gc":        {name: "--gc", desc: "run store garbage collection after profiles prune"},
	"--json":      {name: "--json", desc: "emit JSON for supported queries"},
	"--no-deps":   {name: "--no-deps", desc: "skip the dependency closure (install/remove exactly the named packages)"},
	"--reinstall": {name: "--reinstall", desc: "reinstall even if the same version is already installed"},
	"--force":     {name: "--force", desc: "allow downgrade and overwrite past conflict guards"},
	"--quiet":     {name: "-q, --quiet", desc: "suppress progress output; errors and final result only"},
	"--no-color":  {name: "--no-color", desc: "disable ANSI colors for this run"},
	"--version":   {name: "--version", desc: "show version and exit"},
	"--debug":     {name: "--debug", desc: "write diagnostic details to ~/snow/logs/debug.log"},
	"--profile":   {name: "--profile", args: "NAME", desc: "target an environment profile (supported env commands)"},
	"--check":     {name: "--check", desc: "report available updates without installing (system self-update)"},
}

func renderUsage(file *os.File) {
	fmt.Fprintln(file, formatUsage(terminalColorsEnabled(file)))
}

// groupDescriptions is shared by group usage and per-command help.
var groupDescriptions = map[string]string{
	"env":      "Manage environment packages",
	"channel":  "Manage channel sources",
	"profiles": "Manage environment profiles",
	"store":    "Inspect and maintain the local package store",
	"system":   "System diagnostics, cleanup, and keyring repair",
}

func formatGroupUsage(topic string, colored bool) string {
	group := strings.ToLower(strings.TrimSpace(topic))
	if _, ok := topLevelEnvShortcuts[group]; ok {
		group = "env"
	}
	if group == "doctor" || group == "clean" {
		group = "system"
	}
	if group != "env" && group != "channel" && group != "profiles" && group != "store" && group != "system" {
		return formatUsageFull(colored)
	}
	groupDesc := groupDescriptions[group]
	var b strings.Builder
	if groupDesc != "" {
		b.WriteString(styleUsage(groupDesc+".", colorUsageBright, colored))
		b.WriteString("\n\n")
	}
	b.WriteString(styleUsage("Usage:", colorUsageHeading, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("snowman", colorUsageBright, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage(group, colorUsageCyan, colored))
	b.WriteString(styleUsage(" <action> [argument]", colorUsageGray, colored))
	b.WriteString("\n\n")
	b.WriteString(styleUsage("Commands:", colorUsageHeading, colored))
	b.WriteByte('\n')
	for _, definition := range cliGroupDefinitions(group) {
		b.WriteString(formatUsageLine(definition.Name, definition.Args, "", colored))
	}
	if group == "system" {
		b.WriteString(formatUsageLine("doctor", "", "", colored))
		b.WriteString(formatUsageLine("clean", "", "", colored))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// commandFlagTokens lists the flags accepted by the given command in
// display order. Every entry is derived from a contract boolean so
// per-command help (spec 02 §D) cannot drift from the gating block in
// cli.go. -h/--help and --debug are accepted everywhere; --no-color is
// never gated (NoColor is true for every definition).
func commandFlagTokens(definition cliCommandDefinition) []string {
	tokens := []string{"--help"}
	if definition.DryRun {
		tokens = append(tokens, "--dry-run")
	}
	if definition.Yes {
		tokens = append(tokens, "--yes")
	}
	if definition.Refresh {
		tokens = append(tokens, "--refresh")
	}
	if definition.JSON {
		tokens = append(tokens, "--json")
	}
	if definition.Profile {
		tokens = append(tokens, "--profile")
	}
	if definition.Installed {
		tokens = append(tokens, "--installed")
	}
	if definition.GC {
		tokens = append(tokens, "--gc")
	}
	if definition.Keyring {
		tokens = append(tokens, "--keyring")
	}
	if definition.ChannelName {
		tokens = append(tokens, "--name")
	}
	if definition.Format {
		tokens = append(tokens, "--format")
	}
	if definition.Suite {
		tokens = append(tokens, "--suite")
	}
	if definition.NoDeps {
		tokens = append(tokens, "--no-deps")
	}
	if definition.Reinstall {
		tokens = append(tokens, "--reinstall")
	}
	if definition.Force {
		tokens = append(tokens, "--force")
	}
	if definition.Quiet {
		tokens = append(tokens, "--quiet")
	}
	if definition.NoColor {
		tokens = append(tokens, "--no-color")
	}
	tokens = append(tokens, "--debug")
	if definition.Check {
		tokens = append(tokens, "--check")
	}
	return tokens
}

// formatCommandHelp renders per-command help: a Usage line built from
// the contract Name/Args, a Flags block listing only that command's
// accepted flags (descriptions shared with the global help through
// flagHelpEntries), and an Example line when the contract provides one.
func formatCommandHelp(definition cliCommandDefinition, colored bool) string {
	var b strings.Builder
	if desc, ok := groupDescriptions[definition.Group]; ok {
		b.WriteString(styleUsage(desc+".", colorUsageBright, colored))
		b.WriteString("\n\n")
	}
	b.WriteString(styleUsage("Usage:", colorUsageHeading, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("snowman", colorUsageBright, colored))
	b.WriteByte(' ')
	usage := definition.Name
	if definition.Args != "" {
		usage += " " + definition.Args
	}
	b.WriteString(styleUsage(usage, colorUsageCyan, colored))
	b.WriteString("\n\n")
	b.WriteString(styleUsage("Flags:", colorUsageHeading, colored))
	b.WriteByte('\n')
	for _, token := range commandFlagTokens(definition) {
		entry := flagHelpEntries[token]
		b.WriteString(formatUsageLine(entry.name, entry.args, entry.desc, colored))
	}
	if definition.Example != "" {
		b.WriteString("\n")
		b.WriteString(styleUsage("Example:", colorUsageHeading, colored))
		b.WriteString("\n")
		b.WriteString(formatUsageLine(definition.Example, "", "", colored))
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
		return fmt.Sprintf("%.2f KiB", float64(size)/float64(kib))
	default:
		return fmt.Sprintf("%d B", size)
	}
}
