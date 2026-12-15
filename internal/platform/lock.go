package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// lockRetryInterval is how often a contended context-aware lock acquisition
// retries a non-blocking flock. Short enough to notice cancellation and a
// released holder promptly, long enough to avoid a busy-spin.
const lockRetryInterval = 50 * time.Millisecond

// AcquireLock acquires an exclusive advisory flock on path and returns an unlock function.
// It blocks until the lock is acquired; prefer AcquireLockContext where a
// cancellable context (e.g. the CLI signal context) is available.
func AcquireLock(path string) (func(), error) {
	return AcquireLockContext(context.Background(), path)
}

// AcquireLockContext acquires an exclusive advisory flock on path, polling
// with LOCK_EX|LOCK_NB until the lock is held or ctx is done, in which case
// it returns an error wrapping ctx.Err(). A plain blocking LOCK_EX cannot be
// interrupted by context cancellation, so the CLI's Ctrl-C (signal context)
// would otherwise have no effect while waiting for another process.
func AcquireLockContext(ctx context.Context, path string) (func(), error) {
	return acquireLockContext(ctx, path, syscall.LOCK_EX)
}

// AcquireSharedLockContext acquires a shared advisory flock on path,
// polling with LOCK_SH|LOCK_NB until held or ctx is done. Shared holders
// coexist with each other but exclude exclusive holders (BUG-09: read-only
// bootstrap loads its multi-file snapshot under LOCK_SH so a committing
// writer — LOCK_EX — cannot interleave a torn state).
func AcquireSharedLockContext(ctx context.Context, path string) (func(), error) {
	return acquireLockContext(ctx, path, syscall.LOCK_SH)
}

// AcquireSharedLock is AcquireSharedLockContext with a background context.
func AcquireSharedLock(path string) (func(), error) {
	return AcquireSharedLockContext(context.Background(), path)
}

// AcquireSharedLockIfExistsContext is AcquireSharedLockContext without
// creating anything: it opens path read-only (no O_CREATE, no parent-dir
// creation) and returns acquired=false when the lock file does not exist.
// Read-only commands must create no state (a tested invariant), so they
// synchronize only once a writer has created the lock file — writers
// create it (O_CREATE) before taking LOCK_EX and never remove it, so any
// root with a commit in progress or completed has the file.
func AcquireSharedLockIfExistsContext(ctx context.Context, path string) (unlock func(), acquired bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	f, openErr := os.OpenFile(path, os.O_RDONLY, 0)
	if openErr != nil {
		if os.IsNotExist(openErr) {
			return nil, false, nil
		}
		return nil, false, openErr
	}
	unlock, err = flockContext(ctx, f, path, syscall.LOCK_SH)
	if err != nil {
		return nil, false, err
	}
	return unlock, true, nil
}

func acquireLockContext(ctx context.Context, path string, how int) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("lock path is not a regular file: %s", path)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return flockContext(ctx, f, path, how)
}

func flockContext(ctx context.Context, f *os.File, path string, how int) (func(), error) {
	for {
		err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			_ = f.Close()
			return nil, fmt.Errorf("waiting for lock %s: %w", path, ctxErr)
		}
		timer := time.NewTimer(lockRetryInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = f.Close()
			return nil, fmt.Errorf("waiting for lock %s: %w", path, ctx.Err())
		case <-timer.C:
		}
	}
}
