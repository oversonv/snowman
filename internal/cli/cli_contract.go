package cli

// cliCommandDefinition is the single source of truth for command syntax,
// argument cardinality, option support, help and shell completion.

type cliAliasDefinition struct {
	Display string
	Words   []string
	Args    string
	Group   string
	Action  string
}

// cliAliasDefinitions is the single source for top-level env commands
// (shortcuts), their help entries, and their completion entries. They are
// ordinary top-level commands in help, not a separate Aliases section.
var cliAliasDefinitions = []cliAliasDefinition{
	{Display: "install", Words: []string{"install"}, Args: "[<repo>#]<package>#<version>...", Group: "env", Action: "install"},
	{Display: "remove", Words: []string{"remove"}, Args: "[<repo>#]<package>#<version|latest>...", Group: "env", Action: "remove"},
	{Display: "update", Words: []string{"update"}, Args: "[<repo>#]<package|all>#latest", Group: "env", Action: "update"},
	{Display: "search", Words: []string{"search"}, Args: "[--installed] [channel#]query...", Group: "env", Action: "search"},
	{Display: "info, show", Words: []string{"info", "show"}, Args: "[<repo>#]<package>#<version>", Group: "env", Action: "info"},
	{Display: "files", Words: []string{"files"}, Args: "[<repo>#]<package>#<version>", Group: "env", Action: "files"},
	{Display: "owns", Words: []string{"owns"}, Args: "<command|path>", Group: "env", Action: "owns"},
	{Display: "why, rdepends", Words: []string{"why", "rdepends"}, Args: "[<repo>#]<package>#<version>", Group: "env", Action: "why"},
	{Display: "freeze", Words: []string{"freeze"}, Args: "[<repo>#]<package>#<version>", Group: "env", Action: "freeze"},
	{Display: "unfreeze", Words: []string{"unfreeze"}, Args: "[<repo>#]<package>#<version>", Group: "env", Action: "unfreeze"},
	{Display: "frozen", Words: []string{"frozen"}, Group: "env", Action: "frozen"},
	{Display: "catalogs", Words: []string{"catalogs"}, Group: "env", Action: "catalogs"},
}

type cliCommandDefinition struct {
	Name        string
	Group       string
	Action      string
	Args        string
	MinArgs     int
	MaxArgs     int // -1 means unbounded
	Mutating    bool
	DryRun      bool
	Yes         bool
	Refresh     bool
	JSON        bool
	Installed   bool
	Profile     bool
	Keyring     bool
	ChannelName bool
	GC          bool
	// Flags lane F1 (spec 02 §A): gated per command like DryRun/Yes.
	NoDeps    bool
	Reinstall bool
	Force     bool
	Quiet     bool
	// NoColor is accepted by every command and is never gated (like
	// --debug); it is set to true for all definitions in init().
	NoColor bool
	// Check is accepted only by system self-update (spec 02 §B.2).
	Check bool
	// Example is an optional one-line example rendered by command help.
	Example string
}

// quietCommands: all mutating commands plus the read-only queries listed in
// spec 02 §A. env shellenv (prints an eval script), env catalogs, and
// system doctor deliberately stay quiet:false.
var quietCommandNames = map[string]bool{
	"env install": true, "env remove": true, "env update": true,
	"env freeze": true, "env unfreeze": true,
	"env list": true, "env list-store": true, "env search": true, "env info": true, "env show": true,
	"env files": true, "env owns": true, "env why": true, "env rdepends": true,
	"env frozen":      true,
	"channel install": true, "channel remove": true, "channel list": true, "channel fetch": true,
	"profiles list": true, "profiles install": true, "profiles default": true,
	"profiles remove": true, "profiles use": true, "profiles switch": true,
	"profiles generations": true, "profiles show": true, "profiles rollback": true,
	"profiles prune": true, "profiles update": true, "profiles diff": true,
	"profiles clone": true, "profiles edit": true, "env autoremove": true,
	"store gc": true, "system clean": true, "system self-update": true,
}

var cliCommandDefinitions = []cliCommandDefinition{
	{Name: "env install", Group: "env", Action: "install", Args: "[<repo>#]<package>#<version>...", MinArgs: 1, MaxArgs: -1, Mutating: true, DryRun: true, Yes: true, Refresh: true, Profile: true, NoDeps: true, Reinstall: true, Force: true, Example: "snowman env install spkg#neofetch#latest"},
	{Name: "env remove", Group: "env", Action: "remove", Args: "[<repo>#]<package>#<version|latest>...", MinArgs: 1, MaxArgs: -1, Mutating: true, DryRun: true, Yes: true, Profile: true, NoDeps: true, Example: "snowman env remove neofetch#latest"},
	{Name: "env list", Group: "env", Action: "list", MinArgs: 0, MaxArgs: 0, JSON: true, Profile: true},
	{Name: "env list-store", Group: "env", Action: "list-store", MinArgs: 0, MaxArgs: 0, JSON: true, Profile: true},
	{Name: "env search", Group: "env", Action: "search", Args: "[--installed] [channel#]query...", MinArgs: 0, MaxArgs: -1, JSON: true, Installed: true, Refresh: true, Profile: true, Example: "snowman env search spkg#python"},
	{Name: "env shellenv", Group: "env", Action: "shellenv", Args: "<bash|zsh|fish>", MinArgs: 1, MaxArgs: 1, Profile: true},
	{Name: "env info", Group: "env", Action: "info", Args: "[<repo>#]<package>#<version>", MinArgs: 1, MaxArgs: 1, JSON: true, Refresh: true, Profile: true},
	{Name: "env show", Group: "env", Action: "show", Args: "[<repo>#]<package>#<version>", MinArgs: 1, MaxArgs: 1, JSON: true, Refresh: true, Profile: true},
	{Name: "env files", Group: "env", Action: "files", Args: "[<repo>#]<package>#<version>", MinArgs: 1, MaxArgs: 1, JSON: true, Profile: true},
	{Name: "env owns", Group: "env", Action: "owns", Args: "<command|path>", MinArgs: 1, MaxArgs: 1, JSON: true, Profile: true},
	{Name: "env why", Group: "env", Action: "why", Args: "[<repo>#]<package>#<version>", MinArgs: 1, MaxArgs: 1, JSON: true, Profile: true},
	{Name: "env rdepends", Group: "env", Action: "rdepends", Args: "[<repo>#]<package>#<version>", MinArgs: 1, MaxArgs: 1, JSON: true, Profile: true},
	{Name: "env freeze", Group: "env", Action: "freeze", Args: "[<repo>#]<package>#<version>", MinArgs: 1, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true, Profile: true},
	{Name: "env unfreeze", Group: "env", Action: "unfreeze", Args: "[<repo>#]<package>#<version>", MinArgs: 1, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true, Profile: true},
	{Name: "env frozen", Group: "env", Action: "frozen", MinArgs: 0, MaxArgs: 0, JSON: true, Profile: true},
	{Name: "env catalogs", Group: "env", Action: "catalogs", MinArgs: 0, MaxArgs: 0, JSON: true},
	{Name: "env update", Group: "env", Action: "update", Args: "[<repo>#]<package|all>#latest", MinArgs: 1, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true, Refresh: true, Profile: true},
	{Name: "env autoremove", Group: "env", Action: "autoremove", MinArgs: 0, MaxArgs: 0, Mutating: true, DryRun: true, Yes: true, Profile: true, Example: "snowman env autoremove"},

	{Name: "channel install", Group: "channel", Action: "install", Args: "[--keyring path] [--name name] <spkg-channel-url>...", MinArgs: 1, MaxArgs: -1, Mutating: true, DryRun: true, Yes: true, Keyring: true, ChannelName: true, Force: true, Example: "snowman channel install https://oversonv.github.io/snowpkg"},
	{Name: "channel remove", Group: "channel", Action: "remove", Args: "<name>...", MinArgs: 1, MaxArgs: -1, Mutating: true, DryRun: true, Yes: true, Force: true, Example: "snowman channel remove example"},
	{Name: "channel list", Group: "channel", Action: "list", MinArgs: 0, MaxArgs: 0, JSON: true},
	{Name: "channel fetch", Group: "channel", Action: "fetch", Args: "[name|all]", MinArgs: 0, MaxArgs: 1, JSON: true, Refresh: true},

	{Name: "profiles list", Group: "profiles", Action: "list", MinArgs: 0, MaxArgs: 0, JSON: true},
	{Name: "profiles install", Group: "profiles", Action: "install", Args: "<name>", MinArgs: 1, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true, Example: "snowman profiles install work"},
	{Name: "profiles default", Group: "profiles", Action: "default", Args: "<name>", MinArgs: 1, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true},
	{Name: "profiles remove", Group: "profiles", Action: "remove", Args: "<name>", MinArgs: 1, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true, Example: "snowman profiles remove work"},
	{Name: "profiles use", Group: "profiles", Action: "use", Args: "<name>", MinArgs: 1, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true},
	{Name: "profiles switch", Group: "profiles", Action: "switch", Args: "<name>", MinArgs: 1, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true},
	{Name: "profiles generations", Group: "profiles", Action: "generations", Args: "<name>", MinArgs: 1, MaxArgs: 1, JSON: true},
	{Name: "profiles show", Group: "profiles", Action: "show", Args: "<name> [generation-number|id]", MinArgs: 1, MaxArgs: 2, JSON: true},
	{Name: "profiles rollback", Group: "profiles", Action: "rollback", Args: "<name> [generation-number|id]", MinArgs: 1, MaxArgs: 2, Mutating: true, DryRun: true, Yes: true},
	{Name: "profiles prune", Group: "profiles", Action: "prune", Args: "<name> [keep-count>=1] [--gc]", MinArgs: 1, MaxArgs: 2, Mutating: true, DryRun: true, Yes: true, GC: true},
	{Name: "profiles update", Group: "profiles", Action: "update", Args: "[name]", MinArgs: 0, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true, Refresh: true, NoDeps: true},
	{Name: "profiles diff", Group: "profiles", Action: "diff", Args: "<name> [genA] [genB] (defaults: genA=current genB=previous, or current with one selector)", MinArgs: 1, MaxArgs: 3, JSON: true, Example: "snowman profiles diff work 1 2"},
	{Name: "profiles clone", Group: "profiles", Action: "clone", Args: "<src> <dst>", MinArgs: 2, MaxArgs: 2, Mutating: true, DryRun: true, Yes: true, Example: "snowman profiles clone work play"},
	{Name: "profiles edit", Group: "profiles", Action: "edit", Args: "<name>", MinArgs: 1, MaxArgs: 1, Mutating: true, Example: "snowman profiles edit work"},

	{Name: "store gc", Group: "store", Action: "gc", MinArgs: 0, MaxArgs: 0, Mutating: true, DryRun: true, Yes: true},
	{Name: "system doctor", Group: "system", Action: "doctor", MinArgs: 0, MaxArgs: 0, JSON: true},
	{Name: "system clean", Group: "system", Action: "clean", MinArgs: 0, MaxArgs: 0, Mutating: true, DryRun: true, Yes: true},
	{Name: "system self-update", Group: "system", Action: "self-update", Args: "[--check]", MinArgs: 0, MaxArgs: 1, Mutating: true, DryRun: true, Yes: true, JSON: true, Check: true},
	{Name: "system spkg-key", Group: "system", Action: "spkg-key", MinArgs: 0, MaxArgs: 0, Mutating: true, Quiet: true, Example: "snowman spkg-key"},
}

var (
	commandDefinitionsByName = map[string]cliCommandDefinition{}
	commandArgumentCounts    = map[string]int{}
	dryRunMutatingCommands   = map[string]bool{}
	yesAllowedCommands       = map[string]bool{}
	refreshAllowedCommands   = map[string]bool{}
	jsonOutputCommands       = map[string]bool{}
)

func init() {
	for _, alias := range cliAliasDefinitions {
		if alias.Group != "env" {
			continue
		}
		for _, word := range alias.Words {
			topLevelEnvShortcuts[word] = alias.Action
		}
	}
	// Flags lane F1 (spec 02 §A): --no-color is accepted by every
	// command and never gated; --quiet follows the spec §A matrix
	// (all mutating commands plus the listed read-only queries).
	for i := range cliCommandDefinitions {
		definition := &cliCommandDefinitions[i]
		definition.NoColor = true
		if quietCommandNames[definition.Name] {
			definition.Quiet = true
		}
	}
	for _, definition := range cliCommandDefinitions {
		commandDefinitionsByName[definition.Name] = definition
		commandArgumentCounts[definition.Name] = definition.MinArgs
		if definition.DryRun {
			dryRunMutatingCommands[definition.Name] = true
		}
		if definition.Yes {
			yesAllowedCommands[definition.Name] = true
		}
		if definition.Refresh {
			refreshAllowedCommands[definition.Name] = true
		}
		if definition.JSON {
			jsonOutputCommands[definition.Name] = true
		}
	}
}

func cliDefinition(command string) (cliCommandDefinition, bool) {
	definition, ok := commandDefinitionsByName[command]
	return definition, ok
}

func isMutatingCommand(command string) bool {
	definition, ok := cliDefinition(command)
	return ok && definition.Mutating
}

func cliGroupDefinitions(group string) []cliCommandDefinition {
	var result []cliCommandDefinition
	for _, definition := range cliCommandDefinitions {
		if definition.Group == group {
			result = append(result, definition)
		}
	}
	return result
}

func cliCompletionActions(group string) []string {
	var result []string
	for _, definition := range cliCommandDefinitions {
		if definition.Group == group {
			result = append(result, definition.Action)
		}
	}
	for _, alias := range cliAliasDefinitions {
		if alias.Group != group {
			continue
		}
		for _, word := range alias.Words {
			if len(word) <= 2 {
				result = append(result, word)
			}
		}
	}
	return result
}

func cliTopLevelCompletionWords() []string {
	words := []string{"help", "version", "doctor", "clean", "self-update", "spkg-key", "completion", "shellenv", "env", "channel", "profiles", "store", "system"}
	for _, alias := range cliAliasDefinitions {
		words = append(words, alias.Words...)
	}
	seen := map[string]bool{}
	unique := make([]string, 0, len(words))
	for _, word := range words {
		if !seen[word] {
			seen[word] = true
			unique = append(unique, word)
		}
	}
	return unique
}

// commandSpecUsageCode maps package-spec commands to their canonical syntax
// error. It keeps missing/extra arguments on the same exit-2 path as malformed
// package specifications and guarantees a command-specific usage hint.
func commandSpecUsageCode(command string) string {
	switch command {
	case "env install", "env info", "env show":
		return "invalid_env_install_format"
	case "env update":
		return "invalid_env_update_format"
	case "env remove":
		return "invalid_env_remove_format"
	case "env freeze", "env unfreeze", "env files", "env why", "env rdepends":
		return "invalid_package_spec"
	default:
		return ""
	}
}

func cliAliasUsageEntries() []usageEntry {
	entries := make([]usageEntry, 0, len(cliAliasDefinitions))
	for _, alias := range cliAliasDefinitions {
		entries = append(entries, usageEntry{name: alias.Display, args: alias.Args})
	}
	return entries
}
