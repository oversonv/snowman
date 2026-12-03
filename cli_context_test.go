package snowman

import (
	"context"
	"testing"
)

func TestCharacterizeCLIContextSlotIsSharedAcrossInvocations(t *testing.T) {
	previous := currentCLIContext()
	first, cancelFirst := context.WithCancel(context.Background())
	second, cancelSecond := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancelFirst()
		cancelSecond()
		setCurrentCLIContext(previous)
	})

	setCurrentCLIContext(first)
	if currentCLIContext() != first {
		t.Fatal("first invocation context was not published")
	}
	setCurrentCLIContext(second)
	if currentCLIContext() != second {
		t.Fatal("second invocation did not replace the shared context slot")
	}
	// This models the first invocation restoring its captured prior value while
	// the second invocation is still active.
	setCurrentCLIContext(first)
	if currentCLIContext() != first {
		t.Fatal("current behavior no longer exposes the shared-slot restore")
	}
}
