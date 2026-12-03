# RollbackCauseLost

- **Area:** Error architecture
- **Severity:** Medium
- **Status:** Fixed
- **Finding type:** R8

## Location

`transaction.go:522`

## Problem

When both the transaction mutation and rollback fail, the initiating cause is formatted with %v rather than retained in the error chain. The resulting error unwraps only rollbackErr, so errors.Is/errors.As and debug chain inspection cannot classify the original mutation failure.

## Impact

The most important diagnostic case—an operation that failed and then could not be rolled back—loses structured information about what first triggered rollback.

## Evidence

```go
			return fmt.Errorf("%v; rollback failed: %w", cause, rollbackErr)
```

## Suggested direction

Retain both the initiating mutation failure and rollback failure in the returned error chain, for example with a multi-error wrapper.

## Fix

Transaction failure assembly now wraps both the initiating cause and rollback failure with `%w`, so callers can inspect both with `errors.Is` and `errors.As`. The regression test verifies the missing-source and rollback `os.ErrExist` causes remain discoverable.
