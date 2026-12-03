# RepositoryFailureMisclassified

- **Area:** Error architecture
- **Severity:** Medium
- **Status:** Fixed
- **Finding type:** R8

## Location

`repository.go:342-345`

## Problem

When every configured repository index fails to load, this selector discards all errors and later returns dependency_not_found. Callers therefore cannot distinguish a missing package from repositories that were all unavailable or invalid. The sibling findRepositoryVersionCached path explicitly tracks whether any valid index was seen and returns the repository error when none were valid.

## Impact

Repository failures are reported as dependency resolution failures, obscuring the actionable cause and making automated callers handle the wrong error category.

## Evidence

```go
		index, err := loadRepositoryIndexCached(ch, cache)
		if err != nil {
			continue
```

## Suggested direction

Track whether any repository index loaded successfully; if none did, return an actionable repository error, and report dependency_not_found only after a valid index confirms absence.

## Fix

Repository version selection now tracks whether any index loaded successfully. If every index fails, it returns the preserved repository error; `dependency_not_found` remains reserved for successful index lookups with no matching package. Tests cover both cases.
