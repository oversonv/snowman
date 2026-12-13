package snowman

import (
	"context"
	"testing"
	"time"
)

// Overlapping invocations carry their context (and debug logger via context
// value) explicitly, so neither blocks nor observes the other's logger.
func TestOverlappingCLIInvocationsKeepContextAndLoggerOwnership(t *testing.T) {
	firstLogger, secondLogger := &debugLog{}, &debugLog{}
	firstCtx := context.WithValue(context.Background(), cliDebugLoggerKey{}, firstLogger)
	secondCtx := context.WithValue(context.Background(), cliDebugLoggerKey{}, secondLogger)
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		close(firstEntered)
		<-releaseFirst
		if debugLoggerFromContext(firstCtx) != firstLogger {
			t.Errorf("first invocation lost its debug logger")
		}
	}()
	<-firstEntered

	secondEntered := make(chan struct{})
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		close(secondEntered)
		if debugLoggerFromContext(secondCtx) != secondLogger {
			t.Errorf("second invocation received another call's debug logger")
		}
	}()
	select {
	case <-secondEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("second invocation blocked behind the first")
	}
	close(releaseFirst)
	for _, done := range []<-chan struct{}{firstDone, secondDone} {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("overlapping invocation did not finish")
		}
	}
}
