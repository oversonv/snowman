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
- [x] Phase 4 — split root monoliths inside the same package (verbatim
      moves only):
      - [x] `output.go` → `progress.go` + `usage.go`
      - [x] `operations.go` → `plan.go`, `install.go`, `remove.go`, `update.go`
      - [x] `settings.go` → `profile_config.go`, `channels.go`,
            `legacy_settings.go`
      - [x] `cli.go` — `dispatchEnvCommand` (`cli_env.go`),
            `dispatchChannelCommand`/`dispatchProfileCommand`/
            `dispatchGroupCommand` (`cli_dispatch.go`) and
            `validateCommandSyntax` (`cli_validate.go`) extracted;
            `runCLI` is now parse/canonicalize + setup + two dispatches
- [x] Phase 5 — global CLI context removed: `context.Context` is threaded
      explicitly (`RunCLI` → `runCLI` → dispatchers → operations via
      `ExecutionOptions.Ctx`; `reportError(ctx, err)` carries the debug
      logger). `cliContextState`, `cliInvocationMu` and the invocation
      serializer are deleted; overlapping invocations now run concurrently
      with isolated contexts/loggers (see `cli_context_test.go`)
- [x] Phase 6 — extract packages bottom-up, one per step with its tests:
      `internal/profilefiles` (generation format leaf) + `internal/store`,
      then `internal/transaction` (+ `internal/settingsformat` leaf),
      `internal/config`, `internal/app`, finally `internal/cli`. The root
      package is now only the `RunCLI` facade (`snowman.go`); `cmd/` is
      unchanged. The store↔config cycle was broken by extracting the
      generation-manifest format into `internal/profilefiles` first.
- [x] Phase 7 — legacy formats isolated behind dedicated files:
      `internal/store/legacy.go` (flat pre-schema DB, `name==version` key
      migration), `internal/app/legacy.go` (legacy command-link migration),
      `internal/transaction/legacy.go` (legacy-root command targets),
      `internal/config/legacy.go` (legacy settings migration,
      bare-array `channels.json`). Removal only at a major version.
- [x] Phase 8 — `ARCHITECTURE.md` synced with the extracted layout;
      root `aliases.go` gone (facade aliases only, plus cli-internal
      aliases in `internal/cli/aliases.go`); smoke-tested on a copy-equivalent
      empty HOME and read-only commands against the real user HOME.

## Open issues

### CLI short aliases are inconsistent across command groups

Top-level short aliases exist only for `env` actions (`i`, `r`, `u`, `l`,
`s`, `show/info`, `f`, `uf`, `lf`, …; see `cliAliasDefinitions` in
`cli_contract.go`). The `profiles`, `channel`, `store` and `system` groups
have no short aliases at all, which makes the CLI surface feel arbitrary:
some workflows get one-letter shortcuts, others must always be spelled out.

Decision (2026-12-13): **option 3 — keep env-only aliases as a deliberate,
documented exception.** Rationale: removing them breaks existing scripts
and muscle memory for zero functional gain; adding single-letter aliases
for `profiles`/`channel`/`store`/`system` spends a scarce namespace and
invites collisions (`s` is already taken by `search`). The inconsistency is
accepted by design: high-frequency `env` actions get shortcuts, everything
else is spelled out. Revisit only if a future UX pass redesigns the whole
command surface as a breaking CLI change.

For reference, the rejected options were:

1. **Remove short aliases entirely.** Simplest, most consistent surface;
   costs a breaking change for anyone scripting `snowman i …` etc.
2. **Add aliases for every group.** Consistent the other way, but grows
   the surface and invites collisions (single letters are a scarce resource).
3. **Keep env-only aliases as a deliberate, documented exception.**
   Zero breakage, but the inconsistency is then permanent by design.

Whichever option wins, usage text and shell completions are generated from
`cli_contract.go`, and `cli_architecture_test.go` asserts catalog/help/
completion consistency — update both in the same commit.
