# Refactoring plan

Goal: gradually turn the flat root package into layered `internal/` packages
without changing behavior, on-disk formats, or the public CLI contract.
Rules: one logical move per commit, behavior changes never mixed with code
moves, and after every step `gofmt` clean + `go vet ./...` +
`go test ./...` + builds for linux/amd64, linux/arm64, android/arm64 pass.
Moving a package never changes `store.json`, `channels.json`, profile TOML,
generation manifests, or launcher/symlink layouts. Git history is not
rewritten. Baseline tag: `pre-refactor-1.0.3`.

## Status

- [x] Phase 0 — safety baseline: full suite/vet/gofmt verified, pre-refactor tag
- [x] Phase 1 — hygiene: `.gitignore` covers build artifacts; removed 30 dead
      wrapper functions and the dead `LegacyChannels` field; fixed stale
      version defaults (`install.sh`, README link) and one gofmt defect
- [x] Phase 2 — documentation truth: `docs/ARCHITECTURE.md` corrected;
      December audit contour archived to `docs/archive/2026-12-audit/`;
      beta release-note names aligned with the `release.yml` template
- [x] Phase 3 (partial) — all root type aliases centralized in `aliases.go`;
      `internal/platform` no longer depends on `internal/version`
      (dpkg version validation moved to the caller)
- [ ] Phase 3 (rest) — deferred: migrating all callers off root wrappers is
      intentionally skipped; wrappers disappear during Phase 6 extraction
      instead of churning every call site twice
- [ ] Phase 4 — split root monoliths inside the same package (verbatim
      moves only): `output.go` (progress/render/usage), `operations.go`
      (resolve/download/commit/install/remove/update/freeze), `settings.go`
      (channels/profiles/legacy), `cli.go` (break `runCLI` into per-group
      dispatchers)
- [ ] Phase 5 — remove global CLI context (`cliContextState` +
      `cliInvocationMu`), pass `context.Context` explicitly via
      `ExecutionOptions` and parameters
- [ ] Phase 6 — extract packages bottom-up, one per step with its tests:
      `internal/store`, `internal/config`, `internal/transaction`,
      `internal/app`, `internal/cli` (last)
- [ ] Phase 7 — isolate legacy formats (`settings.toml.migrated*`, legacy DB
      keys, legacy command links, bare-array `channels.json`) behind
      dedicated files with fixture tests; removal only at a major version
- [ ] Phase 8 — final: update `ARCHITECTURE.md`, drop `aliases.go` when
      obsolete, smoke-test against a copy of a real user `HOME`

## Open issues

### CLI short aliases are inconsistent across command groups

Top-level short aliases exist only for `env` actions (`i`, `r`, `u`, `l`,
`s`, `show/info`, `f`, `uf`, `lf`, …; see `cliAliasDefinitions` in
`cli_contract.go`). The `profiles`, `channel`, `store` and `system` groups
have no short aliases at all, which makes the CLI surface feel arbitrary:
some workflows get one-letter shortcuts, others must always be spelled out.

Decision needed before Phase 6 (`internal/cli` extraction), because the
alias table lives in `cli_contract.go`:

1. **Remove short aliases entirely.** Simplest, most consistent surface;
   costs a breaking change for anyone scripting `snowman i …` etc.
2. **Add aliases for every group.** Consistent the other way, but grows
   the surface and invites collisions (single letters are a scarce resource).
3. **Keep env-only aliases as a deliberate, documented exception.**
   Zero breakage, but the inconsistency is then permanent by design.

Whichever option wins, usage text and shell completions are generated from
`cli_contract.go`, and `cli_architecture_test.go` asserts catalog/help/
completion consistency — update both in the same commit.
