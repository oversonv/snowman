package app

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

// specChannelMismatch reports whether a qualified spec channel
// positively contradicts the installed record's Source. Installed-state
// commands (remove/freeze/files/why) accept both the qualified
// <channel>#<name>#<version> and legacy <name>#<version> spellings;
// when the user named a channel, it must match the installed record.
// An empty/unverifiable Source ("" or "legacy" records) cannot prove a
// mismatch, so it never triggers refusal — only a real, different
// channel does. The error is package_not_installed (the exact qualified
// spec is not installed, mirroring the existing exact-version-mismatch
// behaviour) with a detail naming both channels.
func specChannelMismatch(specChannel string, pkg domain.InstalledPackage) (string, bool) {
	if specChannel == "" || pkg.Source == "" || pkg.Source == "legacy" {
		return "", false
	}
	if strings.EqualFold(pkg.Source, specChannel) {
		return "", false
	}
	return fmt.Sprintf("installed from channel %q, not %q", pkg.Source, specChannel), true
}

// parseInspectSpec parses a files/why spec: the unified
// [<channel>#]<name>#<version> form, plus a bare <name> (or
// <name>#latest) which leaves the version empty to mean "highest
// store version". The CLI validator still requires a concrete
// version, so the bare/latest widening only affects the app-level API.
func parseInspectSpec(spec string) (string, string, string, error) {
	channel, name, version, err := gversion.ParseFreezeSpecWithChannel(spec)
	if err == nil {
		return channel, name, version, nil
	}
	bare, ver, found := strings.Cut(spec, "#")
	if !found {
		if gversion.IsValidPackageName(spec) {
			return "", spec, "", nil
		}
		return "", "", "", err
	}
	if gversion.IsValidPackageName(bare) && strings.EqualFold(ver, "latest") {
		return "", bare, "", nil
	}
	return "", "", "", err
}

// findStoreWidePackage finds a physically installed package by
// normalized name across the whole store. A non-empty version must
// match (gversion.Equal); an empty version selects the highest
// version (gversion.Compare, falling back to string order when a
// version cannot be compared).
func findStoreWidePackage(db domain.Database, key, version string) (domain.InstalledPackage, bool) {
	var best domain.InstalledPackage
	found := false
	for _, pkg := range store.AllInstalledPackages(db) {
		if gversion.NormalizePackageName(pkg.Name) != key {
			continue
		}
		if version != "" {
			if gversion.Equal(pkg.Version, version) {
				return pkg, true
			}
			continue
		}
		if !found {
			best, found = pkg, true
			continue
		}
		cmp, err := gversion.Compare(pkg.Version, best.Version)
		if err != nil {
			cmp = strings.Compare(pkg.Version, best.Version)
		}
		if cmp > 0 {
			best = pkg
		}
	}
	return best, found
}

// storeWideUnionPackages returns the profile's packages keyed by
// normalized name, plus any store-only packages as additional entries
// keyed by normalized name#version (profile entries win on a
// name#version clash). Keying store-only entries by name#version lets
// several versions of one name coexist while the profile entry (which
// has a single version per name) keeps the plain-name key.
func storeWideUnionPackages(db domain.Database, settings domain.Settings) map[string]domain.InstalledPackage {
	union := map[string]domain.InstalledPackage{}
	for key, pkg := range store.PackagesForProfile(db, settings.ProfileName) {
		union[key] = pkg
	}
	for _, pkg := range store.AllInstalledPackages(db) {
		key := gversion.NormalizePackageName(pkg.Name)
		if existing, ok := union[key]; ok && gversion.Equal(existing.Version, pkg.Version) {
			continue
		}
		storeKey := gversion.FormatPackageVersion(key, pkg.Version)
		if _, exists := union[storeKey]; exists {
			continue
		}
		// First store version of a name not in the profile claims the
		// plain-name key for compatibility with name-keyed callers;
		// further versions use name#version keys.
		if _, plainExists := union[key]; !plainExists {
			union[key] = pkg
			continue
		}
		union[storeKey] = pkg
	}
	return union
}

// referencingProfile returns a profile name whose current closure
// references dir (lexicographically first for determinism), or "".
func referencingProfile(db domain.Database, dir string) string {
	names := make([]string, 0, len(db.ProfileClosures))
	for profile, closure := range db.ProfileClosures {
		for _, referenced := range closure {
			if referenced == dir {
				names = append(names, strings.TrimSuffix(profile, ".toml"))
				break
			}
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

func InspectInstalledPackageFiles(paths platform.AppPaths, settings domain.Settings, db domain.Database, spec string) (domain.PackageFilesReport, error) {
	channel, name, version, err := parseInspectSpec(spec)
	if err != nil {
		return domain.PackageFilesReport{}, err
	}
	key := gversion.NormalizePackageName(name)
	pkg, ok := store.PackagesForProfile(db, settings.ProfileName)[key]
	if !ok || (version != "" && !gversion.Equal(pkg.Version, version)) {
		// Store-wide fallback: `env files` answers about physically
		// installed packages even outside the active profile closure.
		pkg, ok = findStoreWidePackage(db, key, version)
		if !ok {
			return domain.PackageFilesReport{}, apperrors.New("package_not_installed", spec)
		}
	}
	if detail, mismatch := specChannelMismatch(channel, pkg); mismatch {
		return domain.PackageFilesReport{}, apperrors.New("package_not_installed", spec+": "+detail)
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
	// Store-wide ownership: profile packages first (sorted keys,
	// existing behaviour), then store-only packages deduplicated by
	// name#version with the profile entry winning. A store-only
	// match reports a referencing profile (if any closure references
	// its Dir), otherwise an empty Profile.
	type ownerCandidate struct {
		pkg     domain.InstalledPackage
		profile string
	}
	profilePackages := store.PackagesForProfile(db, settings.ProfileName)
	keys := make([]string, 0, len(profilePackages))
	for key := range profilePackages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	candidates := make([]ownerCandidate, 0, len(keys))
	seen := make([]domain.InstalledPackage, 0, len(keys))
	for _, key := range keys {
		candidates = append(candidates, ownerCandidate{pkg: profilePackages[key], profile: profileName})
		seen = append(seen, profilePackages[key])
	}
	for _, pkg := range store.AllInstalledPackages(db) {
		duplicate := false
		for _, seenPkg := range seen {
			if gversion.NormalizePackageName(seenPkg.Name) == gversion.NormalizePackageName(pkg.Name) && gversion.Equal(seenPkg.Version, pkg.Version) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		seen = append(seen, pkg)
		candidates = append(candidates, ownerCandidate{pkg: pkg, profile: referencingProfile(db, pkg.Dir)})
	}
	pathQuery := strings.ContainsAny(query, `/\`) || filepath.IsAbs(query) || strings.HasPrefix(query, "payload/")
	cleanQuery := filepath.ToSlash(filepath.Clean(filepath.FromSlash(query)))
	if filepath.IsAbs(query) {
		cleanQuery = filepath.ToSlash(filepath.Clean(query))
	}
	matches := []domain.PackageOwnerMatch{}
	for _, candidate := range candidates {
		pkg := candidate.pkg
		matchProfile := candidate.profile
		for _, ep := range pkg.Entrypoints {
			command := filepath.Base(ep)
			launcher := filepath.Join(paths.Bin, command)
			profileLauncher := ""
			if settings.GenerationID != "" {
				profileLauncher, _ = ProfileLauncherPath(paths, settings.ProfileName, settings.GenerationID, command)
			}
			envLauncher := ""
			if envBin, envErr := profilefiles.EnvBinPath(paths.Profiles, settings.ProfileName); envErr == nil {
				envLauncher = filepath.Join(envBin, command)
			}
			matched := !pathQuery && query == command
			if pathQuery {
				for _, candidate := range []string{filepath.ToSlash(filepath.Join("payload", strings.TrimPrefix(filepath.ToSlash(ep), "payload/"))), filepath.ToSlash(ep), launcher, profileLauncher, envLauncher} {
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
				matches = append(matches, domain.PackageOwnerMatch{Query: query, Package: pkg.Name, Version: pkg.Version, Entrypoint: command, MatchedFile: filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(ep)), Launcher: launcher, ProfileLauncher: profileLauncher, Profile: matchProfile})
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
				matches = append(matches, domain.PackageOwnerMatch{Query: query, Package: pkg.Name, Version: pkg.Version, MatchedFile: filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(clean)), Profile: matchProfile})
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
	channel, name, version, err := parseInspectSpec(spec)
	if err != nil {
		return domain.PackageWhyReport{}, err
	}
	targetKey := gversion.NormalizePackageName(name)
	profilePackages := store.PackagesForProfile(db, settings.ProfileName)
	pkg, ok := profilePackages[targetKey]
	if !ok || (version != "" && !gversion.Equal(pkg.Version, version)) {
		// Store-wide fallback (highest version when unspecified):
		// `env why` answers about physically installed packages even
		// outside the active profile closure. Explicit stays false
		// unless the target is in this profile's Enabled set (it
		// cannot be, for a genuine store-only fallback), and
		// ProfileName below keeps the settings profile as the query
		// context rather than naming a referencing profile.
		pkg, ok = findStoreWidePackage(db, targetKey, version)
		if !ok {
			return domain.PackageWhyReport{}, apperrors.New("package_not_installed", spec)
		}
	}
	if detail, mismatch := specChannelMismatch(channel, pkg); mismatch {
		return domain.PackageWhyReport{}, apperrors.New("package_not_installed", spec+": "+detail)
	}
	// DeclaredBy is computed over the union of profile packages and
	// store-only packages (deduplicated by name#version, profile wins).
	packages := storeWideUnionPackages(db, settings)

	explicit := false
	for _, enabledSpec := range settings.Enabled {
		eName, _, parseErr := gversion.ParseStoredPackageVersion(enabledSpec)
		if parseErr == nil && gversion.NormalizePackageName(eName) == targetKey {
			explicit = true
			break
		}
	}

	requiredBy := []string{}
	for _, candidate := range packages {
		// Skip only the target name#version itself; another version
		// of the same name in the store may still declare it.
		if gversion.NormalizePackageName(candidate.Name) == targetKey && gversion.Equal(candidate.Version, pkg.Version) {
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
	return renderProfileShellEnvironment(paths, settings, db, shell)
}

func renderProfileShellEnvironment(paths platform.AppPaths, settings domain.Settings, db domain.Database, shell string) (string, error) {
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
			if !strings.HasPrefix(clean, "payload/share/") {
				continue
			}
			rel := strings.TrimPrefix(clean, "payload/share/")
			root := filepath.Join(paths.Store, pkg.Dir, "payload", "share")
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
	// ENV-ROOTS: the global Bin is only a compat farm mirroring the
	// active profile. Emit it first, then the active profile's env bin:
	// each block prepends, so the env root lands BEFORE the farm in the
	// final PATH and profile tools win (Nix profile order).
	pathDirs := []string{}
	if paths.Bin != "" {
		pathDirs = append(pathDirs, paths.Bin)
	}
	if settings.ProfileName != "" {
		if envBin, envErr := profilefiles.EnvBinPath(paths.Profiles, settings.ProfileName); envErr == nil && filepath.Clean(envBin) != filepath.Clean(paths.Bin) {
			pathDirs = append(pathDirs, envBin)
		}
	}
	for _, pathDir := range pathDirs {
		if shell == "fish" {
			fmt.Fprintf(&out, "if not contains -- %s $PATH; set -gx PATH %s $PATH; end\n", fishQuote(pathDir), fishQuote(pathDir))
		} else {
			fmt.Fprintf(&out, "_snowman_path_dir=%s; case \":${PATH-}:\" in *\":${_snowman_path_dir}:\") ;; *) export PATH=\"${_snowman_path_dir}${PATH:+:$PATH}\" ;; esac; unset _snowman_path_dir;\n", shellQuote(pathDir))
		}
	}
	if shell == "fish" {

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

	// INT-07: guard every prepend with a membership test so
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
