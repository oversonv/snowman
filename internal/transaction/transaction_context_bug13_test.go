package transaction

import (
	"context"
	"errors"
	"testing"
)

// BUG-13 sub-claim B: cancelling during Apply (before the committed
// journal is durable) must stop at a phase boundary, roll back via the
// existing journal machinery, and return an error for which
// errors.Is(err, context.Canceled) holds. Pre-fix Apply had no ctx at
// all, so this file does not compile against the old API.
func TestApplyContextCancelBeforeCommitRollsBackBUG13(t *testing.T) {
	for _, checkpoint := range []string{"prepared_journal", "move:0", "database", "file:0"} {
		t.Run(checkpoint, func(t *testing.T) {
			paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink := newTransactionCrashFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			err := ApplyObservedContext(ctx, paths, journal, newDB, func(name string) error {
				if name == checkpoint {
					cancel()
				}
				return nil
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel at %q: err=%v, want context.Canceled", checkpoint, err)
			}
			// Rolled back to pre-transaction state, journal consumed.
			assertCrashState(t, paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink, false)
		})
	}
}

// BUG-13 sub-claim B (entry): a context cancelled before Apply starts
// must abort before any mutation (and clean the unprepared stage).
func TestApplyContextPreCancelledBUG13(t *testing.T) {
	paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink := newTransactionCrashFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := ApplyContext(ctx, paths, journal, newDB)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled Apply: err=%v, want context.Canceled", err)
	}
	assertCrashState(t, paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink, false)
}

// BUG-13 sub-claim C: cancellation arriving only AFTER the committed
// journal is durable (the point of no return) must not turn a successful
// commit into a reported failure. The mutations are already committed;
// Apply finishes cleanup and returns nil.
func TestApplyContextCancelAfterCommitSucceedsBUG13(t *testing.T) {
	for _, checkpoint := range []string{"committed_journal", "stage_cleanup"} {
		t.Run(checkpoint, func(t *testing.T) {
			paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink := newTransactionCrashFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			err := ApplyObservedContext(ctx, paths, journal, newDB, func(name string) error {
				if name == checkpoint {
					cancel()
				}
				return nil
			})
			if err != nil {
				t.Fatalf("cancel at %q (post-commit): err=%v, want nil (commit already durable)", checkpoint, err)
			}
			assertCrashState(t, paths, journal, oldDB, newDB, oldSettings, newSettings, oldProfile, newProfile, oldCurrent, newCurrent, oldLock, newLock, oldLink, newLink, true)
		})
	}
}
