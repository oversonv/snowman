package cli

import (
	"fmt"
	"strings"
)

// knownFlagTokens is the single source for the shell-completion flag
// list and for unknown-flag did-you-mean suggestions (closestKnownFlag
// in output.go). Keep both consumers in sync by editing only this list.
var knownFlagTokens = []string{
	"-h", "--help", "-n", "--dry-run", "-y", "--yes", "-q", "--quiet",
	"--refresh", "--installed", "--json", "--version", "--debug",
	"--profile", "--keyring", "--name", "--format", "--gc", "--check",
	"--no-deps", "--reinstall", "--force", "--no-color",
}

func renderShellCompletion(shell string) (string, error) {
	cmds := strings.Join(cliTopLevelCompletionWords(), " ")
	flags := strings.Join(knownFlagTokens, " ")
	groupActions := map[string]string{
		"env":        strings.Join(cliCompletionActions("env"), " "),
		"channel":    strings.Join(cliCompletionActions("channel"), " "),
		"profiles":   strings.Join(cliCompletionActions("profiles"), " "),
		"store":      strings.Join(cliCompletionActions("store"), " "),
		"system":     strings.Join(cliCompletionActions("system"), " "),
		"completion": "bash zsh fish",
	}
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "bash":
		return fmt.Sprintf(`_snowman_completions() {
  local cur prev
  COMPREPLY=()
  cur="${COMP_WORDS[COMP_CWORD]}"
  prev="${COMP_WORDS[COMP_CWORD-1]}"
  if [[ "$cur" == -* ]]; then
    COMPREPLY=( $(compgen -W "%s" -- "$cur") )
    return 0
  fi
  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "%s" -- "$cur") )
    return 0
  fi
  case "${COMP_WORDS[1]}" in
    env) COMPREPLY=( $(compgen -W "%s" -- "$cur") ) ;;
    channel) COMPREPLY=( $(compgen -W "%s" -- "$cur") ) ;;
    profiles) COMPREPLY=( $(compgen -W "%s" -- "$cur") ) ;;
    store) COMPREPLY=( $(compgen -W "%s" -- "$cur") ) ;;
    system) COMPREPLY=( $(compgen -W "%s" -- "$cur") ) ;;
    completion) COMPREPLY=( $(compgen -W "%s" -- "$cur") ) ;;
  esac
}
complete -F _snowman_completions snowman
`, flags, cmds, groupActions["env"], groupActions["channel"], groupActions["profiles"], groupActions["store"], groupActions["system"], groupActions["completion"]), nil
	case "zsh":
		return fmt.Sprintf(`#compdef snowman
_snowman() {
  local -a commands flags
  commands=(%s)
  flags=(%s)
  if [[ "$words[CURRENT]" == -* ]]; then
    compadd -a flags
    return
  fi
  if (( CURRENT == 2 )); then
    compadd -a commands
    return
  fi
  case "$words[2]" in
    env) compadd %s ;;
    channel) compadd %s ;;
    profiles) compadd %s ;;
    store) compadd %s ;;
    system) compadd %s ;;
    completion) compadd %s ;;
  esac
}
compdef _snowman snowman
`, cmds, flags, groupActions["env"], groupActions["channel"], groupActions["profiles"], groupActions["store"], groupActions["system"], groupActions["completion"]), nil
	case "fish":
		var b strings.Builder
		b.WriteString("# Fish completions for snowman\n")
		for _, command := range cliTopLevelCompletionWords() {
			fmt.Fprintf(&b, "complete -c snowman -n '__fish_use_subcommand' -a '%s'\n", command)
		}
		for _, group := range []string{"env", "channel", "profiles", "store", "system", "completion"} {
			actions := strings.Fields(groupActions[group])
			guard := fmt.Sprintf("__fish_seen_subcommand_from %s; and not __fish_seen_subcommand_from %s", group, strings.Join(actions, " "))
			for _, action := range actions {
				fmt.Fprintf(&b, "complete -c snowman -n '%s' -a '%s'\n", guard, action)
			}
		}
		for _, flag := range strings.Fields(flags) {
			if strings.HasPrefix(flag, "--") {
				fmt.Fprintf(&b, "complete -c snowman -l '%s'\n", strings.TrimPrefix(flag, "--"))
			} else if strings.HasPrefix(flag, "-") {
				fmt.Fprintf(&b, "complete -c snowman -s '%s'\n", strings.TrimPrefix(flag, "-"))
			}
		}
		return b.String(), nil
	default:
		return "", appError("invalid_args", "unsupported shell "+shell+"; expected bash, zsh, or fish")
	}
}
