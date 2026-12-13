package snowman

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
		{name: "help"}, {name: "version"}, {name: "doctor"}, {name: "clean"},
		{name: "completion", args: "<bash|zsh|fish>"},
	}
	for _, definition := range cliCommandDefinitions {
		commands = append(commands, usageEntry{name: definition.Name, args: definition.Args})
	}
	b.WriteString(styleUsage("Commands:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range commands {
		b.WriteString(formatUsageLine(entry.name, entry.args, "", 0, colored))
	}
	b.WriteByte('\n')

	aliases := cliAliasUsageEntries()
	b.WriteString(styleUsage("Aliases:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range aliases {
		b.WriteString(formatUsageLine(entry.name, entry.args, entry.desc, 34, colored))
	}
	b.WriteByte('\n')

	b.WriteString(styleUsage("Options:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	b.WriteString(formatUsageLine("--profile", "NAME", "target an environment profile (supported env commands)", 16, colored))
	b.WriteByte('\n')
	flags := []usageEntry{
		{name: "-h, --help", desc: "show this message and exit"},
		{name: "-n, --dry-run", desc: "preview supported package changes without writing state"},
		{name: "-y, --yes", desc: "skip supported interactive confirmation prompts"},
		{name: "--refresh", desc: "bypass cached repository indexes for supported queries"},
		{name: "--keyring path", desc: "scope a keyring to a channel (channel install)"},
		{name: "--name name", desc: "set custom channel name (channel install)"},
		{name: "--installed", desc: "filter search results to installed packages"},
		{name: "--json", desc: "emit JSON for supported queries"},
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
	if _, ok := topLevelEnvShortcuts[group]; ok {
		group = "env"
	}
	if group == "doctor" || group == "clean" {
		group = "system"
	}
	if group != "env" && group != "channel" && group != "profiles" && group != "store" && group != "system" {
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
	for _, definition := range cliGroupDefinitions(group) {
		b.WriteString(formatUsageLine(definition.Name, definition.Args, "", 0, colored))
	}
	if group == "system" {
		b.WriteString(formatUsageLine("doctor", "", "alias for system doctor", 0, colored))
		b.WriteString(formatUsageLine("clean", "", "alias for system clean", 0, colored))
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
