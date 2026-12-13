# Snowman source architecture

## Current source boundaries

The executable entry point is `cmd/snowman/main.go`. It delegates to the root facade package (`package snowman`, only `snowman.go`: `RunCLI` plus `ExecutionOptions`/`DownloadProgressItem` aliases), which delegates to `internal/cli`. All application implementation lives in `internal/` packages; the phased extraction (see `docs/REFACTORING_PLAN.md`) is complete.

Source files are grouped by responsibility:

| Area | Files / Packages | Responsibility |
|---|---|---|
| CLI and output | `internal/cli/{cli,cli_env,cli_dispatch,cli_validate,cli_contract,output,progress,usage,debug,errors,aliases}.go`, `internal/cli/term_size_*.go` | Argument validation (`cli_validate.go`, before any IO), command catalog (`cli_contract.go` is the single source of truth for syntax, flags, help and completion), command dispatch (`cli_env.go`/`cli_dispatch.go`), user-facing output, live progress rendering (`progress.go`), usage rendering (`usage.go`), debug logging, typed errors, terminal-size queries, centralized type aliases (`aliases.go`) |
| Application operations | `internal/app/{plan,install,remove,update}.go` | Install/remove/update/freeze workflows and dependency resolution: plan/resolve/download/commit core (`plan.go`), env entrypoints (`install.go`, `remove.go`), profile reconciliation and environment updates (`update.go`) |
| Configuration & profiles | `internal/config/{settings,profile_config,channels,legacy,profiles}.go`, `internal/profilefiles/generation.go`, `internal/settingsformat/settingsformat.go` | `channels.json` (`config/channels.go`), profile TOML files and filenames (`config/profile_config.go`), generation manifests (`internal/profilefiles`), package specifications (`internal/version`), settings loading/validation (TOML codecs in `internal/settingsformat`), legacy `settings.toml` codec and migration (`config/legacy.go`) |
| Repository client | `internal/repository/apt/{apt,repository,fetcher}.go`, `internal/app/repository.go` | HTTP retrieval, DNS fallback, APT Release and Packages metadata, signature verification, repository selection |
| Debian archive | `internal/archive/deb/{deb,control}.go` | AR/TAR parsing, payload conversion and Debian/PEP440 version ordering |
| Store and metadata | `internal/store/{database,package}.go`, `internal/app/launchers.go`, `internal/cli/metadata.go`, `internal/platform/{paths,atomic,lock,dpkg,jsonutil}.go`, `internal/domain/models.go` | Package extraction, verification, installed database, command links, host dpkg status and filesystem paths; embedded version metadata (`snowman.json`) lives in `internal/cli` |
| Transactions and maintenance | `internal/transaction/transaction.go`, `internal/platform/atomic.go`, `internal/app/maintenance.go`, `internal/app/inspect.go`, `internal/cli/selfupdate.go` | Journaling, commit/rollback, atomic writes, process lock, store GC, doctor checks, inspection and binary self-update |

Tests remain alongside the root package so they can exercise internal transaction and repository behavior. Runtime state under `/snow/` for root on Linux or `$HOME/snow/` otherwise is not source code and is not included in the source archive.

## State ownership

`channels.json` is the sole repository configuration source. Each profile TOML owns an independent `enabled` package target list; `profiles.lock` selects the fallback profile and `.current` selects the active working environment. `store.json` indexes immutable-by-convention artifacts and records a resolved artifact closure per profile. The shared Store contains bytes; profile closures define package ownership and availability. These are different concepts:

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

Package and freeze mutations update the target profile, artifact index, profile closure, immutable generation manifest, generation pointer, and command links through one transaction journal. `profiles generations` lists retained manifests with short ordinal selectors; `profiles rollback` verifies Store artifacts and restores one generation without network access. Retained generations keep their Store artifacts alive even after a package is removed from the current profile. `profiles prune` explicitly removes old generation manifests, and `store gc` then removes Store artifacts that no active closure or retained generation references. Removing a profile atomically removes its spec, generation manifests, database references, default/current markers, and owned command links. Missing Store directories referenced only by stale artifact records are cleaned from the database; records used by active profile closures remain available for repair through `env install`. Startup link reconciliation removes stale Snowman-owned command links created by older releases, without deleting unrelated commands. On Linux, root uses `/bin` (resolved through symlinks when needed) and `/snow`; when system paths are not writable, it falls back to `$HOME/.local/bin` and `$HOME/snow`. Non-root Linux users use the home paths. Existing root data and owned links from `$HOME/snow` and `$HOME/.local/bin` are migrated. On Android, current links live in `$PREFIX/bin` and data stays in `$HOME/snow`; `$HOME/snow/bin` is retained only as a legacy migration source. The CLI refuses to run on Android when `PREFIX` is missing or not absolute, preventing silent publication into a directory outside Termux's standard `PATH`.

## Dependency direction

The intended dependency direction is:

```text
cmd/snowman -> snowman CLI -> application operations -> repository / archive / store / transaction
```

Low-level packages (`internal/errors`, `internal/domain`, `internal/platform`, `internal/version`, `internal/archive/deb`, `internal/repository/apt`, `internal/profilefiles`, `internal/settingsformat`, `internal/toml`) do not import the CLI or application orchestration, and `internal/cli/architecture_rules_test.go` enforces these layer boundaries. The extraction is complete: the root package is only the `RunCLI` facade.

## Extracted and target package layout

All packages below exist. Legacy formats are isolated in `legacy.go` files
(`internal/store`, `internal/app`, `internal/transaction`, `internal/config`)
and are only removed at a major version.

```text
cmd/snowman/
internal/
  domain/           # extracted: package, channel, repository and report models
  errors/           # extracted: typed application errors
  platform/         # extracted: Linux and Termux paths, architecture, atomic writes, lock, dpkg status
  version/          # extracted: PEP 440, Debian versions, constraints, package specs
  archive/deb/      # extracted: ar/tar parsing and DEB conversion
  repository/apt/   # extracted: APT metadata, signature verification, HTTP/DNS client and index selection
  toml/             # extracted: self-contained TOML parser/encoder (no external dependencies)
  app/              # extracted: use cases (install, remove, synchronize, freeze), launchers, inspect, maintenance
  config/           # extracted: settings/profiles loading, channels, profile lifecycle, legacy migration
  profilefiles/     # extracted: generation manifest format (leaf, no dependencies on store/config)
  settingsformat/   # extracted: settings/profile TOML codecs (leaf)
  store/            # extracted: package database, payload verification (command links live in app/launchers)
  transaction/      # extracted: journal, commit, rollback and recovery
  cli/              # extracted: command parsing, dispatch, output/progress/usage, debug, self-update
```

Move one cohesive responsibility at a time, add package-level tests, and avoid moving files solely to make the tree look layered. TOML parsing and encoding use the self-contained `internal/toml` package; the module has no external dependencies. Legacy settings normalization lives in `internal/settingsformat` (codecs) and `internal/config/legacy.go` (migration flow).
