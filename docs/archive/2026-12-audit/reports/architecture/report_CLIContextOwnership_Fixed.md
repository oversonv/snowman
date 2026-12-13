# CLIContextOwnership

- **Area:** Concurrency ownership
- **Severity:** Medium
- **Status:** Fixed
- **Finding type:** R9

## Location

`cli.go:606-608`

## Problem

Each RunCLI invocation publishes its signal context into the same package-level slot and later restores a captured previous value. The mutex prevents data races on the slot but does not bind a context to an invocation; overlapping calls can observe or restore another call’s context, misrouting cancellation and the debug logger stored in that context.

## Impact

Concurrent callers of the exported RunCLI API can cancel or log against the wrong invocation, and completion order can leave a stale context installed.

## Evidence

```go
cliContextState.Lock()
previous := cliContextState.ctx
cliContextState.ctx = ctx
```

## Suggested direction

Pass each RunCLI invocation context through the operations that need cancellation and logging, so overlapping calls cannot replace or restore one another’s context.

## Fix

`RunCLI` now enters an invocation ownership guard that serializes overlapping exported calls for the duration of command execution. The active context and debug logger therefore cannot be replaced or restored by another `RunCLI` call while downstream operations use the existing context-aware helpers. A deterministic overlap test verifies each call sees its own context and logger. `go test -race ./...` is unsupported by the installed Android/arm64 Go toolchain; the overlap test passed 100 consecutive runs.
