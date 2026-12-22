package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

// Profile diff, clone (declaration copy) and edit (external editor)
// orchestration for the `profiles diff|clone|edit` commands.

// ProfilePackageVersion identifies one package in a generation closure.
type ProfilePackageVersion struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ProfileChangedPackage records a package present in both generations
// with a different artifact (Dir).
type ProfileChangedPackage struct {
	Name       string `json:"name"`
	OldVersion string `json:"old_version"`
	NewVersion string `json:"new_version"`
}

// ProfileEnabledChange records an Enabled entry that changed in
// place between generations: same normalized package name, different
// raw spec string (e.g. a channel-only re-pin, a version bump, or
// qualification added/removed). Paired entries are reported here
// instead of as an unpaired enabled removal + addition.
type ProfileEnabledChange struct {
	Name string `json:"name"` // normalized package name
	Old  string `json:"old"`
	New  string `json:"new"`
}

// ProfileGenerationDiff is the result of DiffProfileGenerations: the
// closure (name -> Dir) difference between two generations, in the
// direction From -> To, plus the raw Enabled entry difference.
// EnabledAdded/EnabledRemoved hold unpaired entries only; entries
// paired by normalized name appear in EnabledChanged.
type ProfileGenerationDiff struct {
	Profile        string                  `json:"profile"`
	From           string                  `json:"from"`
	To             string                  `json:"to"`
	Added          []ProfilePackageVersion `json:"added"`
	Removed        []ProfilePackageVersion `json:"removed"`
	Changed        []ProfileChangedPackage `json:"changed"`
	Unchanged      int                     `json:"unchanged"`
	EnabledAdded   []string                `json:"enabled_added"`
	EnabledRemoved []string                `json:"enabled_removed"`
	EnabledChanged []ProfileEnabledChange  `json:"enabled_changed"`
}

// DiffProfileGenerations compares two generations of one profile.
//
// Selector defaults (documented in the command Args): an empty
// genA resolves to the current generation; an empty genB resolves to
// the previous generation when genA was also empty, otherwise to the
// current generation.
func DiffProfileGenerations(paths platform.AppPaths, name, selectorA, selectorB string) (ProfileGenerationDiff, error) {
	generations, current, err := config.ListProfileGenerations(paths, name)
	if err != nil {
		return ProfileGenerationDiff{}, err
	}
	from, err := config.ResolveGenerationSelector(generations, current, selectorA, config.GenerationSelectorCurrent)
	if err != nil {
		return ProfileGenerationDiff{}, err
	}
	if selectorB == "" && selectorA == "" {
		prev, prevErr := config.ResolveGenerationSelector(generations, current, "", config.GenerationSelectorPrevious)
		if prevErr != nil {
			return ProfileGenerationDiff{}, apperrors.New("invalid_config", "no older generation available to diff against the current generation")
		}
		return diffGenerations(paths, name, from, prev)
	}
	to, err := config.ResolveGenerationSelector(generations, current, selectorB, config.GenerationSelectorCurrent)
	if err != nil {
		return ProfileGenerationDiff{}, err
	}
	return diffGenerations(paths, name, from, to)
}

func diffGenerations(paths platform.AppPaths, name string, from, to domain.ProfileGeneration) (ProfileGenerationDiff, error) {
	db, err := store.LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		// A missing/unreadable database degrades to Dir-parsed
		// versions rather than failing a read-only diff.
		db = domain.Database{Artifacts: map[string]domain.InstalledPackage{}}
	}
	result := ProfileGenerationDiff{
		Profile:        name,
		From:           from.ID,
		To:             to.ID,
		Added:          []ProfilePackageVersion{},
		Removed:        []ProfilePackageVersion{},
		Changed:        []ProfileChangedPackage{},
		EnabledAdded:   []string{},
		EnabledRemoved: []string{},
		EnabledChanged: []ProfileEnabledChange{},
	}
	for key, dir := range to.Closure {
		oldDir, existed := from.Closure[key]
		pkgName, version := closureNameVersion(db, key, dir)
		if !existed {
			result.Added = append(result.Added, ProfilePackageVersion{Name: pkgName, Version: version})
			continue
		}
		if oldDir == dir {
			result.Unchanged++
			continue
		}
		_, oldVersion := closureNameVersion(db, key, oldDir)
		result.Changed = append(result.Changed, ProfileChangedPackage{Name: pkgName, OldVersion: oldVersion, NewVersion: version})
	}
	for key, dir := range from.Closure {
		if _, existed := to.Closure[key]; existed {
			continue
		}
		pkgName, version := closureNameVersion(db, key, dir)
		result.Removed = append(result.Removed, ProfilePackageVersion{Name: pkgName, Version: version})
	}
	sort.Slice(result.Added, func(i, j int) bool { return profilePkgLess(result.Added[i], result.Added[j]) })
	sort.Slice(result.Removed, func(i, j int) bool { return profilePkgLess(result.Removed[i], result.Removed[j]) })
	sort.Slice(result.Changed, func(i, j int) bool {
		return strings.ToLower(result.Changed[i].Name) < strings.ToLower(result.Changed[j].Name)
	})
	fromEnabled := stringSet(from.Enabled)
	toEnabled := stringSet(to.Enabled)
	var rawAdded, rawRemoved []string
	for _, entry := range to.Enabled {
		if !fromEnabled[entry] {
			rawAdded = append(rawAdded, entry)
		}
	}
	for _, entry := range from.Enabled {
		if !toEnabled[entry] {
			rawRemoved = append(rawRemoved, entry)
		}
	}
	// Pair added/removed entries sharing a normalized package name
	// into in-place changes (channel re-pin, version bump,
	// qualification change); leftovers stay unpaired +/- entries.
	// Deterministic: names ascending, entries ascending within a name.
	addedByName := map[string][]string{}
	removedByName := map[string][]string{}
	nameSet := map[string]bool{}
	for _, entry := range rawAdded {
		key := enabledEntryName(entry)
		addedByName[key] = append(addedByName[key], entry)
		nameSet[key] = true
	}
	for _, entry := range rawRemoved {
		key := enabledEntryName(entry)
		removedByName[key] = append(removedByName[key], entry)
		nameSet[key] = true
	}
	names := make([]string, 0, len(nameSet))
	for key := range nameSet {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, key := range names {
		added := append([]string(nil), addedByName[key]...)
		removed := append([]string(nil), removedByName[key]...)
		sort.Strings(added)
		sort.Strings(removed)
		pairs := len(added)
		if len(removed) < pairs {
			pairs = len(removed)
		}
		for i := 0; i < pairs; i++ {
			result.EnabledChanged = append(result.EnabledChanged, ProfileEnabledChange{Name: key, Old: removed[i], New: added[i]})
		}
		result.EnabledAdded = append(result.EnabledAdded, added[pairs:]...)
		result.EnabledRemoved = append(result.EnabledRemoved, removed[pairs:]...)
	}
	sort.Slice(result.EnabledAdded, func(i, j int) bool {
		if a, b := enabledEntryName(result.EnabledAdded[i]), enabledEntryName(result.EnabledAdded[j]); a != b {
			return a < b
		}
		return result.EnabledAdded[i] < result.EnabledAdded[j]
	})
	sort.Slice(result.EnabledRemoved, func(i, j int) bool {
		if a, b := enabledEntryName(result.EnabledRemoved[i]), enabledEntryName(result.EnabledRemoved[j]); a != b {
			return a < b
		}
		return result.EnabledRemoved[i] < result.EnabledRemoved[j]
	})
	return result, nil
}

// enabledEntryName returns the normalized package name for a raw
// Enabled entry (qualified, legacy # or legacy == forms). Unparsable
// entries fall back to a best-effort structural split so pairing
// stays deterministic rather than failing the diff.
func enabledEntryName(entry string) string {
	if _, name, _, _, err := pkgversion.ParseStoredSpec(entry); err == nil {
		return pkgversion.NormalizePackageName(name)
	}
	if canonical, _, err := pkgversion.CanonicalizeStoredSpec(entry); err == nil {
		if _, name, _, _, parseErr := pkgversion.ParseStoredSpec(canonical); parseErr == nil {
			return pkgversion.NormalizePackageName(name)
		}
	}
	if idx := strings.Index(entry, "=="); idx >= 0 {
		return pkgversion.NormalizePackageName(entry[:idx])
	}
	parts := strings.Split(entry, "#")
	switch {
	case len(parts) >= 3:
		return pkgversion.NormalizePackageName(parts[len(parts)-2])
	case len(parts) == 2:
		return pkgversion.NormalizePackageName(parts[0])
	default:
		return pkgversion.NormalizePackageName(entry)
	}
}

func stringSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, v := range values {
		set[v] = true
	}
	return set
}

func profilePkgLess(a, b ProfilePackageVersion) bool {
	return strings.ToLower(a.Name) < strings.ToLower(b.Name)
}

// closureNameVersion resolves the display name/version for one closure
// entry. The artifact record is authoritative; when it is missing the
// Dir (hash-name-version, see store.PackageDirectory) is parsed using
// the closure key as the known name prefix.
func closureNameVersion(db domain.Database, closureName, dir string) (string, string) {
	if pkg, ok := db.Artifacts[dir]; ok && pkg.Name != "" {
		return pkg.Name, pkg.Version
	}
	name := closureName
	version := ""
	rest := dir
	if i := strings.Index(dir, "-"); i >= 0 {
		rest = dir[i+1:]
	}
	normalized := pkgversion.NormalizePackageName(name)
	for _, candidate := range []string{name, normalized} {
		if rest == candidate {
			return name, ""
		}
		if strings.HasPrefix(rest, candidate+"-") {
			return name, rest[len(candidate)+1:]
		}
	}
	return name, version
}

// PreviewCloneProfileDeclaration validates a clone without writing:
// src must exist as a regular file, dst must not exist, and both
// names must be valid profile names.
func PreviewCloneProfileDeclaration(paths platform.AppPaths, src, dst string) error {
	srcFilename, err := config.ProfileFilename(src)
	if err != nil {
		return err
	}
	dstFilename, err := config.ProfileFilename(dst)
	if err != nil {
		return err
	}
	srcPath, err := config.ProfilePath(paths, srcFilename)
	if err != nil {
		return err
	}
	info, err := os.Lstat(srcPath)
	if os.IsNotExist(err) {
		return apperrors.New("profile_not_found", src)
	}
	if err != nil {
		return apperrors.Wrap("io_error", "inspect source profile", err)
	}
	if !info.Mode().IsRegular() {
		return apperrors.New("invalid_config", "profile is not a regular file")
	}
	dstPath, err := config.ProfilePath(paths, dstFilename)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dstPath); err == nil {
		return apperrors.New("profile_exists", dst)
	} else if !os.IsNotExist(err) {
		return apperrors.Wrap("io_error", "inspect destination profile path", err)
	}
	return nil
}

// CloneProfileDeclaration copies the source profile's declaration file
// byte-for-byte to a new profile and, when the source has a current
// generation, seeds the destination with a fresh generation carrying
// the same Enabled/Closure/Frozen/channel snapshot (rebuilt for the
// destination profile name, with a new ID and digest) so the clone is
// usable immediately without a profiles update. The seeded generation
// seals the CURRENT store freeze registry (like every other
// post-change seal), not the source generation's older snapshot: the
// seed's fresh CreatedAt would otherwise make the stale snapshot the
// newest one and regress FrozenPackages on a cache rebuild. A source
// with no generations yields a declaration-only clone; a source whose
// current generation manifest is corrupt/missing fails the clone. The
// current profile is not switched and no bin links are touched. If
// seeding fails, the partially written destination is removed.
func CloneProfileDeclaration(paths platform.AppPaths, src, dst string) error {
	if err := config.EnsureConfiguration(paths); err != nil {
		return err
	}
	if err := PreviewCloneProfileDeclaration(paths, src, dst); err != nil {
		return err
	}
	srcFilename, err := config.ProfileFilename(src)
	if err != nil {
		return err
	}
	dstFilename, err := config.ProfileFilename(dst)
	if err != nil {
		return err
	}
	srcPath, err := config.ProfilePath(paths, srcFilename)
	if err != nil {
		return err
	}
	dstPath, err := config.ProfilePath(paths, dstFilename)
	if err != nil {
		return err
	}
	content, err := os.ReadFile(srcPath)
	if err != nil {
		return apperrors.Wrap("io_error", "read source profile", err)
	}
	if err := platform.AtomicWriteFile(dstPath, content, 0o644); err != nil {
		return apperrors.Wrap("io_error", "write cloned profile", err)
	}
	if err := seedClonedGeneration(paths, src, dst, srcFilename, dstFilename); err != nil {
		// Roll back the half-clone: a destination without its seeded
		// generation would be the dead copy this seeding exists to
		// prevent, and a leftover declaration would block retries.
		_ = os.Remove(dstPath)
		_ = os.RemoveAll(filepath.Join(paths.Profiles, strings.TrimSuffix(dstFilename, ".toml")))
		return err
	}
	return nil
}

// seedClonedGeneration writes dst's first generation from src's current
// generation snapshot, plus dst's current-generation pointer. A src
// with no generations (or no current pointer) seeds nothing. A src
// whose current pointer names a generation that List did not return
// (corrupt/skipped or missing manifest) fails: silently falling back
// to a declaration-only clone would resurrect the dead-copy bug.
func seedClonedGeneration(paths platform.AppPaths, src, dst, srcFilename, dstFilename string) error {
	generations, current, err := config.ListProfileGenerations(paths, src)
	if err != nil {
		return err
	}
	if current == "" {
		return nil
	}
	var srcGen domain.ProfileGeneration
	found := false
	for _, generation := range generations {
		if generation.ID == current {
			srcGen = generation
			found = true
			break
		}
	}
	if !found {
		return apperrors.New("invalid_database", fmt.Sprintf("source profile %s current generation %s is corrupt or missing (manifest %s.json)", src, current, current))
	}
	seeded, err := profilefiles.NewGenerationWithSnapshot(srcGen.Enabled, srcGen.Closure, srcGen.Frozen, dstFilename, srcGen.Channels)
	if err != nil {
		return err
	}
	// Seal the CURRENT store freeze registry, mirroring InstallProfile
	// and commitPackagePlan. Never copy srcGen.FrozenGlobal: the seed
	// is stamped CreatedAt=now, so a copied stale snapshot would win
	// newest-snapshot derivation and regress FrozenPackages on rebuild.
	// A DB load failure aborts the clone rather than sealing a guess.
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		return err
	}
	seeded, err = profilefiles.WithFrozenGlobal(seeded, db.FrozenPackages)
	if err != nil {
		return err
	}
	seq, err := profilefiles.NextSeq(paths.Profiles, dstFilename)
	if err != nil {
		return err
	}
	seeded.Seq = seq
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, seeded.Profile, seeded.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		return apperrors.Wrap("io_error", "create cloned profile generation directory", err)
	}
	content, err := profilefiles.Encode(seeded)
	if err != nil {
		return err
	}
	if err := platform.AtomicWriteFile(manifestPath, content, 0o644); err != nil {
		return apperrors.Wrap("io_error", "write cloned profile generation", err)
	}
	pointerPath, err := profilefiles.PointerPath(paths.Profiles, dstFilename)
	if err != nil {
		return err
	}
	if err := platform.AtomicWriteFile(pointerPath, []byte(seeded.ID+"\n"), 0o600); err != nil {
		return apperrors.Wrap("io_error", "write cloned profile generation pointer", err)
	}
	return nil
}

// ResolveProfileFile returns the validated profile file path for name,
// requiring an existing regular file.
func ResolveProfileFile(paths platform.AppPaths, name string) (string, error) {
	filename, err := config.ProfileFilename(name)
	if err != nil {
		return "", err
	}
	path, err := config.ProfilePath(paths, filename)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", apperrors.New("profile_not_found", name)
	}
	if err != nil {
		return "", apperrors.Wrap("io_error", "inspect profile", err)
	}
	if !info.Mode().IsRegular() {
		return "", apperrors.New("invalid_config", "profile is not a regular file")
	}
	return path, nil
}

// EditProfileWithEditor launches editor (the $EDITOR value, or "vi"
// when unset) on the profile declaration file with the given stdio.
// Snowman itself writes nothing; the return reports whether the file
// bytes changed under the editor. A non-zero editor exit propagates
// as an io_error.
func EditProfileWithEditor(ctx context.Context, paths platform.AppPaths, name, editor string, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	path, err := ResolveProfileFile(paths, name)
	if err != nil {
		return false, err
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return false, apperrors.Wrap("io_error", "read profile before editing", err)
	}
	beforeHash := sha256.Sum256(before)
	resolved, err := resolveEditorCommand(editor)
	if err != nil {
		return false, err
	}
	cmd := exec.CommandContext(ctx, resolved[0], append(resolved[1:], path)...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return false, apperrors.Wrap("io_error", fmt.Sprintf("editor %q exited with an error; set EDITOR to a working editor", editorCommandDisplay(editor)), err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		return true, apperrors.Wrap("io_error", "read profile after editing", err)
	}
	afterHash := sha256.Sum256(after)
	return beforeHash != afterHash, nil
}

func editorCommandDisplay(editor string) string {
	if strings.TrimSpace(editor) == "" {
		return "vi"
	}
	return editor
}

// resolveEditorCommand splits an EDITOR value (which may carry
// arguments, e.g. "code --wait") into argv. An empty value falls back
// to "vi" on PATH; when that is missing the error hints at EDITOR.
func resolveEditorCommand(editor string) ([]string, error) {
	editor = strings.TrimSpace(editor)
	if editor == "" {
		found, err := exec.LookPath("vi")
		if err != nil {
			return nil, apperrors.New("io_error", "no editor available: $EDITOR is unset and \"vi\" was not found on PATH; set EDITOR to your editor (e.g. EDITOR=nano)")
		}
		return []string{found}, nil
	}
	fields := strings.Fields(editor)
	if len(fields) == 0 {
		return nil, apperrors.New("io_error", "no editor available: set EDITOR to your editor (e.g. EDITOR=nano)")
	}
	if found, err := exec.LookPath(fields[0]); err == nil {
		fields[0] = found
	}
	return fields, nil
}
