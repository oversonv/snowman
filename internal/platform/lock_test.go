package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLockUncontendedAcquireImmediate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	start := time.Now()
	unlock, err := AcquireLockContext(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("uncontended acquire took %v, want near-immediate", elapsed)
	}

	// Compat wrapper still works when uncontended.
	other := filepath.Join(t.TempDir(), "y.lock")
	u2, err := AcquireLock(other)
	if err != nil {
		t.Fatal(err)
	}
	u2()
}

func TestLockContextCancelWhileContended(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	holder, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer holder()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err = AcquireLockContext(ctx, path)
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("contender err = %v, want context.Canceled", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("contender returned after %v despite cancellation at ~100ms", elapsed)
	}
}

func TestLockContextTimeoutWhileContended(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	holder, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer holder()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = AcquireLockContext(ctx, path)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contender err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("contender returned after %v despite 200ms timeout", elapsed)
	}
}

func TestLockContenderAcquiresAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	holder, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		unlock func()
		err    error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		u, err := AcquireLockContext(ctx, path)
		done <- result{u, err}
	}()
	time.Sleep(200 * time.Millisecond)
	holder()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("contender after release: %v", r.err)
		}
		r.unlock()
	case <-time.After(3 * time.Second):
		t.Fatal("contender did not acquire after holder released")
	}
}

func TestSharedLockCoexistsWithSharedAndBlocksExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	first, err := AcquireSharedLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	second, err := AcquireSharedLockContext(context.Background(), path)
	if err != nil {
		t.Fatalf("second shared lock must coexist: %v", err)
	}
	defer second()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := AcquireLockContext(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("exclusive contender under shared holders err = %v, want DeadlineExceeded", err)
	}
}

func TestSharedLockIfExistsMissingCreatesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "set", "x.lock")
	unlock, acquired, err := AcquireSharedLockIfExistsContext(context.Background(), path)
	if err != nil || acquired || unlock != nil {
		t.Fatalf("missing lock: acquired=%v unlockNil=%v err=%v, want false/true/nil", acquired, unlock == nil, err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("IfExists created the lock file (stat err=%v)", statErr)
	}
	// Once a writer has created the file, IfExists acquires shared.
	holder, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	holder()
	u, acquired, err := AcquireSharedLockIfExistsContext(context.Background(), path)
	if err != nil || !acquired {
		t.Fatalf("existing lock: acquired=%v err=%v, want true/nil", acquired, err)
	}
	u()
}

func TestSharedLockBlocksWhileExclusiveHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	holder, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer holder()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := AcquireSharedLockContext(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shared contender under exclusive holder err = %v, want DeadlineExceeded", err)
	}

	// After release a shared lock is acquired promptly.
	holder()
	u, err := AcquireSharedLockContext(context.Background(), path)
	if err != nil {
		t.Fatalf("shared lock after exclusive release: %v", err)
	}
	u()
}

func TestLockPathsContextCancelWhileContended(t *testing.T) {
	paths := AppPaths{Lock: filepath.Join(t.TempDir(), "set", "snowman.lock")}
	holder, err := AcquirePathsLock(paths)
	if err != nil {
		t.Fatal(err)
	}
	defer holder()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := AcquirePathsLockContext(ctx, paths); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("paths contender err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("paths contender returned after %v despite 150ms timeout", elapsed)
	}
}
