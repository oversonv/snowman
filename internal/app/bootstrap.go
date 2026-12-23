package app

import (
	"context"
	"os"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/debuglog"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	"github.com/oversonv/snowman/internal/transaction"
)

// BootstrapOptions controls Bootstrap. ReadOnly commands take a shared
// (LOCK_SH) paths lock — held for the whole command via the returned
// Unlock — and neither recover nor migrate pending transactions. The
// shared lock excludes committing writers (LOCK_EX) so the multi-file
// snapshot (store.json, profile TOML, generation pointer, artifact dirs)
// cannot be observed mid-commit (BUG-09). DryRun additionally rejects a
// pending transaction (the caller is read-only in that case).
// CommandRepair is computed by the caller from the selected command/profile
// so app does not learn CLI command vocabulary.
type BootstrapOptions struct {
	ReadOnly      bool
	DryRun        bool
	CommandRepair bool
}

// BootstrapResult is the loaded state dispatchers operate on. Unlock must
// be called by the caller when non-nil: exclusive for mutating commands,
// shared for read-only/dry-run commands (nil for read-only only when the
// lock file does not exist yet — no writer has ever locked this root —
// see Bootstrap).
type BootstrapResult struct {
	Paths                   platform.AppPaths
	DB                      domain.Database
	Settings                domain.Settings
	ProfileDeclarationError string
	Unlock                  func()
}

// Bootstrap runs the single bootstrap sequence formerly inlined in
// cli.runCLI, in the original order: acquire paths lock (exclusive for
// mutating commands, shared for read-only — BUG-09), recover pending
// transactions (mutating only), load database and settings,
// migrate legacy links / repair profile launchers for mutating env
// commands. On any failure after locking, the lock is released before
// returning. Error codes/messages match the previous cli wrapping:
// io_error for lock failure, transaction_failed for recovery failure,
// and the underlying errors for loads and migrations.
func Bootstrap(ctx context.Context, paths platform.AppPaths, opts BootstrapOptions) (BootstrapResult, error) {
	config.ResetLoadWarnings()
	result := BootstrapResult{Paths: paths}
	var unlock func()
	sharedHeld := false
	if opts.ReadOnly {
		// Read-only commands neither recover/migrate pending
		// transactions nor migrate a legacy root (that rename is a
		// mutation and stays writer-only, inside
		// AcquirePathsLockContext). They DO take a shared lock held for
		// the whole command (BUG-09): a committing writer holds
		// LOCK_EX from bootstrap through transaction.Apply, which
		// replaces store.json, profile TOML, generation pointer and
		// artifact dirs file-by-file — without LOCK_SH a reader could
		// observe DB-new + TOML-old (or vice versa) and fail spuriously.
		// Deadlock: Bootstrap is called once per process (cli.runCLI)
		// and no handler re-acquires the paths lock, so holding SH
		// cannot self-deadlock; SH holders coexist with each other.
		if opts.DryRun {
			if _, statErr := os.Lstat(paths.Transaction); statErr == nil {
				// Debug trace: the refusal below carries no journal state;
				// without this line a dry-run rejection is undebuggable
				// from debug.log alone (only started/finished would show).
				debuglog.Event(ctx, "bootstrap_pending_transaction", "dry_run", true)
				return result, apperrors.New("transaction_failed", "a pending transaction must be recovered before a dry-run; rerun without --dry-run")
			} else if !os.IsNotExist(statErr) {
				return result, apperrors.New("io_error", statErr.Error())
			}
		}
		// The shared lock is taken on the EXISTING lock file only:
		// read-only commands create no state (tested invariant), and
		// creating Root/set here could also trip the writer's
		// both-roots-exist guard during legacy-root migration.
		// Writers create the file before LOCK_EX and never remove it,
		// so a missing file means no writer has locked this root yet;
		// the post-load recheck below closes the startup race where a
		// writer creates it while we load.
		if paths.Lock != "" {
			u, acquired, err := platform.AcquireSharedLockIfExistsContext(ctx, paths.Lock)
			if err != nil {
				return result, apperrors.New("io_error", err.Error())
			}
			unlock, sharedHeld = u, acquired
		}
	} else {
		var err error
		unlock, err = platform.AcquirePathsLockContext(ctx, paths)
		if err != nil {
			return result, apperrors.New("io_error", err.Error())
		}
		if err := transaction.Recover(paths, config.JournalHooks()); err != nil {
			// Debug trace: the AppError below flattens err via err.Error(),
			// losing the recovery cause chain; log the pre-flatten error
			// (sanitized by the sink) so a "startup transaction recovery
			// failed" report is debuggable from debug.log.
			debuglog.Event(ctx, "bootstrap_recovery_failed", "err", err)
			unlock()
			return result, apperrors.New("transaction_failed", err.Error())
		}
	}
	// From here on, any failure must release the lock (if held) before
	// returning, mirroring the defer in the former cli sequence.
	releaseOnFailure := func(err error) (BootstrapResult, error) {
		if unlock != nil {
			unlock()
		}
		return BootstrapResult{Paths: paths}, err
	}
	loadSnapshot := func() error {
		db, err := store.LoadDatabaseWithOptions(paths.Database, opts.ReadOnly)
		if err != nil {
			return err
		}
		result.DB = db
		settings, err := config.LoadSettingsWithOptions(paths, opts.ReadOnly)
		if err != nil {
			return err
		}
		result.Settings = settings
		result.ProfileDeclarationError = settings.ProfileDeclarationError
		return nil
	}
	if err := loadSnapshot(); err != nil {
		return releaseOnFailure(err)
	}
	if opts.ReadOnly && !sharedHeld && paths.Lock != "" {
		// A writer may have created the lock file (its first action,
		// before LOCK_EX and long before any commit write) while the
		// unlocked load above ran. If so, take LOCK_SH now — waiting
		// out any in-progress commit — and reload so the returned
		// snapshot is coherent. The in-memory snapshot from the first
		// load is discarded, never exposed.
		u, acquired, err := platform.AcquireSharedLockIfExistsContext(ctx, paths.Lock)
		if err != nil {
			return releaseOnFailure(apperrors.New("io_error", err.Error()))
		}
		if acquired {
			unlock, sharedHeld = u, true
			if err := loadSnapshot(); err != nil {
				return releaseOnFailure(err)
			}
		}
	}
	db, settings := result.DB, result.Settings
	if paths.SystemRoot && !opts.ReadOnly {
		if err := MigrateLegacyCommandLinks(paths, db, settings); err != nil {
			return releaseOnFailure(err)
		}
	}
	if opts.CommandRepair {
		// No strict EnsureProfileClosure here: callers' app handlers for
		// mutating env commands run strict closure verification under the
		// same lock. Launcher/link repair runs on the loaded snapshot.
		if err := EnsureProfileLaunchers(paths, db, settings); err != nil {
			return releaseOnFailure(err)
		}
		if err := MigrateLegacyCommandLinks(paths, db, settings); err != nil {
			return releaseOnFailure(err)
		}
	}
	result.Unlock = unlock
	return result, nil
}
