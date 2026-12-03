package snowman

import (
	"context"
	"testing"
	"time"
)

func TestOverlappingCLIInvocationsKeepContextAndLoggerOwnership(t *testing.T) {
	firstLogger, secondLogger := &debugLog{}, &debugLog{}
	firstCtx := context.WithValue(context.Background(), cliDebugLoggerKey{}, firstLogger)
	secondCtx := context.WithValue(context.Background(), cliDebugLoggerKey{}, secondLogger)
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	firstDone := make(chan struct{})
	go func() {
		runCLIInvocation(firstCtx, func() int {
			close(firstEntered)
			<-releaseFirst
			if currentCLIContext() != firstCtx || currentCLIDebugLogger() != firstLogger {
				t.Errorf("first invocation lost its context or debug logger")
			}
			return 0
		})
		close(firstDone)
	}()
	<-firstEntered

	secondStarted := make(chan struct{})
	secondEntered := make(chan struct{})
	secondDone := make(chan struct{})
	go func() {
		close(secondStarted)
		runCLIInvocation(secondCtx, func() int {
			close(secondEntered)
			if currentCLIContext() != secondCtx || currentCLIDebugLogger() != secondLogger {
				t.Errorf("second invocation received another call's context or logger")
			}
			return 0
		})
		close(secondDone)
	}()
	<-secondStarted
	if currentCLIContext() != firstCtx || currentCLIDebugLogger() != firstLogger {
		t.Fatal("overlapping invocation replaced the active context or logger")
	}
	select {
	case <-secondEntered:
		t.Fatal("second invocation entered before the first released ownership")
	default:
	}
	close(releaseFirst)
	for _, done := range []<-chan struct{}{firstDone, secondDone} {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("serialized CLI invocation did not finish")
		}
	}
}
