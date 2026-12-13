# NullDatabaseMigration

- **Area:** Database migration validation
- **Severity:** Medium
- **Status:** Fixed
- **Finding type:** R8

## Location

`database.go:101`

## Problem

The legacy fallback does not reject a nil map. Go JSON decoding of the valid top-level literal `null` into a map succeeds with a nil map, after which this code creates an empty database and later saves it over the existing file. A malformed database can therefore be silently converted to an empty package index instead of reported as invalid.

## Impact

Existing Store artifacts become unindexed and the user loses the installed-package/profile metadata needed to manage them; the next startup cannot distinguish this corruption from an empty legacy database.

## Evidence

```go
	db = emptyDatabase()
```

## Fix

`loadDatabase` now rejects top-level JSON `null` as `invalid_database` before the legacy migration path can construct or persist an empty database. A regression test confirms the original file bytes remain unchanged.

## Suggested direction

Validate that legacy JSON has the expected non-null object shape before constructing or saving a migrated database.
