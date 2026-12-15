package app

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

func InspectInstalledPackageFiles(paths platform.AppPaths, settings domain.Settings, db domain.Database, spec string) (domain.PackageFilesReport, error) {
	name, version, err := gversion.ParseFreezeSpec(spec)
	if err != nil {
		return domain.PackageFilesReport{}, err
	}
	key := gversion.NormalizePackageName(name)
	pkg, ok := store.PackagesForProfile(db, settings.ProfileName)[key]
	if !ok || (version != "" && !gversion.Equal(pkg.Version, version)) {
		return domain.PackageFilesReport{}, apperrors.New("package_not_installed", spec)
	}
	files := append([]string(nil), pkg.Files...)
	sort.Strings(files)
	entrypoints := append([]string(nil), pkg.Entrypoints...)
	sort.Strings(entrypoints)
	return domain.PackageFilesReport{
		Name:        pkg.Name,
		Version:     pkg.Version,
		StoreDir:    filepath.Join(paths.Store, pkg.Dir),
		Entrypoints: entrypoints,
		Files:       files,
	}, nil
}

func FindPackageOwningCommand(paths platform.AppPaths, settings domain.Settings, db domain.Database, target string) ([]domain.PackageOwnerMatch, error) {
	query := strings.TrimSpace(target)
	if query == "" {
		return nil, apperrors.New("missing_args", "command or file path is required")
	}
	profileName := strings.TrimSuffix(settings.ProfileName, ".toml")
	packages := store.PackagesForProfile(db, settings.ProfileName)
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
	matches := []domain.PackageOwnerMatch{}
	for _, key := range keys {
		pkg := packages[key]
		for _, ep := range pkg.Entrypoints {
			command := filepath.Base(ep)
			launcher := filepath.Join(paths.Bin, command)
			profileLauncher := ""
			if settings.GenerationID != "" {
				profileLauncher, _ = ProfileLauncherPath(paths, settings.ProfileName, settings.GenerationID, command)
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
				matches = append(matches, domain.PackageOwnerMatch{Query: query, Package: pkg.Name, Version: pkg.Version, Entrypoint: command, MatchedFile: filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(ep)), Launcher: launcher, ProfileLauncher: profileLauncher, Profile: profileName})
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
				matches = append(matches, domain.PackageOwnerMatch{Query: query, Package: pkg.Name, Version: pkg.Version, MatchedFile: filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(clean)), Profile: profileName})
				break
			}
		}
	}
	if len(matches) == 0 {
		return nil, apperrors.New("package_not_installed", "no installed package owns "+query)
	}
	return matches, nil
}

func InspectPackageReverseDependencies(settings domain.Settings, db domain.Database, spec string) (domain.PackageWhyReport, error) {
	name, version, err := gversion.ParseFreezeSpec(spec)
	if err != nil {
		return domain.PackageWhyReport{}, err
	}
	targetKey := gversion.NormalizePackageName(name)
	packages := store.PackagesForProfile(db, settings.ProfileName)
	pkg, ok := packages[targetKey]
	if !ok || (version != "" && !gversion.Equal(pkg.Version, version)) {
		return domain.PackageWhyReport{}, apperrors.New("package_not_installed", spec)
	}

	explicit := false
	for _, enabledSpec := range settings.Enabled {
		eName, _, parseErr := gversion.ParseStoredPackageVersion(enabledSpec)
		if parseErr == nil && gversion.NormalizePackageName(eName) == targetKey {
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
			alts, altErr := store.ParseDependencyGroup(depGroup)
			if altErr != nil {
				continue
			}
			for _, alt := range alts {
				if gversion.NormalizePackageName(alt[0]) == targetKey {
					requiredBy = append(requiredBy, gversion.FormatPackageVersion(candidate.Name, candidate.Version))
					break
				}
			}
		}
	}
	sort.Strings(requiredBy)
	deps := append([]string(nil), pkg.Dependencies...)
	sort.Strings(deps)

	return domain.PackageWhyReport{
		Name:        pkg.Name,
		Version:     pkg.Version,
		Explicit:    explicit,
		DeclaredBy:  requiredBy,
		DependsOn:   deps,
		ProfileName: strings.TrimSuffix(settings.ProfileName, ".toml"),
	}, nil
}

func ValidShellName(shell string) bool {
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "bash", "zsh", "fish":
		return true
	default:
		return false
	}
}

func RenderProfileShellEnvironment(paths platform.AppPaths, settings domain.Settings, db domain.Database, shell string) (string, error) {
	return renderProfileShellEnvironmentForGOOS(paths, settings, db, shell, platform.GOOS)
}

func renderProfileShellEnvironmentForGOOS(paths platform.AppPaths, settings domain.Settings, db domain.Database, shell, goos string) (string, error) {
	shell = strings.ToLower(strings.TrimSpace(shell))
	if !ValidShellName(shell) {
		return "", apperrors.New("invalid_args", "shell must be bash, zsh, or fish")
	}
	packages := store.PackagesForProfile(db, settings.ProfileName)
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
		if goos == "android" {
			// INT-02: preload termux-exec when present so Debian
			// payload scripts with foreign shebangs can exec.
			fmt.Fprintf(&out, "if test -f \"$PREFIX%s\"\n    if not string match -q \"*$PREFIX%s*\" -- \"$LD_PRELOAD\"\n        if set -q LD_PRELOAD; and test -n \"$LD_PRELOAD\"\n            set -gx LD_PRELOAD \"$PREFIX%s:$LD_PRELOAD\"\n        else\n            set -gx LD_PRELOAD \"$PREFIX%s\"\n        end\n    end\nend\n", termuxExecLibPathSuffix, termuxExecLibPathSuffix, termuxExecLibPathSuffix, termuxExecLibPathSuffix)
		}
		// INT-07: fish `set -p`/`set -gx ... $MANPATH` prepend without
		// dedup, so guard each entry with `contains` (the fish analogue
		// of the bash/zsh case-pattern guard below) to make shellenv
		// idempotent across re-evaluation. Emit MANPATH entries as
		// list elements (fish exports them colon-joined) instead of
		// one colon-joined string with a trailing ":" (an empty
		// element, i.e. CWD, in man search semantics). Reverse order
		// so prepends preserve the previous sorted final order.
		for i := len(manPaths) - 1; i >= 0; i-- {
			fmt.Fprintf(&out, "if not contains -- %s $MANPATH; set -gx MANPATH %s $MANPATH; end\n", fishQuote(manPaths[i]), fishQuote(manPaths[i]))
		}
		if len(fishPaths) > 0 {
			for _, dir := range fishPaths {
				fmt.Fprintf(&out, "if not contains -- %s $fish_complete_path; set -p fish_complete_path %s; end\n", fishQuote(dir), fishQuote(dir))
			}
		}
		return out.String(), nil
	}
	if goos == "android" {
		// INT-02: preload termux-exec when present so Debian payload
		// scripts with foreign shebangs can exec; preserve any
		// existing LD_PRELOAD and avoid duplicates.
		lib := "${PREFIX:-}" + termuxExecLibPathSuffix
		fmt.Fprintf(&out, "if [ -f \"%s\" ]; then case \":${LD_PRELOAD:-}:\" in *:%s:*) ;; *) export LD_PRELOAD=\"%s${LD_PRELOAD:+:$LD_PRELOAD}\" ;; esac; fi;\n", lib, lib, lib)
	}
	// INT-07: guard every prepend with a membership test (same
	// case-pattern model as the INT-02 LD_PRELOAD block above) so
	// re-evaluating shellenv (nested shells, manual re-eval after a
	// profile switch) never duplicates entries. The quoted variable
	// in the case pattern matches literally, so paths with spaces or
	// glob characters are safe; ${MANPATH:+:$MANPATH} avoids a
	// trailing ":" (empty element = CWD for man) when MANPATH is
	// unset/empty. Reverse order preserves the previous sorted
	// final MANPATH order.
	for i := len(manPaths) - 1; i >= 0; i-- {
		fmt.Fprintf(&out, "_snowman_manpath_dir=%s; case \":${MANPATH-}:\" in *\":${_snowman_manpath_dir}:\") ;; *) export MANPATH=\"${_snowman_manpath_dir}${MANPATH:+:$MANPATH}\" ;; esac; unset _snowman_manpath_dir;\n", shellQuote(manPaths[i]))
	}
	if shell == "zsh" && len(zshPaths) > 0 {
		// INT-07: exact-membership test via zsh's (Ie) subscript
		// (0 = absent; glob characters in the value are literal)
		// makes fpath prepends idempotent. Rerun compinit only when
		// this evaluation actually added a directory: newly added
		// fpath entries are invisible to completions already
		// initialized before shellenv ran until compinit rescans.
		// `compinit -i` is the safe refresh: it ignores insecure
		// directories instead of prompting (-u would trust them,
		// -C would reuse the stale dump). The changed flag is a
		// plain (non-exported) shell variable unset at the end, so
		// no guard state leaks to child shells; a fresh nested
		// shell re-evaluates shellenv and refreshes correctly.
		out.WriteString("_snowman_fpath_changed=0;\n")
		for _, dir := range zshPaths {
			fmt.Fprintf(&out, "_snowman_fpath_dir=%s; if (( ! ${fpath[(Ie)$_snowman_fpath_dir]} )); then fpath=( $_snowman_fpath_dir $fpath ); _snowman_fpath_changed=1; fi; unset _snowman_fpath_dir;\n", shellQuote(dir))
		}
		out.WriteString("if (( _snowman_fpath_changed )); then autoload -Uz compinit 2>/dev/null && compinit -i 2>/dev/null; fi; unset _snowman_fpath_changed;\n")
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
