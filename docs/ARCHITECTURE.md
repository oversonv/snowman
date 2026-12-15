# Snowman source architecture

## Current source boundaries

The executable entry point is `cmd/snowman/main.go`. It delegates to the root facade package (`package snowman`, only `snowman.go`: `RunCLI` plus `ExecutionOptions`/`DownloadProgressItem` aliases), which delegates to `internal/cli`. All application implementation lives in `internal/` packages.

Source files are grouped by responsibility (non-test files at this revision; test files live alongside the package they test, in the same directory):

| Area | Files / Packages | Responsibility |
|---|---|---|
| CLI and output | `internal/cli/cli.go`, `internal/cli/cli_env.go`, `internal/cli/cli_dispatch.go`, `internal/cli/cli_validate.go`, `internal/cli/cli_contract.go`, `internal/cli/output.go`, `internal/cli/progress.go`, `internal/cli/usage.go`, `internal/cli/debug.go`, `internal/cli/errors.go`, `internal/cli/aliases.go`, `internal/cli/inspect.go`, `internal/cli/metadata.go`, `internal/cli/term_size_linux.go`, `internal/cli/term_size_bsd.go`, `internal/cli/term_size_other.go` | Argument validation (`cli_validate.go`, before any IO), command catalog (`cli_contract.go` is the single source of truth for syntax, flags, help and completion), command dispatch (`cli_env.go`/`cli_dispatch.go`), user-facing output, live progress rendering (`progress.go`), usage rendering (`usage.go`), debug logging, typed errors, terminal-size queries, shell-completion rendering (`inspect.go`), embedded version metadata (`metadata.go`), centralized type aliases (`aliases.go`) |
| Application operations | `internal/app/plan.go`, `internal/app/install.go`, `internal/app/remove.go`, `internal/app/update.go`, `internal/app/bootstrap.go`, `internal/app/profiles.go`, `internal/app/queries.go`, `internal/app/repository.go`, `internal/app/repository_loader.go`, `internal/app/launchers.go`, `internal/app/maintenance.go`, `internal/app/inspect.go`, `internal/app/legacy.go` | Install/remove/update/freeze workflows and dependency resolution: plan/resolve/download/commit core (`plan.go`), env entrypoints (`install.go`, `remove.go`), profile reconciliation and environment updates (`update.go`), startup bootstrap sequence lock/recover/load/ensure (`bootstrap.go`, called from `cli.go`), profile lifecycle orchestration install/use/prune/rollback/remove (`profiles.go`), read-only queries over loaded snapshots (`queries.go`), repository download and the consumer-side `RepositoryLoader` seam (`repository.go`, `repository_loader.go`), command launchers (`launchers.go`), doctor/store-GC maintenance (`maintenance.go`), package inspection and `shellenv` rendering (`inspect.go`), legacy command-link migration (`legacy.go`) |
| Configuration & profiles | `internal/config/settings.go`, `internal/config/profile_config.go`, `internal/config/channels.go`, `internal/config/legacy.go`, `internal/config/profiles.go`, `internal/config/journal.go`, `internal/profilefiles/generation.go`, `internal/profilefiles/generation_create.go`, `internal/settingsformat/settingsformat.go` | `channels.json` (`config/channels.go`), profile TOML files and filenames (`config/profile_config.go`), generation manifests (`internal/profilefiles`), package specifications (`internal/version`), settings loading/validation (TOML codecs in `internal/settingsformat`), legacy `settings.toml` codec (`ParseSettingsTOML` in `internal/settingsformat/settingsformat.go`) and migration flow (`internal/config/settings.go`: `readLegacySettings`, `channelsWithLegacyMerge`, `mergeLegacyIntoProfileFile`, `EnsureConfiguration`, which migrates and archives to `settings.toml.migrated`); `internal/config/legacy.go` holds only the helpers `SaveSettings`, `DeriveChannelName`, `storedSpecName`, `mergeProfileEnabled`, `parseChannelsJSON`, profile listing/default/generation selection (`config/profiles.go`), and format-aware journal builders plus journal format/link hooks supplied to `internal/transaction` (`config/journal.go`) |
| Repository client | `internal/repository/apt/apt.go`, `internal/repository/apt/repository.go`, `internal/repository/apt/fetcher.go`, `internal/app/repository.go`, `internal/app/repository_loader.go` | HTTP retrieval, DNS fallback, APT Release and Packages metadata, signature verification, repository selection; `app/repository_loader.go` defines the consumer-side `RepositoryLoader` interface with a production adapter delegating to `internal/repository/apt` |
| Debian archive | `internal/archive/deb/deb.go`, `internal/archive/deb/control.go`, `internal/archive/deb/ar.go`, `internal/archive/deb/arch.go`, `internal/archive/deb/decompress.go`, `internal/archive/deb/dependencies.go`, `internal/archive/deb/payload.go` | ar/TAR parsing, payload conversion, decompression and dependency parsing. Debian/PEP 440 version ordering lives in `internal/version`, not in this package |
| SPKG archive | `internal/archive/spkg/spkg.go` + `internal/repository/apt/snowpkg.go` | Streaming SPKG/2 (zstd tar) to internal-zip conversion via the external `zstd` binary, and the signed snowpkg `index.json` loader (fresh fetch, no disk cache) |
| Store and metadata | `internal/store/database.go`, `internal/store/package.go`, `internal/store/legacy.go`, `internal/app/launchers.go`, `internal/cli/metadata.go`, `internal/platform/paths.go`, `internal/platform/atomic.go`, `internal/platform/lock.go`, `internal/platform/dpkg.go`, `internal/platform/jsonutil.go`, `internal/platform/archive.go`, `internal/platform/runtime.go`, `internal/domain/models.go`, `internal/domain/channel.go` | Package extraction, verification, installed database, command links, host dpkg status and filesystem paths; embedded version metadata (`snowman.json`, in `internal/cli/metadata.go` via `go:embed`) lives in `internal/cli` |
| Transactions and maintenance | `internal/transaction/transaction.go`, `internal/config/journal.go`, `internal/platform/atomic.go`, `internal/app/maintenance.go`, `internal/app/inspect.go`, `internal/cli/selfupdate.go` | Generic journaling, commit/rollback and recovery in `transaction` (format-specific validation is supplied by callers through `transaction.Hooks`, built in `config/journal.go`), atomic writes, process lock, store GC, doctor checks, inspection and binary self-update |

There are no test files in the repository root or in `cmd/snowman`. Tests live alongside the package under test in `internal/`: `internal/cli` (26 test files, including integration-style lifecycle tests and the architecture guardrail tests), `internal/app` (15), `internal/store` (13), `internal/repository/apt` (10), `internal/config` (6), `internal/archive/deb` (5), `internal/version` (4), `internal/transaction` (3), `internal/platform` (3), `internal/toml` (2), `internal/settingsformat` (2), `internal/profilefiles` (1), `internal/errors` (1) and `internal/domain` (1). Runtime state under `/snow/` for root on Linux or `$HOME/snow/` otherwise is not source code and is not included in the source archive.

## State ownership

`channels.json` is the repository configuration source (a legacy `settings.toml`, if present, is deprecated and merged in memory on read-only loads; see `internal/config/settings.go` (codec `ParseSettingsTOML` in `internal/settingsformat/settingsformat.go`)). Each profile TOML owns an independent `enabled` package target list; `profiles.lock` selects the fallback profile and `.current` selects the active working environment. `store.json` indexes immutable-by-convention artifacts and records a resolved artifact closure per profile. The shared Store contains bytes; profile closures define package ownership and availability. These are different concepts:

- the loaded profile's `enabled` list determines which root package entrypoints may be exposed in `PATH`.
- the profile closure pins each root and transitive dependency to an artifact ID derived from its Store path.
- each profile's `.generation` pointer selects an immutable manifest under `profiles/<name>/generations/`; the manifest retains prior roots and artifact IDs for offline rollback.
- the artifact index is shared for deduplication, but resolution only reuses packages in the selected profile closure or read-only system packages.
- dependency commands are not published unless the dependency is also an explicit root target in the loaded profile.
- package `share/` payload remains inside each immutable Store artifact. `env shellenv` emits shell code that adds man directories and bash/zsh/fish completion locations from the selected profile closure; it does not copy or overwrite host files. The shell hook is evaluated at shell startup or manually after a profile switch, so its view follows the selected generation without global links.
- `profiles use <name>` loads a saved profile without repository access or package version changes. `profiles default <name>` changes only the fallback in `profiles.lock`, used if the active profile is removed; `profiles list` shows active and default markers separately.
- `profiles update [name]` reconciles exact enabled targets with repository metadata and the Store, then loads the profile. It does not upgrade package versions; `env update` performs version upgrades.
- every `env` command targets `.current` by default; `--profile NAME` targets another profile without loading it or changing `.current`.
- `env update <channel>#<package|all>#latest` upgrades only newer versions of selected roots in its target profile. `all` selects roots whose installed source matches the required channel. It skips frozen roots and never switches profiles.

Package and freeze mutations update the target profile, artifact index, profile closure, immutable generation manifest, generation pointer, and command links through one transaction journal. `profiles generations` lists retained manifests with short ordinal selectors; `profiles rollback` verifies Store artifacts and restores one generation without network access. Retained generations keep their Store artifacts alive even after a package is removed from the current profile by other mutations; `env remove` is the exception — it physically deletes artifacts that no current profile closure references, generations notwithstanding (rollback to such a generation then surfaces the normal missing-artifact repair path). `profiles prune` explicitly removes old generation manifests, and `store gc` then removes Store artifacts that no active closure or retained generation references. Removing a profile atomically removes its spec, generation manifests, database references, default/current markers, and owned command links. Missing Store directories referenced only by stale artifact records are cleaned from the database; records used by active profile closures remain available for repair through `env install`. Startup link reconciliation removes stale Snowman-owned command links created by older releases, without deleting unrelated commands. On Linux, root uses `/bin` (resolved through symlinks when needed) and `/snow`; when system paths are not writable, it falls back to `$HOME/.local/bin` and `$HOME/snow`. Non-root Linux users use the home paths. Existing root data and owned links from `$HOME/snow` and `$HOME/.local/bin` are migrated. On Android, current links live in `$PREFIX/bin` and data stays in `$HOME/snow`; `$HOME/snow/bin` is retained only as a legacy migration source. The CLI refuses to run on Android when `PREFIX` is missing or not absolute, preventing silent publication into a directory outside Termux's standard `PATH`.

## Dependency direction

Internal imports per package at this revision (derived from `go list`; only module-internal dependencies are shown, counts in parentheses):

- `cmd/snowman` (`github.com/oversonv/snowman`): root package only.
- root package `snowman`: `internal/app`, `internal/cli`.
- `internal/cli` (9): `internal/app`, `internal/config`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/profilefiles`, `internal/repository/apt`, `internal/settingsformat`, `internal/version`. Startup sequencing (lock/recover/load/ensure) is delegated to `app.Bootstrap` in `internal/app/bootstrap.go`, called from `internal/cli/cli.go`; `cli` does not import `internal/store` or `internal/transaction` directly, though it still passes `apt.CacheOptions` values into dispatch.
- `internal/app` (11): `internal/archive/deb`, `internal/config`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/profilefiles`, `internal/repository/apt`, `internal/settingsformat`, `internal/store`, `internal/transaction`, `internal/version`.
- `internal/config` (8): `internal/domain`, `internal/errors`, `internal/platform`, `internal/profilefiles`, `internal/settingsformat`, `internal/store`, `internal/transaction`, `internal/version`. Profile lifecycle mutations (install/use/prune/rollback/remove) live in `internal/app/profiles.go`; `config` retains settings/profile file loading, generation listing/selection, and the format-aware journal builders/hooks in `internal/config/journal.go`.
- `internal/store` (7): `internal/archive/deb`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/profilefiles`, `internal/toml`, `internal/version`.
- `internal/repository/apt` (5): `internal/archive/deb`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/version`.
- `internal/settingsformat` (5): `internal/domain`, `internal/errors`, `internal/platform`, `internal/toml`, `internal/version`.
- `internal/profilefiles` (4): `internal/domain`, `internal/errors`, `internal/platform`, `internal/version`.
- `internal/archive/deb` (3): `internal/platform`, `internal/toml`, `internal/version`.
- `internal/transaction` (3): `internal/domain`, `internal/errors`, `internal/platform`. It is a generic journal: format-specific validation arrives via `transaction.Hooks` (`ValidateFileChange`, `ValidateLinkTarget`, `ValidateJournal`), populated by `internal/config/journal.go`.
- `internal/domain` (1): `internal/platform` (for host architecture detection in `internal/domain/channel.go`).
- `internal/version` (1): `internal/errors`.
- Leaves with no internal dependencies: `internal/errors`, `internal/platform`, `internal/toml`.

The diagram below is a summary, not the full graph: `internal/cli` and `internal/config` also import the lower packages listed above, and `internal/app` imports nearly every package below `internal/cli`.

```text
cmd/snowman -> snowman (root facade) -> internal/cli
internal/cli -> internal/app -> internal/config / internal/repository/apt / internal/archive/deb / internal/store / internal/transaction / ...
internal/config -> internal/store / internal/transaction / internal/profilefiles / internal/settingsformat / ...
internal/repository/apt -> internal/archive/deb -> internal/platform / internal/toml / internal/version
internal/transaction -> internal/domain / internal/errors / internal/platform
```

No internal package imports the root package or `internal/cli`, and `internal/cli/architecture_rules_test.go` enforces layer boundaries: `TestArchitectureLayerBoundaries` forbids internal packages from importing the root package or `internal/cli`, collects each internal import edge, and rejects any upward edge (against the layer ranks in that test) that is not on its allowlist. The allowlist is a ratchet (a subset check): its two entries for `internal/store -> internal/repository/apt` and `internal/settingsformat -> internal/repository/apt` remain listed with ARCH-03 justifications even though those edges no longer exist at this revision — removing an allow-listed edge keeps the test passing, and the entries should be deleted when cleaned up. The extraction is complete: the root package is only the `RunCLI` facade.

## Extracted and target package layout

All packages below exist. Legacy formats are isolated in `legacy.go` files
(`internal/store/legacy.go`, `internal/app/legacy.go`, `internal/config/legacy.go`)
and are only removed at a major version. (`internal/transaction` has no `legacy.go`.)

```text
cmd/snowman/
internal/
  domain/           # extracted: package, channel, repository and report models; imports platform
  errors/           # extracted: typed application errors (leaf, no internal dependencies)
  platform/         # extracted: Linux and Termux paths, architecture, atomic writes, lock, dpkg status (leaf, no internal dependencies)
  version/          # extracted: PEP 440, Debian versions, constraints, package specs; imports errors
  archive/deb/      # extracted: ar/tar parsing and DEB conversion; imports platform, toml, version
  repository/apt/   # extracted: APT metadata, signature verification, HTTP/DNS client and index selection; imports archive/deb, domain, errors, platform, version
  toml/             # extracted: self-contained TOML parser/encoder (no external dependencies; leaf)
  app/              # extracted: use cases (install, remove, synchronize, freeze), bootstrap, profile lifecycle, queries, launchers, inspect, maintenance
  config/           # extracted: settings/profiles loading, channels, profile listing/default, journal format builders/hooks, legacy migration
  profilefiles/     # extracted: generation manifest format; imports domain, errors, platform, version (not a leaf, and does not depend on store/config)
  settingsformat/   # extracted: settings/profile TOML codecs; imports domain, errors, platform, toml, version (not a leaf)
  store/            # extracted: package database, payload verification (command links live in app/launchers)
  transaction/      # extracted: generic journal, commit, rollback and recovery; imports domain, errors, platform only
  cli/              # extracted: command parsing, dispatch, output/progress/usage, debug, self-update
```

Move one cohesive responsibility at a time, add package-level tests, and avoid moving files solely to make the tree look layered. TOML parsing and encoding use the self-contained `internal/toml` package; the module has no external dependencies. Legacy settings normalization lives in `internal/settingsformat` (codecs, including `ParseSettingsTOML`) and `internal/config/settings.go` (migration flow: `readLegacySettings`, `channelsWithLegacyMerge`, `mergeLegacyIntoProfileFile`, `EnsureConfiguration`); `internal/config/legacy.go` holds only helpers (`SaveSettings`, `DeriveChannelName`, `storedSpecName`, `mergeProfileEnabled`, `parseChannelsJSON`).
