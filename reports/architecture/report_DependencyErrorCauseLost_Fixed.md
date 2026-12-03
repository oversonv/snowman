# DependencyErrorCauseLost

- **Area:** Error architecture
- **Severity:** Medium
- **Status:** Fixed
- **Finding type:** R8

## Location

`operations.go:162-164`

## Problem

The resolver flattens the nested dependency error into a detail string instead of wrapping it. The returned applicationError has no cause, so errors.Is/errors.As and debug error-chain logging cannot inspect the repository, network, or package failure that prevented resolution.

## Impact

Dependency failures lose their typed root cause at the resolution boundary, limiting diagnosis and any caller behavior that depends on error classification.

## Evidence

```go
		if dependencyErr := resolveDependencyGroup(paths, settings, db, plan, dependency, repo, allowDowngrade); dependencyErr != nil {
			delete(plan.Resolving, key)
			return appError("dependency_not_found", name+" requires "+dependency+": "+dependencyErr.Error())
```

## Suggested direction

Wrap the underlying dependency error while adding package and dependency context, preserving its type for errors.Is/errors.As and debug-chain reporting.

## Fix

Dependency resolution now uses `wrapAppError` to retain `dependency_not_found` as the public classification while preserving the underlying typed repository/dependency error for `errors.Is` and `errors.As`. Regression coverage checks both the context and underlying `version_not_found` cause.
