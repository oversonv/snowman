package transaction

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversonv/snowman/internal/debuglog"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

// Hooks carries caller-supplied format knowledge into the generic journal
// engine (ARCH-04). Transaction itself knows only path safety and journal
// mechanics; the owner of the profile/store/settings formats (config)
// supplies these funcs via config.JournalHooks(). A zero Hooks means
// generic-only validation. Hooks are passed as a trailing variadic so
// existing call sites keep compiling unchanged.
type Hooks struct {
	// ValidateFileChange performs format-specific content validation for a
	// non-delete (and, for path-kind classification, any) FileChange, after
	// transaction's generic path-safety checks have passed.
	ValidateFileChange func(paths platform.AppPaths, change FileChange) error
	// ValidateLinkTarget reports whether target is a managed command target
	// for command ("" = any managed target).
	ValidateLinkTarget func(paths platform.AppPaths, command, target string) bool
	// ValidateJournal performs format-specific whole-journal checks
	// (e.g. generation-pointer/manifest coherence, singleton contents).
	ValidateJournal func(paths platform.AppPaths, journal Journal) error
	// SaveDatabase persists db to path. Nil = generic JSON write.
	SaveDatabase func(path string, db domain.Database) error
	// ResolveProfilePath resolves a profile filename inside profilesDir.
	// Nil = generic join confined to profilesDir.
	ResolveProfilePath func(profilesDir, filename string) (string, error)
}

// linkDirPath resolves the directory a journal link lives in: Dir when
// set (per-profile env bin), else the global compat bin.
func linkDirPath(paths platform.AppPaths, link Link) string {
	if link.Dir != "" {
		return link.Dir
	}
	return paths.Bin
}

// farmThroughTarget reports whether target is a compat-farm
// through-current link target (<profiles>/.farm/current/bin/<name>),
// returning the farm root and the `current` path to validate instead.
func farmThroughTarget(profilesDir, target string) (string, string, bool) {
	farmRoot := filepath.Join(profilesDir, ".farm")
	currentPath := filepath.Join(farmRoot, "current")
	binPrefix := filepath.Join(currentPath, "bin") + string(filepath.Separator)
	if !strings.HasPrefix(target, binPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(target, binPrefix)
	if rest == "" || strings.ContainsRune(rest, filepath.Separator) {
		return "", "", false
	}
	return farmRoot, currentPath, true
}

// linkDirRoot is the confinement root for symlink-parent checks on a
// link path: Bin for farm links, Profiles for env-root links.
func linkDirRoot(paths platform.AppPaths, link Link) string {
	if link.Dir != "" {
		return paths.Profiles
	}
	return paths.Bin
}

func hooksFrom(opts []Hooks) Hooks {
	if len(opts) == 0 {
		return Hooks{}
	}
	return opts[0]
}

type Move struct {
	Kind        string `json:"kind"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
}
type Link struct {
	Name      string `json:"name"`
	OldTarget string `json:"old_target"`
	NewTarget string `json:"new_target"`
	// Dir is the directory the link lives in. Empty means the global
	// compat bin (paths.Bin) — the pre-env-roots journal shape. Env-root
	// links (ENV-ROOTS Phase 5) set Dir to the absolute per-profile
	// profiles/<name>/env/bin directory; the same tool name may then
	// appear once per Dir in one journal.
	Dir string `json:"dir,omitempty"`
}
type FileChange struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
	Backup  []byte `json:"backup,omitempty"`
	Content []byte `json:"content,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}
type Journal struct {
	State                 string       `json:"state"`
	StageRoot             string       `json:"stage_root"`
	DatabaseExisted       bool         `json:"database_existed"`
	DatabaseBackup        []byte       `json:"database_backup"`
	SettingsChanged       bool         `json:"settings_changed,omitempty"`
	SettingsExisted       bool         `json:"settings_existed,omitempty"`
	SettingsBackup        []byte       `json:"settings_backup,omitempty"`
	SettingsContent       []byte       `json:"settings_content,omitempty"`
	ProfileChanged        bool         `json:"profile_changed,omitempty"`
	ProfileName           string       `json:"profile_name,omitempty"`
	ProfileExisted        bool         `json:"profile_existed,omitempty"`
	ProfileBackup         []byte       `json:"profile_backup,omitempty"`
	ProfileContent        []byte       `json:"profile_content,omitempty"`
	CurrentProfileChanged bool         `json:"current_profile_changed,omitempty"`
	CurrentProfileExisted bool         `json:"current_profile_existed,omitempty"`
	CurrentProfileBackup  []byte       `json:"current_profile_backup,omitempty"`
	CurrentProfileContent []byte       `json:"current_profile_content,omitempty"`
	Moves                 []Move       `json:"moves"`
	Links                 []Link       `json:"links"`
	Files                 []FileChange `json:"files,omitempty"`
}

func CaptureFileChange(path string, content []byte, mode os.FileMode, remove bool) (FileChange, error) {
	change := FileChange{Path: filepath.Clean(path), Content: append([]byte(nil), content...), Mode: uint32(mode.Perm()), Delete: remove}
	info, err := os.Lstat(change.Path)
	if os.IsNotExist(err) {
		return change, nil
	}
	if err != nil {
		return FileChange{}, err
	}
	if !info.Mode().IsRegular() {
		return FileChange{}, apperrors.New("invalid_config", "transaction metadata path must be a regular file")
	}
	backup, err := os.ReadFile(change.Path)
	if err != nil {
		return FileChange{}, err
	}
	change.Existed = true
	change.Backup = backup
	return change, nil
}

// validateFileChange is the generic (format-free) half of file-change
// validation; kept with its original signature for in-package tests. Format
// content checks live in Hooks.ValidateFileChange (config).
func validateFileChange(paths platform.AppPaths, change FileChange) error {
	return validateFileChangeHooks(paths, change, Hooks{})
}

func validateFileChangeHooks(paths platform.AppPaths, change FileChange, hooks Hooks) error {
	if !filepath.IsAbs(change.Path) || filepath.Clean(change.Path) != change.Path || (change.Mode != 0o600 && change.Mode != 0o644 && change.Mode != 0o755) {
		return fmt.Errorf("invalid transaction metadata file path or mode")
	}
	if !change.Existed && len(change.Backup) != 0 {
		return fmt.Errorf("transaction metadata has a backup for a missing file")
	}
	if change.Delete && len(change.Content) != 0 {
		return fmt.Errorf("transaction metadata delete contains replacement content")
	}
	if change.Delete && change.Mode == 0 {
		return fmt.Errorf("transaction metadata delete has no restore mode")
	}
	if !platform.PathWithin(paths.Profiles, change.Path) {
		return fmt.Errorf("transaction metadata path is outside profiles")
	}
	if err := platform.ValidateNoSymlinkParents(paths.Profiles, change.Path); err != nil {
		return fmt.Errorf("unsafe transaction metadata path: %w", err)
	}
	if hooks.ValidateFileChange != nil {
		return hooks.ValidateFileChange(paths, change)
	}
	return nil
}

// validSingleSegmentName is the generic single-segment path-name check
// (identical predicate to the former store package name check, kept
// local so transaction does not import store; ARCH-04).
func validSingleSegmentName(name string) bool {
	return name != "" && name != "." && name != ".." && !filepath.IsAbs(name) && filepath.Base(name) == name && !strings.Contains(name, "\\")
}

// resolveProfilePath resolves the ProfileChanged singleton path. With a
// hook it delegates to the format owner; generically it confines the join
// to the profiles directory.
func resolveProfilePath(paths platform.AppPaths, filename string, hooks Hooks) (string, error) {
	if hooks.ResolveProfilePath != nil {
		return hooks.ResolveProfilePath(paths.Profiles, filename)
	}
	path := filepath.Join(paths.Profiles, filename)
	if !platform.PathWithin(paths.Profiles, path) {
		return "", fmt.Errorf("invalid profile in transaction")
	}
	return path, nil
}

func Recover(paths platform.AppPaths, hooks ...Hooks) error {
	return RecoverWithSync(paths, platform.SyncDirectory, hooks...)
}

func RecoverWithSync(paths platform.AppPaths, syncDir func(string) error, hooks ...Hooks) error {
	hooksVal := hooksFrom(hooks)
	raw, err := os.ReadFile(paths.Transaction)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var journal Journal
	if err := json.Unmarshal(raw, &journal); err != nil {
		return fmt.Errorf("invalid transaction journal: %w", err)
	}
	if err := ValidateJournal(paths, journal, hooksVal); err != nil {
		return fmt.Errorf("invalid transaction journal: %w", err)
	}
	if journal.State == "committed" {
		if err := os.RemoveAll(journal.StageRoot); err != nil {
			return err
		}
		if err := syncDir(paths.Staging); err != nil {
			return err
		}
		if err := os.Remove(paths.Transaction); err != nil {
			return err
		}
		return syncDir(paths.Set)
	}
	if journal.State != "prepared" {
		return fmt.Errorf("unknown transaction state %q", journal.State)
	}
	if err := rollbackWithSync(paths, journal, syncDir, hooksVal); err != nil {
		return err
	}
	return nil
}

func ValidateJournal(paths platform.AppPaths, journal Journal, hooks ...Hooks) error {
	hooksVal := hooksFrom(hooks)
	stagingInfo, stagingErr := os.Lstat(paths.Staging)
	if stagingErr != nil || !stagingInfo.IsDir() || stagingInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("transaction staging directory is missing or invalid")
	}
	if !filepath.IsAbs(journal.StageRoot) || filepath.Dir(filepath.Clean(journal.StageRoot)) != filepath.Clean(paths.Staging) || filepath.Base(journal.StageRoot) == "." || filepath.Base(journal.StageRoot) == ".." {
		return fmt.Errorf("transaction staging path is outside the staging directory")
	}
	if stageInfo, err := os.Lstat(journal.StageRoot); err == nil {
		if !stageInfo.IsDir() || stageInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("transaction staging root is not a real directory")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	moveSources := make(map[string]bool, len(journal.Moves))
	moveDestinations := make(map[string]bool, len(journal.Moves))
	for _, move := range journal.Moves {
		if !filepath.IsAbs(move.Source) || !filepath.IsAbs(move.Destination) || filepath.Clean(move.Source) != move.Source || filepath.Clean(move.Destination) != move.Destination {
			return fmt.Errorf("transaction contains a relative move path")
		}
		if moveSources[move.Source] || moveDestinations[move.Destination] {
			return fmt.Errorf("transaction contains duplicate move paths")
		}
		moveSources[move.Source] = true
		moveDestinations[move.Destination] = true
		switch move.Kind {
		case "install":
			newRoot := filepath.Join(journal.StageRoot, "new")
			if !platform.PathWithin(newRoot, move.Source) || filepath.Dir(move.Source) != newRoot || !platform.PathWithin(paths.Store, move.Destination) || filepath.Dir(move.Destination) != filepath.Clean(paths.Store) || filepath.Base(move.Source) != filepath.Base(move.Destination) || !validSingleSegmentName(filepath.Base(move.Source)) {
				return fmt.Errorf("invalid package installation move")
			}
			if err := platform.ValidateNoSymlinkParents(journal.StageRoot, move.Source); err != nil {
				return fmt.Errorf("unsafe package installation source: %w", err)
			}
			if err := platform.ValidateNoSymlinkParents(paths.Store, move.Destination); err != nil {
				return fmt.Errorf("unsafe package installation destination: %w", err)
			}
			if err := validateMoveDirectory(move.Source); err != nil {
				return err
			}
			if err := validateMoveDirectory(move.Destination); err != nil {
				return err
			}
		case "remove":
			oldRoot := filepath.Join(journal.StageRoot, "old")
			if !platform.PathWithin(paths.Store, move.Source) || filepath.Dir(move.Source) != filepath.Clean(paths.Store) || !validSingleSegmentName(filepath.Base(move.Source)) || !platform.PathWithin(oldRoot, move.Destination) || filepath.Dir(move.Destination) != oldRoot || filepath.Base(move.Source) != filepath.Base(move.Destination) {
				return fmt.Errorf("invalid package removal move")
			}
			if err := platform.ValidateNoSymlinkParents(paths.Store, move.Source); err != nil {
				return fmt.Errorf("unsafe package removal source: %w", err)
			}
			if err := platform.ValidateNoSymlinkParents(journal.StageRoot, move.Destination); err != nil {
				return fmt.Errorf("unsafe package removal destination: %w", err)
			}
			if err := validateMoveDirectory(move.Source); err != nil {
				return err
			}
			if err := validateMoveDirectory(move.Destination); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown transaction move kind %q", move.Kind)
		}
	}
	linkNames := make(map[string]bool, len(journal.Links))
	for _, link := range journal.Links {
		if link.Name == "" || filepath.Base(link.Name) != link.Name || strings.ContainsAny(link.Name, `/\`) || link.Name == "." || link.Name == ".." {
			return fmt.Errorf("invalid entrypoint name in transaction")
		}
		if link.Dir != "" && (!filepath.IsAbs(link.Dir) || filepath.Clean(link.Dir) != link.Dir || !platform.PathWithin(paths.Profiles, link.Dir)) {
			return fmt.Errorf("invalid entrypoint link directory in transaction")
		}
		linkKey := link.Dir + "\x00" + link.Name
		if linkNames[linkKey] {
			return fmt.Errorf("transaction contains duplicate command link mutations")
		}
		linkNames[linkKey] = true
		for _, target := range []struct {
			path    string
			command string
		}{{link.OldTarget, ""}, {link.NewTarget, link.Name}} {
			if target.path != "" && (!filepath.IsAbs(target.path) || (hooksVal.ValidateLinkTarget != nil && !hooksVal.ValidateLinkTarget(paths, target.command, target.path))) {
				return fmt.Errorf("invalid entrypoint target in transaction")
			}
			if target.path != "" {
				root := paths.Store
				checkPath := target.path
				if !platform.PathWithin(paths.Store, target.path) {
					root = paths.Profiles
					// ENV-ROOTS farm targets (.farm/current/bin/<name>)
					// traverse the intentional `current` symlink by
					// design; validate parents only up to `current`
					// itself (the farm root must be a real dir).
					if farmRoot, currentPath, ok := farmThroughTarget(paths.Profiles, target.path); ok {
						root, checkPath = farmRoot, currentPath
					}
				}
				if err := platform.ValidateNoSymlinkParents(root, checkPath); err != nil {
					return fmt.Errorf("unsafe entrypoint target: %w", err)
				}
			}
		}
	}
	for _, change := range journal.Files {
		if err := validateFileChangeHooks(paths, change, hooksVal); err != nil {
			return err
		}
	}
	filePaths := make(map[string]bool, len(journal.Files))
	for _, change := range journal.Files {
		if filePaths[change.Path] {
			return fmt.Errorf("transaction changes one metadata path more than once")
		}
		filePaths[change.Path] = true
	}
	if hooksVal.ValidateJournal != nil {
		if err := hooksVal.ValidateJournal(paths, journal); err != nil {
			return err
		}
	}
	return nil
}

func validateMoveDirectory(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("transaction move path must be a real directory: %s", path)
	}
	return nil
}

func Apply(paths platform.AppPaths, journal Journal, db domain.Database, hooks ...Hooks) error {
	return ApplyObserved(paths, journal, db, nil, hooks...)
}

// ApplyContext is Apply honoring ctx (BUG-13). Cancellation is polled
// only at phase/loop boundaries (entry, pre-prepared validation loops,
// before the prepared journal, per move/file/link, and immediately
// before the committed journal) — never per byte/file-sync, since each
// such step is one rename/write/sync and the poll is a single
// ctx.Err() read. Before the committed journal is durable a
// cancellation rolls back through the existing fail() machinery (or
// cleanupUnprepared before preparation); after it, cancellation is
// ignored and Apply finishes cleanup returning success, because the
// commit is already durable and reporting failure would misreport a
// completed install. Returned cancellation errors wrap ctx.Err()
// (errors.Is(err, context.Canceled|DeadlineExceeded) holds).
func ApplyContext(ctx context.Context, paths platform.AppPaths, journal Journal, db domain.Database, hooks ...Hooks) error {
	return ApplyObservedContext(ctx, paths, journal, db, nil, hooks...)
}

// ApplyObserved allows tests to stop at durable mutation boundaries,
// leaving the journal behind as if the process had exited at that point.
func ApplyObserved(paths platform.AppPaths, journal Journal, db domain.Database, afterMutation func(string) error, hooks ...Hooks) error {
	return applyObserved(context.Background(), paths, journal, db, afterMutation, hooksFrom(hooks))
}

// ApplyObservedContext is ApplyObserved with ctx honored as in ApplyContext.
func ApplyObservedContext(ctx context.Context, paths platform.AppPaths, journal Journal, db domain.Database, afterMutation func(string) error, hooks ...Hooks) error {
	return applyObserved(ctx, paths, journal, db, afterMutation, hooksFrom(hooks))
}

func applyObserved(ctx context.Context, paths platform.AppPaths, journal Journal, db domain.Database, afterMutation func(string) error, hooks Hooks) error {
	// cancelledErr returns a wrapped ctx error iff ctx is done. The wrap
	// preserves errors.Is(err, context.Canceled|DeadlineExceeded) via
	// AppError.Unwrap, so reportError still maps it to exit 130.
	cancelledErr := func() error {
		if ctx == nil || ctx.Err() == nil {
			return nil
		}
		return apperrors.Wrap("transaction_failed", "operation cancelled before commit", ctx.Err())
	}
	checkpoint := func(name string) error {
		if afterMutation == nil {
			return nil
		}
		return afterMutation(name)
	}
	cleanupUnprepared := func() {
		stageRoot := filepath.Clean(journal.StageRoot)
		stagingInfo, stagingErr := os.Lstat(paths.Staging)
		if filepath.IsAbs(journal.StageRoot) && filepath.Dir(stageRoot) == filepath.Clean(paths.Staging) && filepath.Base(stageRoot) != "." && filepath.Base(stageRoot) != ".." && stagingErr == nil && stagingInfo.IsDir() && stagingInfo.Mode()&os.ModeSymlink == 0 {
			_ = os.RemoveAll(stageRoot)
			platform.SyncDirectory(paths.Staging)
		}
	}
	if err := cancelledErr(); err != nil {
		cleanupUnprepared()
		return err
	}
	if err := ValidateJournal(paths, journal, hooks); err != nil {
		cleanupUnprepared()
		return apperrors.Wrap("transaction_failed", "validate transaction before commit", err)
	}
	for _, change := range journal.Files {
		if err := cancelledErr(); err != nil {
			cleanupUnprepared()
			return err
		}
		info, err := os.Lstat(change.Path)
		if !change.Existed {
			if err == nil {
				cleanupUnprepared()
				return apperrors.New("transaction_failed", "profile metadata path appeared before commit: "+change.Path)
			}
			if !os.IsNotExist(err) {
				cleanupUnprepared()
				return apperrors.Wrap("io_error", "check profile metadata before commit", err)
			}
			continue
		}
		if err != nil {
			cleanupUnprepared()
			return apperrors.Wrap("transaction_failed", "profile metadata changed before commit", err)
		}
		if !info.Mode().IsRegular() {
			cleanupUnprepared()
			return apperrors.New("transaction_failed", "profile metadata changed before commit: "+change.Path)
		}
		current, err := os.ReadFile(change.Path)
		if err != nil {
			cleanupUnprepared()
			return apperrors.Wrap("io_error", "check profile metadata before commit", err)
		}
		if !bytes.Equal(current, change.Backup) {
			cleanupUnprepared()
			return apperrors.New("transaction_failed", "profile metadata changed before commit: "+change.Path)
		}
	}
	for _, link := range journal.Links {
		if err := cancelledErr(); err != nil {
			cleanupUnprepared()
			return err
		}
		path := filepath.Join(linkDirPath(paths, link), link.Name)
		if err := platform.ValidateNoSymlinkParents(linkDirRoot(paths, link), path); err != nil {
			cleanupUnprepared()
			return apperrors.Wrap("invalid_config", "unsafe command link path", err)
		}
		current, err := ReadLink(path)
		if err != nil {
			cleanupUnprepared()
			return err
		}
		if current != link.OldTarget {
			cleanupUnprepared()
			return apperrors.New("transaction_failed", "command link changed before commit: "+link.Name)
		}
	}
	if err := platform.SyncTree(journal.StageRoot, platform.SyncRegularFile, platform.SyncDirectory); err != nil {
		cleanupUnprepared()
		return apperrors.Wrap("io_error", "persist staged transaction data", err)
	}
	if err := platform.SyncDirectory(paths.Staging); err != nil {
		cleanupUnprepared()
		return apperrors.Wrap("io_error", "persist transaction staging entry", err)
	}
	if err := cancelledErr(); err != nil {
		cleanupUnprepared()
		return err
	}
	journal.State = "prepared"
	if err := platform.AtomicWriteJSONWithin(paths.Set, paths.Transaction, journal); err != nil {
		_ = os.RemoveAll(journal.StageRoot)
		return err
	}
	if err := checkpoint("prepared_journal"); err != nil {
		return err
	}
	fail := func(cause error) error {
		rollbackErr := Rollback(paths, journal, hooks)
		if rollbackErr != nil {
			// Debug trace (rare/catastrophic only): both the mutation and
			// its rollback failed, leaving on-disk state unknown. Without
			// this line a "rollback failed" report shows only the final
			// error chain with no explicit marker that manual recovery
			// may be required.
			debuglog.Event(ctx, "transaction_rollback_failed", "cause", cause, "rollback_err", rollbackErr)
			return fmt.Errorf("%w; rollback failed: %w", cause, rollbackErr)
		}
		return cause
	}
	// Prepared but not yet committed: cancellation rolls back cleanly.
	if err := cancelledErr(); err != nil {
		return fail(err)
	}
	// PERF-07: directory syncs are coalesced per phase. The load-bearing
	// ordering points are unchanged: staged files were synced by SyncTree
	// and the prepared journal (file + parent dir) was synced above,
	// before any mutation. Recovery from a prepared journal is
	// existence-based (moves/links/files are rolled back to the journaled
	// backups regardless of whether an unsynced rename survived), so
	// syncing a directory once after its batch of renames/writes — instead
	// of after every single one — loses no durability: the batch sync
	// covers every preceding entry change in that directory. All dirty
	// directories are synced before the committed journal is written.
	var dirtyDirs []string
	markDir := func(dir string) { dirtyDirs = append(dirtyDirs, dir) }
	syncDirtyDirs := func() error {
		if len(dirtyDirs) == 0 {
			return nil
		}
		err := platform.SyncDirectories(dirtyDirs)
		dirtyDirs = nil
		return err
	}
	for index, move := range journal.Moves {
		if err := cancelledErr(); err != nil {
			return fail(err)
		}
		if err := platform.EnsureDirectory(filepath.Dir(move.Destination), 0o755); err != nil {
			return fail(err)
		}
		if err := os.Rename(move.Source, move.Destination); err != nil {
			return fail(err)
		}
		markDir(filepath.Dir(move.Source))
		markDir(filepath.Dir(move.Destination))
		if err := checkpoint(fmt.Sprintf("move:%d", index)); err != nil {
			return err
		}
	}
	if err := syncDirtyDirs(); err != nil {
		return fail(err)
	}
	if err := cancelledErr(); err != nil {
		return fail(err)
	}
	// ATOMIC-P4 single-pointer activation: Files apply before every
	// other metadata write. Callers order Files [manifest, launchers...,
	// pointer], so the generation selector (.generation) is the last
	// generation file and the ONE activation point; Links apply
	// immediately after, re-derived from the new generation. The
	// settings/profile/current-profile singletons and finally the
	// (derived-cache) database write follow — all still journaled with
	// backups, so a crash before the committed journal rolls every
	// element back to the pre-switch state exactly (Recover), while
	// concurrent readers between pointer and the trailing writes see
	// old declaration/DB against the new generation, never the reverse
	// mixed view (new declaration/DB against the old selector).
	for index, change := range journal.Files {
		if err := cancelledErr(); err != nil {
			return fail(err)
		}
		dir, err := applyFileChangeDeferred(change)
		if err != nil {
			return fail(err)
		}
		markDir(dir)
		if err := checkpoint(fmt.Sprintf("file:%d", index)); err != nil {
			return err
		}
	}
	for index, link := range journal.Links {
		if err := cancelledErr(); err != nil {
			return fail(err)
		}
		dir := linkDirPath(paths, link)
		path := filepath.Join(dir, link.Name)
		if link.Dir != "" {
			// Env-root dirs are created lazily (per-profile, dynamic):
			// the journal apply owns creating the target dir so a
			// crash-recovered journal never depends on pre-created dirs.
			if err := platform.EnsureDirectory(dir, 0o755); err != nil {
				return fail(err)
			}
		}
		if link.NewTarget == "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return fail(err)
			}
		} else if err := platform.AtomicSymlinkDeferredDirSync(link.NewTarget, path); err != nil {
			return fail(err)
		}
		markDir(dir)
		if err := checkpoint(fmt.Sprintf("link:%d", index)); err != nil {
			return err
		}
	}
	if journal.SettingsChanged {
		if err := cancelledErr(); err != nil {
			return fail(err)
		}
		if err := platform.AtomicWriteFileDeferredDirSync(paths.Settings, journal.SettingsContent, 0o644); err != nil {
			return fail(err)
		}
		markDir(filepath.Dir(paths.Settings))
		if err := checkpoint("settings"); err != nil {
			return err
		}
	}
	if journal.ProfileChanged {
		if err := cancelledErr(); err != nil {
			return fail(err)
		}
		path, pathErr := resolveProfilePath(paths, journal.ProfileName, hooks)
		if pathErr != nil {
			return fail(pathErr)
		}
		if err := platform.AtomicWriteFileDeferredDirSync(path, journal.ProfileContent, 0o644); err != nil {
			return fail(err)
		}
		markDir(filepath.Dir(path))
		if err := checkpoint("profile"); err != nil {
			return err
		}
	}
	if journal.CurrentProfileChanged {
		if err := cancelledErr(); err != nil {
			return fail(err)
		}
		if err := platform.AtomicWriteFileDeferredDirSync(paths.CurrentProfile, journal.CurrentProfileContent, 0o600); err != nil {
			return fail(err)
		}
		markDir(filepath.Dir(paths.CurrentProfile))
		if err := checkpoint("current_profile"); err != nil {
			return err
		}
	}
	// The database is a derived cache (Phase 3): written last, after
	// activation is fully in place. Its journal backup still restores
	// the exact pre-switch bytes on rollback; if the journal itself is
	// lost externally after activation, the next load reconciles the
	// stale cache against the sealed manifests (manifest-wins), so no
	// mixed view survives a load.
	if err := saveDatabase(paths.Database, db, hooks); err != nil {
		return fail(err)
	}
	if err := checkpoint("database"); err != nil {
		return err
	}
	// Every mutation is in place and every file's data was fsynced before
	// its rename; sync each dirty directory once now, before the committed
	// state becomes durable in the journal.
	if err := syncDirtyDirs(); err != nil {
		return fail(err)
	}
	// Last pre-commit poll (backstop for cancellations arriving during
	// the final singleton/loop step): still rollback-able here.
	if err := cancelledErr(); err != nil {
		return fail(err)
	}
	// Point of no return (BUG-13 sub-claim C): once the committed
	// journal below is durable, ctx is deliberately never polled again.
	// Cleanup finishes unconditionally and Apply returns success, so a
	// cancellation arriving after commit cannot misreport a completed
	// transaction as failed.
	journal.State = "committed"
	if err := platform.AtomicWriteJSONWithin(paths.Set, paths.Transaction, journal); err != nil {
		return fail(err)
	}
	// Debug trace: point of no return. Post-commit cleanup failures
	// below return raw errors indistinguishable at the CLI from
	// pre-commit failures; if this marker is the last transaction
	// event in debug.log, the failure happened during cleanup of an
	// already-committed transaction (recoverable by rerunning).
	debuglog.Event(ctx, "transaction_committed")
	if err := checkpoint("committed_journal"); err != nil {
		return err
	}
	if err := os.RemoveAll(journal.StageRoot); err != nil {
		return err
	}
	if err := platform.SyncDirectory(paths.Staging); err != nil {
		return err
	}
	if err := checkpoint("stage_cleanup"); err != nil {
		return err
	}
	if err := os.Remove(paths.Transaction); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := platform.SyncDirectory(paths.Set); err != nil {
		return err
	}
	return checkpoint("transaction_cleanup")
}

func Rollback(paths platform.AppPaths, journal Journal, hooks ...Hooks) error {
	return rollbackWithSync(paths, journal, platform.SyncDirectory, hooksFrom(hooks))
}

func rollbackWithSync(paths platform.AppPaths, journal Journal, syncDir func(string) error, hooks Hooks) error {
	var first error
	recordErr := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	recordErr(rollbackJournalFiles(journal.Files, syncDir))
	recordErr(rollbackJournalLinks(paths, journal.Links, syncDir))
	recordErr(rollbackJournalMoves(journal.Moves, syncDir))
	recordErr(rollbackJournalMetadata(paths, journal, syncDir, hooks))
	if first == nil {
		if err := os.RemoveAll(journal.StageRoot); err != nil {
			first = err
		} else {
			recordErr(syncDir(paths.Staging))
		}
	}
	if first == nil {
		recordErr(removeFileAndSync(paths.Transaction, syncDir))
	}
	return first
}

func rollbackJournalFiles(files []FileChange, syncDir func(string) error) error {
	var first error
	recordErr := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	for i := len(files) - 1; i >= 0; i-- {
		change := files[i]
		if change.Existed {
			recordErr(platform.AtomicWriteFile(change.Path, change.Backup, os.FileMode(change.Mode)))
			continue
		}
		if err := os.Remove(change.Path); err != nil && !os.IsNotExist(err) {
			recordErr(err)
		} else {
			recordErr(syncDir(filepath.Dir(change.Path)))
		}
	}
	return first
}

func rollbackJournalLinks(paths platform.AppPaths, links []Link, syncDir func(string) error) error {
	var first error
	recordErr := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	for i := len(links) - 1; i >= 0; i-- {
		link := links[i]
		dir := linkDirPath(paths, link)
		path := filepath.Join(dir, link.Name)
		if link.OldTarget == "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				recordErr(err)
			} else {
				recordErr(syncDir(dir))
			}
			continue
		}
		if link.Dir != "" {
			recordErr(platform.EnsureDirectory(dir, 0o755))
		}
		recordErr(platform.AtomicSymlink(link.OldTarget, path))
	}
	return first
}

func rollbackJournalMoves(moves []Move, syncDir func(string) error) error {
	var first error
	recordErr := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	for i := len(moves) - 1; i >= 0; i-- {
		move := moves[i]
		switch move.Kind {
		case "install":
			_, sourceErr := os.Lstat(move.Source)
			if !os.IsNotExist(sourceErr) {
				recordErr(sourceErr)
				continue
			}
			shouldRemove, checkErr := canSafelyRemoveInstalledMove(moves, move.Destination)
			recordErr(checkErr)
			if !shouldRemove {
				continue
			}
			if err := os.RemoveAll(move.Destination); err != nil {
				recordErr(err)
			} else {
				recordErr(syncDir(filepath.Dir(move.Destination)))
			}
		case "remove":
			if _, err := os.Lstat(move.Destination); err == nil {
				if e := platform.EnsureDirectory(filepath.Dir(move.Source), 0o755); e != nil {
					recordErr(e)
				} else if e := os.Rename(move.Destination, move.Source); e != nil {
					recordErr(e)
				} else {
					recordErr(syncDir(filepath.Dir(move.Destination)))
					recordErr(syncDir(filepath.Dir(move.Source)))
				}
			} else if os.IsNotExist(err) {
				if _, sourceErr := os.Lstat(move.Source); os.IsNotExist(sourceErr) {
					recordErr(fmt.Errorf("cannot restore removed package; both source and backup are missing: %s", move.Source))
				} else {
					recordErr(sourceErr)
				}
			} else {
				recordErr(err)
			}
		}
	}
	return first
}

func canSafelyRemoveInstalledMove(moves []Move, destination string) (bool, error) {
	for _, previous := range moves {
		if previous.Kind == "remove" && previous.Source == destination {
			_, backupErr := os.Lstat(previous.Destination)
			if os.IsNotExist(backupErr) {
				return false, nil
			}
			if backupErr != nil {
				return false, backupErr
			}
			return true, nil
		}
	}
	return true, nil
}

func rollbackJournalMetadata(paths platform.AppPaths, journal Journal, syncDir func(string) error, hooks Hooks) error {
	var first error
	recordErr := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	if journal.DatabaseExisted {
		recordErr(platform.AtomicWriteFile(paths.Database, journal.DatabaseBackup, 0o644))
	} else {
		recordErr(removeFileAndSync(paths.Database, syncDir))
	}
	if journal.SettingsChanged {
		if journal.SettingsExisted {
			recordErr(platform.AtomicWriteFile(paths.Settings, journal.SettingsBackup, 0o644))
		} else {
			recordErr(removeFileAndSync(paths.Settings, syncDir))
		}
	}
	if journal.ProfileChanged {
		path, pathErr := resolveProfilePath(paths, journal.ProfileName, hooks)
		if pathErr != nil {
			recordErr(pathErr)
		} else if journal.ProfileExisted {
			recordErr(platform.AtomicWriteFile(path, journal.ProfileBackup, 0o644))
		} else {
			recordErr(removeFileAndSync(path, syncDir))
		}
	}
	if journal.CurrentProfileChanged {
		if journal.CurrentProfileExisted {
			recordErr(platform.AtomicWriteFile(paths.CurrentProfile, journal.CurrentProfileBackup, 0o600))
		} else {
			recordErr(removeFileAndSync(paths.CurrentProfile, syncDir))
		}
	}
	return first
}

// saveDatabase persists db via the format owner's hook when supplied
// (config passes the store package saver); generically it is a plain JSON write.
func saveDatabase(path string, db domain.Database, hooks Hooks) error {
	if hooks.SaveDatabase != nil {
		return hooks.SaveDatabase(path, db)
	}
	return platform.AtomicWriteJSON(path, db)
}

func removeFileAndSync(path string, syncDir func(string) error) error {
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return syncDir(filepath.Dir(path))
}

// applyFileChangeDeferred applies change without syncing its parent
// directory (PERF-07) and returns that parent directory for the caller's
// coalesced sync. File data is still fsynced before the rename.
func applyFileChangeDeferred(change FileChange) (string, error) {
	dir := filepath.Dir(change.Path)
	if change.Delete {
		if err := os.Remove(change.Path); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		return dir, nil
	}
	if err := platform.AtomicWriteFileDeferredDirSync(change.Path, change.Content, os.FileMode(change.Mode)); err != nil {
		return "", err
	}
	return dir, nil
}

func ReadLink(path string) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return "", apperrors.New("binary_conflict", filepath.Base(path))
	}
	return os.Readlink(path)
}

func DatabaseBackup(path string) (bool, []byte, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if !info.Mode().IsRegular() {
		return false, nil, apperrors.New("invalid_database", "transaction database path must be a regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, nil, err
	}
	return true, raw, nil
}
