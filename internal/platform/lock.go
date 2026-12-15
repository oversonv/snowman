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
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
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
