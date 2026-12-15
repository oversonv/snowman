package app

import (
	"context"
	"os"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	"github.com/oversonv/snowman/internal/transaction"
)

// BootstrapOptions controls Bootstrap. ReadOnly commands neither lock nor
// recover/migrate pending transactions. DryRun additionally rejects a
// pending transaction (the caller is read-only in that case). CommandRepair
// is computed by the caller from the selected command/profile so app does
// not learn CLI command vocabulary.
type BootstrapOptions struct {
	ReadOnly      bool
	DryRun        bool
	CommandRepair bool
}

// BootstrapResult is the loaded state dispatchers operate on. Unlock must
// be called by the caller when non-nil (read-only bootstraps return nil).
type BootstrapResult struct {
	Paths    platform.AppPaths
	DB       domain.Database
	Settings domain.Settings
	Unlock   func()
}

// Bootstrap runs the single bootstrap sequence formerly inlined in
// cli.runCLI, in the original order: acquire paths lock (skipped for
// read-only), recover pending transactions, load database and settings,
// migrate legacy links / repair profile launchers for mutating env
// commands. On any failure after locking, the lock is released before
// returning. Error codes/messages match the previous cli wrapping:
// io_error for lock failure, transaction_failed for recovery failure,
// and the underlying errors for loads and migrations.
func Bootstrap(ctx context.Context, paths platform.AppPaths, opts BootstrapOptions) (BootstrapResult, error) {
	result := BootstrapResult{Paths: paths}
	var unlock func()
	if opts.ReadOnly {
		// Read-only commands neither create locks nor recover/migrate
		// pending transactions. Their readers are non-mutating.
		if opts.DryRun {
			if _, statErr := os.Lstat(paths.Transaction); statErr == nil {
				return result, apperrors.New("transaction_failed", "a pending transaction must be recovered before a dry-run; rerun without --dry-run")
			} else if !os.IsNotExist(statErr) {
				return result, apperrors.New("io_error", statErr.Error())
			}
		}
	} else {
		var err error
		unlock, err = platform.AcquirePathsLockContext(ctx, paths)
		if err != nil {
			return result, apperrors.New("io_error", err.Error())
		}
		if err := transaction.Recover(paths, config.JournalHooks()); err != nil {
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
	db, err := store.LoadDatabaseWithOptions(paths.Database, opts.ReadOnly)
	if err != nil {
		return releaseOnFailure(err)
	}
	result.DB = db
	settings, err := config.LoadSettingsWithOptions(paths, opts.ReadOnly)
	if err != nil {
		return releaseOnFailure(err)
	}
	result.Settings = settings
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
