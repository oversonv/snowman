package app

import (
	"fmt"
	"os"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

// PROFILE-P1 gate + staged-state plumbing.
//
// Load-graph evidence (why the gate re-reads the raw file): every
// settings loader (LoadProfileSettings writable,
// loadSettingsReadOnly for dry-run/read-only, and the legacy-merge
// paths) funnels the profile enabled list through
// settingsformat.NormalizeSettings before app code sees it, and
// NormalizeSettings silently collapses duplicate names (keeping the
// max version) while tolerating a stored "latest". The raw list is
// therefore NOT available on the loaded Settings the *Loaded app
// entry points receive. The mutating ops instead re-read the target
// profile file (settings.ProfilePath) via ParseProfileTOML and run
// settingsformat.ValidateEnabledSpecs on that raw list before any
// resolution/download/commit. Read-only physical-store commands
// (env list/files/owns/why/info/search) never gate: they keep the
// shared NormalizeSettings behavior and stay profile-independent.
// NormalizeSettings itself is deliberately left untouched.
//
// When the profile file cannot be re-read (missing — e.g. a test
// that hand-built Settings with no ProfilePath, or a file removed
// after load), the gate falls back to validating the loaded
// (normalized) Enabled list, which still catches "latest" and
// malformed entries. Entries the read-only loader merged in from a
// legacy settings.toml (absent from the profile file) are appended
// to the checked set so a legacy "latest" cannot slip through a
// dry-run gate.

// profileGateState is the result of gating one target profile:
// the validated raw enabled list (canonical name#version form, in
// file order) plus, for env install/remove, the staged diff against
// the installed closure.
type profileGateState struct {
	// rawCanonical is the validated enabled list, canonicalized
	// (legacy name==version migrated), in raw file order.
	rawCanonical []string
	// matchedRoots are rawCanonical entries installed at exactly
	// the same version.
	matchedRoots []string
	// manualAdditions are rawCanonical entries that are not
	// installed at the same version (not installed at all, or a
	// different version is installed). env install/remove must not
	// install them; only profiles update applies them.
	manualAdditions []string
	// retained are installed packages not reachable from
	// matchedRoots (manually removed roots and their exclusive
	// dependencies). env install/remove must retain them.
	retained map[string]domain.InstalledPackage
	staged   bool
	// channelMismatched are matchedRoots (name+version installed)
	// whose qualified entry channel differs from the installed
	// package's Source: a staged channel-only declaration edit.
	// env install/remove must operate on the installed state (the
	// root still seeds/is retained from installed state) and
	// surface the unapplied-changes notice; only profiles update
	// applies the re-pin.
	channelMismatched []string
}

func (s profileGateState) notice(settings domain.Settings) {
	label := settings.ProfilePath
	if label == "" {
		label = settings.ProfileName
	}
	config.ReportWarning(fmt.Sprintf("profile %s has unapplied changes (enabled differs from installed packages); operating on the installed state — run 'profiles update' to apply profile edits", label))
}

// gateTargetProfile validates the target profile's RAW enabled list
// and refuses (invalid_config, nothing mutated) on any violation.
// installed is the profile's installed closure used for staged
// detection (may be nil/empty for profiles update, which applies
// staged edits by definition and only needs the validation).
func gateTargetProfile(settings domain.Settings, installed map[string]domain.InstalledPackage) (profileGateState, error) {
	return gateTargetProfileWithRebases(settings, installed, nil)
}

// gateTargetProfileWithRebases is gateTargetProfile with channel
// rebases accepted in addition to configured channel names.
// rebases maps a renamed (unknown) channel name to the configured
// channel it rebinds to (lock-snapshot URL match, computed by the
// profiles-update applier only). env install/remove never pass
// rebases: they keep refusing unknown channels, because silently
// rewriting the user's declaration is a profiles-update migration,
// not an install-time side effect.
func gateTargetProfileWithRebases(settings domain.Settings, installed map[string]domain.InstalledPackage, rebases map[string]string) (profileGateState, error) {
	// Syntax/TOML and entry-grammar failures use sealed installed state;
	// duplicate/latest/channel gate failures remain strict below.
	if settings.ProfileDeclarationError != "" {
		config.ReportWarning(fmt.Sprintf("profile declaration %s is invalid (%s); declaration changes were skipped and 'profiles update' is blocked until the file is fixed", settings.ProfilePath, settings.ProfileDeclarationError))
		return profileGateState{retained: map[string]domain.InstalledPackage{}}, nil
	}
	raw, err := readRawEnabled(settings)
	if err != nil {
		return profileGateState{}, err
	}
	channelNames := make(map[string]bool, len(settings.Channels))
	for _, ch := range settings.Channels {
		channelNames[ch.Name] = true
	}
	for oldName := range rebases {
		channelNames[oldName] = true
	}
	if err := settingsformat.ValidateEnabledSpecsWithChannels(raw, channelNames); err != nil {
		return profileGateState{}, gateErrorWithPath(settings, err)
	}
	state := profileGateState{retained: map[string]domain.InstalledPackage{}}
	for _, entry := range raw {
		canonical, _, canonErr := gversion.CanonicalizeStoredSpec(entry)
		if canonErr != nil {
			// Unreachable: ValidateEnabledSpecs just accepted it.
			return profileGateState{}, gateErrorWithPath(settings, apperrors.New("invalid_config", "enabled entry must be name#version: "+entry))
		}
		state.rawCanonical = append(state.rawCanonical, canonical)
		entryChannel, name, version, qualified, parseErr := gversion.ParseStoredSpec(canonical)
		if parseErr != nil {
			return profileGateState{}, gateErrorWithPath(settings, apperrors.New("invalid_config", "enabled entry must be name#version: "+entry))
		}
		key := gversion.NormalizePackageName(name)
		if pkg, ok := installed[key]; ok && gversion.Equal(pkg.Version, version) {
			state.matchedRoots = append(state.matchedRoots, canonical)
			if qualified && pkg.Source != "" && pkg.Source != entryChannel {
				state.channelMismatched = append(state.channelMismatched, canonical)
			}
		} else {
			state.manualAdditions = append(state.manualAdditions, canonical)
		}
	}
	reachable := reachableInstalledRoots(state.matchedRoots, installed)
	for key, pkg := range installed {
		if !reachable[key] {
			state.retained[key] = pkg
		}
	}
	state.staged = len(state.manualAdditions) > 0 || len(state.retained) > 0 || len(state.channelMismatched) > 0
	return state, nil
}

func gateErrorWithPath(settings domain.Settings, err error) error {
	if settings.ProfilePath == "" {
		return err
	}
	if appErr, ok := apperrors.As(err); ok && appErr.Code == "invalid_config" {
		return apperrors.New("invalid_config", settings.ProfilePath+": "+appErr.Detail)
	}
	return err
}

// readRawEnabled returns the raw enabled list to gate on: the
// profile file's own list when readable, plus any loaded entries
// that came from elsewhere (legacy settings.toml merge on the
// read-only loader) so they cannot bypass the gate. A missing file
// falls back to the loaded Enabled list.
func readRawEnabled(settings domain.Settings) ([]string, error) {
	if settings.ProfilePath == "" {
		return append([]string(nil), settings.Enabled...), nil
	}
	rawBytes, err := os.ReadFile(settings.ProfilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return append([]string(nil), settings.Enabled...), nil
		}
		return nil, apperrors.New("io_error", err.Error())
	}
	enabled, err := settingsformat.ParseProfileTOML(string(rawBytes))
	if err != nil {
		return nil, apperrors.New("invalid_config", settings.ProfilePath+": "+err.Error())
	}
	// Append loaded entries not present (canonically) in the file:
	// the read-only loader merges legacy settings.toml enabled
	// entries in memory only. Comparing canonical forms keeps a
	// legacy name==version file entry from looking "extra" next to
	// its loaded canonical twin.
	inFile := map[string]bool{}
	for _, entry := range enabled {
		if canonical, _, canonErr := gversion.CanonicalizeStoredSpec(entry); canonErr == nil {
			inFile[canonical] = true
		} else {
			inFile[entry] = true
		}
	}
	for _, entry := range settings.Enabled {
		if canonical, _, canonErr := gversion.CanonicalizeStoredSpec(entry); canonErr == nil && !inFile[canonical] {
			enabled = append(enabled, entry)
		}
	}
	return enabled, nil
}

// reachableInstalledRoots walks the dependency graph of installed
// packages starting at the given root specs, ignoring artifact
// verification (reachability is a graph property; a broken artifact
// is repaired by the seed/resolver paths, not by treating its root
// as manually removed). System-satisfied dependencies contribute
// nothing (they are not in the installed closure).
func reachableInstalledRoots(roots []string, installed map[string]domain.InstalledPackage) map[string]bool {
	reachable := map[string]bool{}
	var visit func(key string)
	visit = func(key string) {
		if reachable[key] {
			return
		}
		pkg, ok := installed[key]
		if !ok {
			return
		}
		reachable[key] = true
		for _, dependency := range pkg.Dependencies {
			alternatives, err := store.ParseDependencyGroup(dependency)
			if err != nil {
				continue
			}
			for _, alternative := range alternatives {
				name, constraint := alternative[0], alternative[1]
				candidate, ok := installed[gversion.NormalizePackageName(name)]
				if !ok {
					continue
				}
				if matches, checkErr := gversion.Satisfies(candidate.Version, constraint); checkErr == nil && matches {
					visit(gversion.NormalizePackageName(name))
					break
				}
			}
		}
	}
	for _, root := range roots {
		name, _, err := gversion.ParseStoredPackageVersion(root)
		if err == nil {
			visit(gversion.NormalizePackageName(name))
		}
	}
	return reachable
}

// requiredByClosureMember reports whether any package in closure
// (other than the target itself) has a dependency group that only
// the target satisfies. Used by the staged env-remove closure,
// where retained packages are not reachable from the enabled roots
// and the plain "target in closure" check cannot see them.
func requiredByClosureMember(closure map[string]domain.InstalledPackage, targetKey string) bool {
	for key, pkg := range closure {
		if key == targetKey {
			continue
		}
		for _, dependency := range pkg.Dependencies {
			alternatives, err := store.ParseDependencyGroup(dependency)
			if err != nil {
				continue
			}
			onlyTarget := false
			for _, alternative := range alternatives {
				name, constraint := alternative[0], alternative[1]
				altKey := gversion.NormalizePackageName(name)
				if altKey == targetKey {
					if candidate, ok := closure[altKey]; ok {
						if matches, checkErr := gversion.Satisfies(candidate.Version, constraint); checkErr == nil && matches {
							onlyTarget = true
						}
					}
					continue
				}
				if candidate, ok := closure[altKey]; ok {
					if matches, checkErr := gversion.Satisfies(candidate.Version, constraint); checkErr == nil && matches {
						onlyTarget = false
						break
					}
				}
			}
			if onlyTarget {
				return true
			}
		}
	}
	return false
}
