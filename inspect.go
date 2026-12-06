package snowman

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type PackageFilesReport struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	StoreDir    string   `json:"store_dir"`
	Entrypoints []string `json:"entrypoints"`
	Files       []string `json:"files"`
}

type PackageOwnerMatch struct {
	Query           string `json:"query"`
	Package         string `json:"package"`
	Version         string `json:"version"`
	Entrypoint      string `json:"entrypoint,omitempty"`
	MatchedFile     string `json:"matched_file"`
	Launcher        string `json:"launcher,omitempty"`
	ProfileLauncher string `json:"profile_launcher,omitempty"`
	Profile         string `json:"profile"`
}

type PackageWhyReport struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Explicit    bool     `json:"explicit"`
	DeclaredBy  []string `json:"declared_by"`
	DependsOn   []string `json:"depends_on"`
	ProfileName string   `json:"profile"`
}

func renderJSONOutput(value any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return appError("io_error", err.Error())
	}
	return nil
}

func inspectInstalledPackageFiles(paths AppPaths, settings Settings, db Database, spec string) (PackageFilesReport, error) {
	name, version, err := parseFreezeSpec(spec)
	if err != nil {
		return PackageFilesReport{}, err
	}
	key := normalizePackageName(name)
	pkg, ok := packagesForProfile(db, settings.ProfileName)[key]
	if !ok || (version != "" && !versionsEqual(pkg.Version, version)) {
		return PackageFilesReport{}, appError("package_not_installed", spec)
	}
	files := append([]string(nil), pkg.Files...)
	sort.Strings(files)
	entrypoints := append([]string(nil), pkg.Entrypoints...)
	sort.Strings(entrypoints)
	return PackageFilesReport{
		Name:        pkg.Name,
		Version:     pkg.Version,
		StoreDir:    filepath.Join(paths.Store, pkg.Dir),
		Entrypoints: entrypoints,
		Files:       files,
	}, nil
}

func findPackageOwningCommand(paths AppPaths, settings Settings, db Database, target string) ([]PackageOwnerMatch, error) {
	query := strings.TrimSpace(target)
	if query == "" {
		return nil, appError("missing_args", "command or file path is required")
	}
	profileName := strings.TrimSuffix(settings.ProfileName, ".toml")
	packages := packagesForProfile(db, settings.ProfileName)
	keys := make([]string, 0, len(packages))
	for key := range packages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pathQuery := strings.ContainsAny(query, `/\`) || filepath.IsAbs(query) || strings.HasPrefix(query, "payload/")
	cleanQuery := filepath.ToSlash(filepath.Clean(filepath.FromSlash(query)))
	if filepath.IsAbs(query) {
		cleanQuery = filepath.ToSlash(filepath.Clean(query))
	}
	matches := []PackageOwnerMatch{}
	for _, key := range keys {
		pkg := packages[key]
		for _, ep := range pkg.Entrypoints {
			command := filepath.Base(ep)
			launcher := filepath.Join(paths.Bin, command)
			profileLauncher := ""
			if settings.GenerationID != "" {
				profileLauncher, _ = profileLauncherPath(paths, settings.ProfileName, settings.GenerationID, command)
			}
			matched := !pathQuery && query == command
			if pathQuery {
				for _, candidate := range []string{filepath.ToSlash(filepath.Join("payload", strings.TrimPrefix(filepath.ToSlash(ep), "payload/"))), filepath.ToSlash(ep), launcher, profileLauncher} {
					if candidate == "" {
						continue
					}
					if filepath.IsAbs(candidate) {
						if filepath.Clean(candidate) == filepath.Clean(query) {
							matched = true
						}
					} else if filepath.ToSlash(filepath.Clean(filepath.FromSlash(candidate))) == cleanQuery {
						matched = true
					}
				}
			}
			if matched {
				matches = append(matches, PackageOwnerMatch{Query: query, Package: pkg.Name, Version: pkg.Version, Entrypoint: command, MatchedFile: filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(ep)), Launcher: launcher, ProfileLauncher: profileLauncher, Profile: profileName})
				break
			}
		}
		if len(matches) > 0 && matches[len(matches)-1].Package == pkg.Name {
			continue
		}
		for _, file := range pkg.Files {
			clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(file)))
			matched := false
			if pathQuery {
				storePath := filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(clean))
				matched = cleanQuery == clean || cleanQuery == strings.TrimPrefix(clean, "payload/") || filepath.IsAbs(query) && filepath.Clean(query) == filepath.Clean(storePath)
			}
			if matched {
				matches = append(matches, PackageOwnerMatch{Query: query, Package: pkg.Name, Version: pkg.Version, MatchedFile: filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(clean)), Profile: profileName})
				break
			}
		}
	}
	if len(matches) == 0 {
		return nil, appError("package_not_installed", "no installed package owns "+query)
	}
	return matches, nil
}

func inspectPackageReverseDependencies(settings Settings, db Database, spec string) (PackageWhyReport, error) {
	name, version, err := parseFreezeSpec(spec)
	if err != nil {
		return PackageWhyReport{}, err
	}
	targetKey := normalizePackageName(name)
	packages := packagesForProfile(db, settings.ProfileName)
	pkg, ok := packages[targetKey]
	if !ok || (version != "" && !versionsEqual(pkg.Version, version)) {
		return PackageWhyReport{}, appError("package_not_installed", spec)
	}

	explicit := false
	for _, enabledSpec := range settings.Enabled {
		eName, _, parseErr := parsePackageVersion(enabledSpec)
		if parseErr == nil && normalizePackageName(eName) == targetKey {
			explicit = true
			break
		}
	}

	requiredBy := []string{}
	for k, candidate := range packages {
		if k == targetKey {
			continue
		}
		for _, depGroup := range candidate.Dependencies {
			alts, altErr := parseDependencyGroup(depGroup)
			if altErr != nil {
				continue
			}
			for _, alt := range alts {
				if normalizePackageName(alt[0]) == targetKey {
					requiredBy = append(requiredBy, candidate.Name+"=="+candidate.Version)
					break
				}
			}
		}
	}
	sort.Strings(requiredBy)
	deps := append([]string(nil), pkg.Dependencies...)
	sort.Strings(deps)

	return PackageWhyReport{
		Name:        pkg.Name,
		Version:     pkg.Version,
		Explicit:    explicit,
		DeclaredBy:  requiredBy,
		DependsOn:   deps,
		ProfileName: strings.TrimSuffix(settings.ProfileName, ".toml"),
	}, nil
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

func validShellName(shell string) bool {
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "bash", "zsh", "fish":
		return true
	default:
		return false
	}
}

func renderProfileShellEnvironment(paths AppPaths, settings Settings, db Database, shell string) (string, error) {
	shell = strings.ToLower(strings.TrimSpace(shell))
	if !validShellName(shell) {
		return "", appError("invalid_config", "shell must be bash, zsh, or fish")
	}
	packages := packagesForProfile(db, settings.ProfileName)
	manDirs, bashDirs, zshDirs, fishDirs := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, pkg := range packages {
		for _, file := range pkg.Files {
			clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(file)))
			if strings.HasPrefix(clean, "payload/etc/bash_completion.d/") {
				bashDirs[filepath.Join(paths.Store, pkg.Dir, "payload", "etc", "bash_completion.d")] = true
				continue
			}
			if !strings.HasPrefix(clean, "payload/usr/share/") {
				continue
			}
			rel := strings.TrimPrefix(clean, "payload/usr/share/")
			root := filepath.Join(paths.Store, pkg.Dir, "payload", "usr", "share")
			switch {
			case strings.HasPrefix(rel, "man/"):
				manDirs[filepath.Join(root, "man")] = true
			case strings.HasPrefix(rel, "bash-completion/completions/"):
				bashDirs[filepath.Join(root, "bash-completion", "completions")] = true
			case strings.HasPrefix(rel, "zsh/site-functions/"):
				zshDirs[filepath.Join(root, "zsh", "site-functions")] = true
			case strings.HasPrefix(rel, "zsh/vendor-completions/"):
				zshDirs[filepath.Join(root, "zsh", "vendor-completions")] = true
			case strings.HasPrefix(rel, "fish/vendor_completions.d/"):
				fishDirs[filepath.Join(root, "fish", "vendor_completions.d")] = true
			case strings.HasPrefix(rel, "fish/completions/"):
				fishDirs[filepath.Join(root, "fish", "completions")] = true
			}
		}
	}
	manPaths, bashPaths, zshPaths, fishPaths := sortedPathKeys(manDirs), sortedPathKeys(bashDirs), sortedPathKeys(zshDirs), sortedPathKeys(fishDirs)
	var out strings.Builder
	if shell == "fish" {
		if len(manPaths) > 0 {
			fmt.Fprintf(&out, "set -gx MANPATH %s $MANPATH;\n", fishQuote(strings.Join(manPaths, ":")+":"))
		}
		if len(fishPaths) > 0 {
			for _, dir := range fishPaths {
				fmt.Fprintf(&out, "set -p fish_complete_path %s;\n", fishQuote(dir))
			}
		}
		return out.String(), nil
	}
	if len(manPaths) > 0 {
		fmt.Fprintf(&out, "export MANPATH=%s:${MANPATH-};\n", shellQuote(strings.Join(manPaths, ":")))
	}
	if shell == "zsh" && len(zshPaths) > 0 {
		for _, dir := range zshPaths {
			fmt.Fprintf(&out, "fpath=( %s $fpath );\n", shellQuote(dir))
		}
	} else if shell == "bash" {
		for _, dir := range bashPaths {
			pattern := shellQuote(dir) + "/*"
			fmt.Fprintf(&out, "for _snowman_completion in %s; do [ -f \"$_snowman_completion\" ] && . \"$_snowman_completion\"; done; unset _snowman_completion;\n", pattern)
		}
	}
	return out.String(), nil
}

func sortedPathKeys(paths map[string]bool) []string {
	result := make([]string, 0, len(paths))
	for path := range paths {
		result = append(result, path)
	}
	sort.Strings(result)
	return result
}

func fishQuote(value string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(value, "\\", "\\\\"), "'", "\\'") + "'"
}

func renderShellCompletion(shell string) (string, error) {
	cmds := "help version doctor clean completion install remove update list search shellenv info show files owns why rdepends freeze unfreeze frozen env channel profiles store"
	flags := "-h --help -n --dry-run -y --yes --refresh --installed --json --version --debug --profile --keyring"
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
    env) COMPREPLY=( $(compgen -W "install i remove r update u list l search s shellenv info show files owns why rdepends freeze f unfreeze uf frozen lf" -- "$cur") ) ;;
    channel) COMPREPLY=( $(compgen -W "install remove list fetch" -- "$cur") ) ;;
    profiles) COMPREPLY=( $(compgen -W "list install remove use switch default generations rollback prune update" -- "$cur") ) ;;
    store) COMPREPLY=( $(compgen -W "gc" -- "$cur") ) ;;
    completion) COMPREPLY=( $(compgen -W "bash zsh fish" -- "$cur") ) ;;
  esac
}
complete -F _snowman_completions snowman
`, flags, cmds), nil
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
    env) compadd install i remove r update u list l search s shellenv info show files owns why rdepends freeze f unfreeze uf frozen lf ;;
    channel) compadd install remove list fetch ;;
    profiles) compadd list install remove use switch default generations rollback prune update ;;
    store) compadd gc ;;
    completion) compadd bash zsh fish ;;
  esac
}
compdef _snowman snowman
`, cmds, flags), nil
	case "fish":
		var b strings.Builder
		b.WriteString("# Fish completions for snowman\n")
		for _, c := range strings.Fields(cmds) {
			fmt.Fprintf(&b, "complete -c snowman -n '__fish_use_subcommand' -a '%s'\n", c)
		}
		for _, group := range []struct{ name, actions string }{
			{"env", "install remove update list search shellenv info show files owns why rdepends freeze unfreeze frozen"},
			{"channel", "install remove list fetch"},
			{"profiles", "list install remove use switch default generations rollback prune update"},
			{"store", "gc"},
			{"completion", "bash zsh fish"},
		} {
			for _, action := range strings.Fields(group.actions) {
				fmt.Fprintf(&b, "complete -c snowman -n '__fish_seen_subcommand_from %s' -a '%s'\n", group.name, action)
			}
		}
		for _, f := range strings.Fields(flags) {
			if strings.HasPrefix(f, "--") {
				fmt.Fprintf(&b, "complete -c snowman -l '%s'\n", strings.TrimPrefix(f, "--"))
			} else if strings.HasPrefix(f, "-") {
				fmt.Fprintf(&b, "complete -c snowman -s '%s'\n", strings.TrimPrefix(f, "-"))
			}
		}
		return b.String(), nil
	default:
		return "", appError("invalid_config", "unsupported shell "+shell+"; expected bash, zsh, or fish")
	}
}
