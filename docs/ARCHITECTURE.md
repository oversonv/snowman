# Snowman source architecture

## Current source boundaries

The executable entry point is `cmd/snowman/main.go`. It delegates to the reusable root Go package (`package snowman`). The root package currently contains the application implementation and is intentionally kept together to avoid a risky package-boundary rewrite during the enabled-state repair.

The root source files are grouped by responsibility, even though they are not yet separate Go import packages:

| Area | Files | Responsibility |
|---|---|---|
| CLI and output | `cli.go`, `output.go`, `errors.go`, `runtime.go` | Argument validation, command dispatch, user-facing output, runtime constants |
| Application operations | `operations.go` | Install/remove/sync/freeze workflows and dependency resolution |
| Configuration | `settings.go`, `profiles.go`, `spec.go` | `channels.json`, profile TOML files, package specifications, validation and normalization |
| Repository client | `repository.go`, `apt.go`, `fetcher.go` | HTTP retrieval, APT Release and Packages metadata, repository selection |
| Debian archive | `deb.go`, `debian_version.go` | AR/TAR parsing, payload conversion and Debian version ordering |
| Store and metadata | `package.go`, `database.go`, `metadata.go`, `jsonutil.go`, `paths.go` | Package extraction, verification, installed database and filesystem paths |
| Transactions and locking | `transaction.go`, `atomic.go`, `lock.go` | Journaling, commit/rollback, atomic writes and process lock |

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
- `env update <channel>:<package|all>==latest` upgrades only newer versions of selected roots in its target profile. `all` selects roots whose installed source matches the required channel. It skips frozen roots and never switches profiles.

Package and freeze mutations update the target profile, artifact index, profile closure, immutable generation manifest, generation pointer, and command links through one transaction journal. `profiles generations` lists retained manifests with short ordinal selectors; `profiles rollback` verifies Store artifacts and restores one generation without network access. Retained generations keep their Store artifacts alive even after a package is removed from the current profile. `profiles prune` explicitly removes old generation manifests, and `store gc` then removes Store artifacts that no active closure or retained generation references. Removing a profile atomically removes its spec, generation manifests, database references, default/current markers, and owned command links. Missing Store directories referenced only by stale artifact records are cleaned from the database; records used by active profile closures remain available for repair through `env install`. Startup link reconciliation removes stale Snowman-owned command links created by older releases, without deleting unrelated commands. On Linux, root uses `/bin` (resolved through symlinks when needed) and `/snow`; when system paths are not writable, it falls back to `$HOME/.local/bin` and `$HOME/snow`. Non-root Linux users use the home paths. Existing root data and owned links from `$HOME/snow` and `$HOME/.local/bin` are migrated. On Android, current links live in `$PREFIX/bin` and data stays in `$HOME/snow`; `$HOME/snow/bin` is retained only as a legacy migration source. The CLI refuses to run on Android when `PREFIX` is missing or not absolute, preventing silent publication into a directory outside Termux's standard `PATH`.

## Dependency direction

The intended dependency direction is:

```text
cmd/snowman -> snowman CLI -> application operations -> repository / archive / store / transaction
```

Low-level components should not import the CLI or application orchestration. The current single-library-package layout does not enforce all these boundaries at the Go compiler level; this is recorded as future modularization work, not claimed as completed.

## Recommended future package layout

A future extraction should be incremental and preserve existing public behavior:

```text
cmd/snowman/
internal/
  app/              # use cases: install, remove, synchronize, freeze
  domain/           # package, dependency, version and target models
  config/           # settings parsing, validation, migration
  repository/apt/   # APT metadata, signature verification and index client
  archive/deb/      # ar/tar parsing and DEB conversion
  store/            # package database, payload verification and command links
  transaction/      # journal, commit, rollback and recovery
  platform/         # Linux and Termux paths, architecture, keyring and dpkg status
  cli/              # command parsing and output
```

Move one cohesive responsibility at a time, add package-level tests, and avoid moving files solely to make the tree look layered. The handwritten TOML parser currently supports a documented subset; replacing it with a maintained TOML implementation remains an explicit follow-up.
