package transaction

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

type Move struct {
	Kind        string `json:"kind"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
}
type Link struct {
	Name      string `json:"name"`
	OldTarget string `json:"old_target"`
	NewTarget string `json:"new_target"`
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

func validateFileChange(paths platform.AppPaths, change FileChange) error {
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

	profile, id, kind, err := profileMetadataPath(paths, change.Path)
	if err != nil {
		return err
	}
	if err := platform.ValidateNoSymlinkParents(paths.Profiles, change.Path); err != nil {
		return fmt.Errorf("unsafe transaction metadata path: %w", err)
	}
	if change.Mode == 0o755 && kind != "launcher" {
		return fmt.Errorf("executable mode is allowed only for profile launchers")
	}
	if !change.Delete {
		switch kind {
		case "profile":
			if _, err := settingsformat.ParseProfileTOML(string(change.Content)); err != nil {
				return fmt.Errorf("invalid profile content in transaction: %w", err)
			}
		case "profile-lock":
			filename := strings.TrimSpace(string(change.Content))
			path, err := profilefiles.ProfilePath(paths.Profiles, filename)
			if err != nil {
				return fmt.Errorf("invalid default profile in transaction: %w", err)
			}
			if info, statErr := os.Lstat(path); statErr != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("default profile in transaction does not exist")
			}
		case "current-profile":
			filename := strings.TrimSpace(string(change.Content))
			path, err := profilefiles.ProfilePath(paths.Profiles, filename)
			if err != nil {
				return fmt.Errorf("invalid current profile in transaction: %w", err)
			}
			if info, statErr := os.Lstat(path); statErr != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("current profile in transaction does not exist")
			}
		case "generation-pointer":
			if !profilefiles.ValidID(strings.TrimSpace(string(change.Content))) {
				return fmt.Errorf("invalid generation pointer in transaction")
			}
		case "generation-manifest":
			if err := profilefiles.ValidatePayload(change.Content, profile, id); err != nil {
				return err
			}
		case "launcher":
			if !strings.HasPrefix(string(change.Content), "#!/") || !strings.Contains(string(change.Content), "\nexec '") {
				return fmt.Errorf("invalid profile launcher content")
			}
		}
	}
	return nil
}

func profileMetadataPath(paths platform.AppPaths, path string) (profile, id, kind string, err error) {
	switch path {
	case paths.ProfilesLock:
		return "", "", "profile-lock", nil
	case paths.CurrentProfile:
		return "", "", "current-profile", nil
	}
	rel, err := filepath.Rel(paths.Profiles, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", "", "", fmt.Errorf("transaction metadata path is outside profiles")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 1 {
		filename, validateErr := profilefiles.Filename(strings.TrimSuffix(parts[0], ".toml"))
		if validateErr != nil || filename != parts[0] {
			return "", "", "", fmt.Errorf("invalid profile metadata path")
		}
		return filename, "", "profile", nil
	}
	profile, err = profilefiles.Filename(parts[0])
	if err != nil {
		return "", "", "", fmt.Errorf("invalid profile metadata path: %w", err)
	}
	if len(parts) == 2 && parts[1] == ".generation" {
		expected, pathErr := profilefiles.PointerPath(paths.Profiles, profile)
		if pathErr != nil || expected != path {
			return "", "", "", fmt.Errorf("invalid generation pointer path")
		}
		return profile, "", "generation-pointer", nil
	}
	if len(parts) == 3 && parts[1] == "generations" && strings.HasSuffix(parts[2], ".json") {
		id = strings.TrimSuffix(parts[2], ".json")
		expected, pathErr := profilefiles.ManifestPath(paths.Profiles, profile, id)
		if pathErr != nil || expected != path {
			return "", "", "", fmt.Errorf("invalid generation manifest path")
		}
		return profile, id, "generation-manifest", nil
	}
	if len(parts) == 4 && parts[1] == "launchers" {
		id = parts[2]
		if _, pathErr := profilefiles.LauncherPath(paths.Profiles, profile, id, parts[3]); pathErr != nil {
			return "", "", "", fmt.Errorf("invalid profile launcher path")
		}
		return profile, id, "launcher", nil
	}
	return "", "", "", fmt.Errorf("unsupported transaction profile metadata path")
}

func Recover(paths platform.AppPaths) error {
	return RecoverWithSync(paths, platform.SyncDirectory)
}

func RecoverWithSync(paths platform.AppPaths, syncDir func(string) error) error {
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
	if err := ValidateJournal(paths, journal); err != nil {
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
	if err := rollbackWithSync(paths, journal, syncDir); err != nil {
		return err
	}
	return nil
}

func ValidateJournal(paths platform.AppPaths, journal Journal) error {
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
			if !platform.PathWithin(newRoot, move.Source) || filepath.Dir(move.Source) != newRoot || !platform.PathWithin(paths.Store, move.Destination) || filepath.Dir(move.Destination) != filepath.Clean(paths.Store) || filepath.Base(move.Source) != filepath.Base(move.Destination) || !store.SafeStoreDirectoryName(filepath.Base(move.Source)) {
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
			if !platform.PathWithin(paths.Store, move.Source) || filepath.Dir(move.Source) != filepath.Clean(paths.Store) || !store.SafeStoreDirectoryName(filepath.Base(move.Source)) || !platform.PathWithin(oldRoot, move.Destination) || filepath.Dir(move.Destination) != oldRoot || filepath.Base(move.Source) != filepath.Base(move.Destination) {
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
		if linkNames[link.Name] {
			return fmt.Errorf("transaction contains duplicate command link mutations")
		}
		linkNames[link.Name] = true
		for _, target := range []struct {
			path    string
			command string
		}{{link.OldTarget, ""}, {link.NewTarget, link.Name}} {
			if target.path != "" && (!filepath.IsAbs(target.path) || !managedCommandTarget(paths, target.command, target.path)) {
				return fmt.Errorf("invalid entrypoint target in transaction")
			}
			if target.path != "" {
				root := paths.Store
				if !platform.PathWithin(paths.Store, target.path) {
					root = paths.Profiles
				}
				if err := platform.ValidateNoSymlinkParents(root, target.path); err != nil {
					return fmt.Errorf("unsafe entrypoint target: %w", err)
				}
			}
		}
	}
	for _, change := range journal.Files {
		if err := validateFileChange(paths, change); err != nil {
			return err
		}
	}
	filePaths := make(map[string]bool, len(journal.Files))
	for _, change := range journal.Files {
		if filePaths[change.Path] {
			return fmt.Errorf("transaction changes one metadata path more than once")
		}
		filePaths[change.Path] = true
		profile, _, kind, _ := profileMetadataPath(paths, change.Path)
		if kind != "generation-pointer" || change.Delete {
			continue
		}
		id := strings.TrimSpace(string(change.Content))
		manifestPath, pathErr := profilefiles.ManifestPath(paths.Profiles, profile, id)
		if pathErr != nil {
			return pathErr
		}
		manifestInTransaction := false
		for _, candidate := range journal.Files {
			if candidate.Path == manifestPath && !candidate.Delete {
				manifestInTransaction = true
				break
			}
		}
		if !manifestInTransaction {
			if _, readErr := profilefiles.ReadManifest(manifestPath, profile, id); readErr != nil {
				return fmt.Errorf("generation pointer references an unavailable manifest: %w", readErr)
			}
		}
	}
	if journal.SettingsChanged {
		settings, err := settingsformat.ParseSettingsTOML(string(journal.SettingsContent))
		if err != nil {
			return fmt.Errorf("invalid settings content in transaction: %w", err)
		}
		if err := settingsformat.NormalizeSettings(&settings); err != nil {
			return fmt.Errorf("invalid settings content in transaction: %w", err)
		}
	}
	if journal.ProfileChanged {
		_, err := profilefiles.ProfilePath(paths.Profiles, journal.ProfileName)
		if err != nil {
			return fmt.Errorf("invalid profile in transaction: %w", err)
		}
		if _, err := settingsformat.ParseProfileTOML(string(journal.ProfileContent)); err != nil {
			return fmt.Errorf("invalid profile content in transaction: %w", err)
		}
	}
	if journal.CurrentProfileChanged {
		filename := strings.TrimSpace(string(journal.CurrentProfileContent))
		path, err := profilefiles.ProfilePath(paths.Profiles, filename)
		if err != nil {
			return fmt.Errorf("invalid current profile in transaction: %w", err)
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("current profile in transaction does not exist")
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

func Apply(paths platform.AppPaths, journal Journal, db domain.Database) error {
	return ApplyObserved(paths, journal, db, nil)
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
func ApplyContext(ctx context.Context, paths platform.AppPaths, journal Journal, db domain.Database) error {
	return ApplyObservedContext(ctx, paths, journal, db, nil)
}

// ApplyObserved allows tests to stop at durable mutation boundaries,
// leaving the journal behind as if the process had exited at that point.
func ApplyObserved(paths platform.AppPaths, journal Journal, db domain.Database, afterMutation func(string) error) error {
	return applyObserved(context.Background(), paths, journal, db, afterMutation)
}

// ApplyObservedContext is ApplyObserved with ctx honored as in ApplyContext.
func ApplyObservedContext(ctx context.Context, paths platform.AppPaths, journal Journal, db domain.Database, afterMutation func(string) error) error {
	return applyObserved(ctx, paths, journal, db, afterMutation)
}

func applyObserved(ctx context.Context, paths platform.AppPaths, journal Journal, db domain.Database, afterMutation func(string) error) error {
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
	if err := ValidateJournal(paths, journal); err != nil {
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
		path := filepath.Join(paths.Bin, link.Name)
		if err := platform.ValidateNoSymlinkParents(paths.Bin, path); err != nil {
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
		rollbackErr := Rollback(paths, journal)
		if rollbackErr != nil {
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
	if err := store.SaveDatabase(paths.Database, db); err != nil {
		return fail(err)
	}
	if err := checkpoint("database"); err != nil {
		return err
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
		path, _ := profilefiles.ProfilePath(paths.Profiles, journal.ProfileName)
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
		path := filepath.Join(paths.Bin, link.Name)
		if link.NewTarget == "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return fail(err)
			}
		} else if err := platform.AtomicSymlinkDeferredDirSync(link.NewTarget, path); err != nil {
			return fail(err)
		}
		markDir(paths.Bin)
		if err := checkpoint(fmt.Sprintf("link:%d", index)); err != nil {
			return err
		}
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

func Rollback(paths platform.AppPaths, journal Journal) error {
	return rollbackWithSync(paths, journal, platform.SyncDirectory)
}

func rollbackWithSync(paths platform.AppPaths, journal Journal, syncDir func(string) error) error {
	var first error
	recordErr := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	recordErr(rollbackJournalFiles(journal.Files, syncDir))
	recordErr(rollbackJournalLinks(paths, journal.Links, syncDir))
	recordErr(rollbackJournalMoves(journal.Moves, syncDir))
	recordErr(rollbackJournalMetadata(paths, journal, syncDir))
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
		path := filepath.Join(paths.Bin, link.Name)
		if link.OldTarget == "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				recordErr(err)
			} else {
				recordErr(syncDir(paths.Bin))
			}
			continue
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

func rollbackJournalMetadata(paths platform.AppPaths, journal Journal, syncDir func(string) error) error {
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
		path, pathErr := profilefiles.ProfilePath(paths.Profiles, journal.ProfileName)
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

func removeFileAndSync(path string, syncDir func(string) error) error {
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return syncDir(filepath.Dir(path))
}

func BuildLinkChanges(paths platform.AppPaths, oldDB, newDB domain.Database, oldSettings, newSettings domain.Settings) ([]Link, error) {
	oldLinks, err := PackageLinkMap(paths, oldDB, oldSettings)
	if err != nil {
		return nil, err
	}
	newLinks, err := PackageLinkMap(paths, newDB, newSettings)
	if err != nil {
		return nil, err
	}
	all := map[string]bool{}
	for name := range oldLinks {
		all[name] = true
	}
	for name := range newLinks {
		all[name] = true
	}
	// Include stale links created by older Snowman versions, which published
	// every installed package regardless of settings.enabled.
	entries, readDirErr := os.ReadDir(paths.Bin)
	if readDirErr != nil && !os.IsNotExist(readDirErr) {
		return nil, readDirErr
	}
	for _, entry := range entries {
		path := filepath.Join(paths.Bin, entry.Name())
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return nil, statErr
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, linkErr := os.Readlink(path)
		if linkErr != nil {
			return nil, linkErr
		}
		if filepath.IsAbs(target) && ManagedCommandTargetWithLegacy(paths, "", target) {
			all[entry.Name()] = true
		}
	}

	changes := make([]Link, 0, len(all))
	for name := range all {
		oldExpected := oldLinks[name]
		newTarget := newLinks[name]
		current, readErr := ReadLink(filepath.Join(paths.Bin, name))
		if readErr != nil {
			return nil, readErr
		}
		if current != "" && current != oldExpected {
			owned := filepath.IsAbs(current) && ManagedCommandTargetWithLegacy(paths, "", current)
			if !owned {
				if newTarget != "" {
					return nil, apperrors.New("binary_conflict", name)
				}
				continue
			}
		}
		if current != newTarget {
			changes = append(changes, Link{Name: name, OldTarget: current, NewTarget: newTarget})
		}
	}
	sortLinks(changes)
	return changes, nil
}

func sortLinks(links []Link) {
	for i := 1; i < len(links); i++ {
		for j := i; j > 0 && links[j].Name < links[j-1].Name; j-- {
			links[j], links[j-1] = links[j-1], links[j]
		}
	}
}

func PackageLinkMap(paths platform.AppPaths, db domain.Database, settings domain.Settings) (map[string]string, error) {
	result := map[string]string{}
	packages := store.PackagesForProfile(db, settings.ProfileName)
	for _, spec := range settings.Enabled {
		name, version, err := pkgversion.ParseStoredPackageVersion(spec)
		if err != nil {
			return nil, apperrors.New("invalid_config", "enabled entry must be name#version: "+spec)
		}
		pkg, installed := packages[pkgversion.NormalizePackageName(name)]
		if !installed || !pkgversion.Equal(pkg.Version, version) {
			continue
		}
		for _, entry := range pkg.Entrypoints {
			clean := filepath.ToSlash(entry)
			if !strings.HasPrefix(clean, "payload/bin/") {
				return nil, fmt.Errorf("invalid entrypoint in database: %s", entry)
			}
			binaryName := filepath.Base(clean)
			target := filepath.Join(paths.Store, pkg.Dir, filepath.FromSlash(clean))
			if settings.GenerationID != "" {
				target, err = profilefiles.LauncherPath(paths.Profiles, settings.ProfileName, settings.GenerationID, binaryName)
				if err != nil {
					return nil, err
				}
			}
			if previous, ok := result[binaryName]; ok && previous != target {
				return nil, apperrors.New("binary_conflict", binaryName)
			}
			result[binaryName] = target
		}
	}
	return result, nil
}

func managedCommandTarget(paths platform.AppPaths, command, target string) bool {
	if command != "" && (filepath.Base(command) != command || strings.ContainsAny(command, `/\\`) || command == "." || command == "..") {
		return false
	}
	if platform.PathWithin(paths.Store, target) {
		rel, err := filepath.Rel(paths.Store, target)
		if err != nil {
			return false
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 4 || !store.SafeStoreDirectoryName(parts[0]) || parts[1] != "payload" || parts[2] != "bin" || (command != "" && parts[len(parts)-1] != command) || !platform.SafeArchivePath(filepath.ToSlash(filepath.Join(parts[1:]...))) {
			return false
		}
		if info, statErr := os.Lstat(target); statErr == nil {
			return !info.IsDir()
		} else if !os.IsNotExist(statErr) {
			return false
		}
		return true
	}
	rel, err := filepath.Rel(paths.Profiles, target)
	if err != nil || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || rel == ".." {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 4 || parts[1] != "launchers" || (command != "" && parts[3] != command) {
		return false
	}
	returnTarget, pathErr := profilefiles.LauncherPath(paths.Profiles, parts[0]+".toml", parts[2], parts[3])
	return pathErr == nil && returnTarget == target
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

// GenerationPointerChange captures a change of the current-generation
// pointer file for profile to generation id.
func GenerationPointerChange(paths platform.AppPaths, profile, id string) (FileChange, error) {
	path, err := profilefiles.PointerPath(paths.Profiles, profile)
	if err != nil {
		return FileChange{}, err
	}
	if !profilefiles.ValidID(id) {
		return FileChange{}, apperrors.New("invalid_config", "invalid profile generation ID")
	}
	return CaptureFileChange(path, []byte(id+"\n"), 0o600, false)
}

// GenerationManifestChange captures creation of the manifest file for
// generation, which must not already exist.
func GenerationManifestChange(paths platform.AppPaths, generation domain.ProfileGeneration) (FileChange, error) {
	path, err := profilefiles.ManifestPath(paths.Profiles, generation.Profile, generation.ID)
	if err != nil {
		return FileChange{}, err
	}
	if _, err := os.Lstat(path); err == nil {
		return FileChange{}, apperrors.New("invalid_database", "profile generation ID already exists")
	} else if !os.IsNotExist(err) {
		return FileChange{}, apperrors.Wrap("io_error", "check profile generation path", err)
	}
	content, err := profilefiles.Encode(generation)
	if err != nil {
		return FileChange{}, err
	}
	return CaptureFileChange(path, content, 0o644, false)
}
