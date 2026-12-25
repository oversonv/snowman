# Snowman source architecture

## Runtime and package flow

Snowman supports one repository/package format: **SPKG/2**. A repository exposes a signed `index.json` plus `.spkg` archives. The repository client verifies the detached index signature in-process with `github.com/ProtonMail/go-crypto/openpgp`; downloaded archives are checked against the index SHA-256 and decompressed in-process with `github.com/klauspost/compress/zstd` into the internal ZIP representation (no external `gpgv` or `zstd` binaries required). The Store validates the manifest, payload paths, checksums and file modes before committing an immutable artifact. SPKG payload paths are already relative to the package build/install prefix; Snowman preserves them as supplied and does not rewrite `/usr`, Termux `files/usr`, or other build-time prefixes.

The executable entry point is `cmd/snowman/main.go`. It delegates to the root facade package (`snowman.go`, `RunCLI` and public type aliases), which delegates to `internal/cli`. Application operations live in `internal/app`.

The package data path is:

```text
signed index.json + index.json.sig
              |
              v
internal/repository/spkg
              |
       package URL + SHA-256
              |
              v
       .spkg (zstd tar)
              |
              v
internal/archive/spkg -> internal ZIP staging archive
              |
              v
internal/store -> validated immutable Store artifact
              |
              v
internal/app -> profile generation + command launchers
```

There is no DEB importer, APT `Release`/`Packages` client, Debian archive parser, or host `dpkg` integration in the supported install path.

## Current source boundaries

| Area | Files / Packages | Responsibility |
|---|---|---|
| CLI and output | `internal/cli/cli.go`, `cli_env.go`, `cli_dispatch.go`, `cli_validate.go`, `cli_contract.go`, `output.go`, `progress.go`, `usage.go`, `debug.go`, `errors.go`, `aliases.go`, `inspect.go`, `metadata.go`, `network_error.go`, `spkg_key.go`, `installer_ui.go`, `selfupdate.go`, peer files (terminal-size files) | Argument validation, command catalog/help/completion, command dispatch, user-facing output, progress, debug logging and embedded build metadata |
| Application operations | `internal/app/plan.go`, `install.go`, `remove.go`, `update.go`, `autoremove.go`, `bootstrap.go`, `profiles.go`, `profiles_new.go`, `profile_gate.go`, `channel_snapshot.go`, `collisions.go`, `queries.go`, `repository.go`, `repository_loader.go`, `launchers.go`, `maintenance.go`, `inspect.go`, `legacy.go`, peer files | Install/remove/update/freeze workflows, dependency resolution, profile lifecycle, Store orchestration, repository download, launchers, inspection and maintenance |
| Configuration and profiles | `internal/config`, `internal/profilefiles`, `internal/settingsformat` | Channels and settings, profile definitions, generation manifests, settings/profile codecs, transaction journal builders and legacy configuration migration |
| SPKG repository client | `internal/repository/spkg` | HTTP retrieval, DNS fallback, signed SPKG `index.json` verification, index parsing/cache, version selection and package metadata |
| SPKG archive | `internal/archive/spkg/spkg.go` | Streaming SPKG/2 zstd-tar conversion into the internal ZIP staging representation; maintainer scripts are retained as data and never executed |
| Store and metadata | `internal/store`, `internal/domain`, `internal/platform` | Package extraction and verification, installed database, content-addressed artifacts, filesystem paths, atomic writes, locking and host runtime information |
| Transactions and maintenance | `internal/transaction`, `internal/config/journal.go`, `internal/platform/atomic.go`, `internal/app/maintenance.go`, `internal/cli/selfupdate.go` | Generic journal, commit/rollback/recovery, atomic writes, process lock, Store GC, doctor checks and binary self-update |
| Version handling | `internal/version` | Package-name/spec parsing, version constraints and ordering (PEP 440 and Debian-style version strings used as version syntax in repository metadata) |

`internal/version/debian.go` remains a version-comparison implementation for Debian-style version strings. It does **not** parse `.deb` archives, consume APT metadata, or require the `dpkg` executable. SPKG repositories may publish package versions using this version syntax.

## State ownership

`channels.json` is the repository configuration source. A legacy `settings.toml`, if present, is migrated by `internal/config/settings.go` and the codecs in `internal/settingsformat`. New installations receive only the built-in `spkg` channel. Channel records contain only `name`, `url` and optional `keyring`; every configured repository is SPKG/2. Channel order in `channels.json` is preference order: dependency selection prefers the requirer's/preferred channel, then configured channel order, then the highest satisfying version in that channel; qualified `channel#name#version` specs pin their channel regardless of order. The deterministic solver's invariant is an identical closure under root/dependency-declaration permutation and map iteration; permuting channel order intentionally changes selection by following this preference order.

Legacy repository selectors (`format`, `distribution`, `component`, `architecture`) are rejected by both the TOML and JSON channel decoders. An old APT `channels.json` or `settings.toml` therefore needs manual replacement with an SPKG/2 repository; it is not silently reinterpreted as SPKG.

Each profile TOML owns an independent `enabled` package target list; `profiles.lock` selects the fallback profile and `.current` selects the active working environment. `store.json` indexes immutable-by-convention artifacts and records a resolved artifact closure per profile. The shared Store contains package bytes; profile closures define package ownership and availability.

- The loaded profile's `enabled` list determines which root package entrypoints may be exposed in `PATH`.
- The profile closure pins each root and transitive dependency to an artifact ID derived from its Store path.
- Each profile's `.generation` pointer selects an immutable manifest under `profiles/<name>/generations/`; manifests retain prior roots and artifact IDs for offline rollback.
- The artifact index is shared for deduplication, but resolution reuses packages in the selected profile closure and verified Store artifacts.
- Dependency commands are not published unless the dependency is also an explicit root target in the loaded profile.
- Package `share/` payload remains inside each immutable Store artifact. `env shellenv` adds man directories and bash/zsh/fish completion locations from the selected profile closure; it does not copy or overwrite host files.
- `profiles use <name>` loads a saved profile without repository access or package version changes. `profiles default <name>` changes the fallback profile used if the active profile is removed.
- `profiles update [name]` reconciles exact enabled targets with repository metadata and the Store; `env update` performs version upgrades.
- Every `env` command targets `.current` by default; `--profile NAME` targets another profile without loading it or changing `.current`.
- `env update <channel>#<package|all>#latest` is store-wide. Frozen packages are skipped and reported; `env update` never switches profiles.

Freeze/unfreeze mutations update the global freeze registry and per-profile pins through the transaction journal. Package and freeze mutations update the target profile, artifact index, profile closure, immutable generation manifest, generation pointer and command links atomically. `store gc` removes artifacts that are no longer referenced by current closures or retained generations.

On Linux, root uses `/bin` (resolved through symlinks when needed) and `/snow`; when system paths are not writable it falls back to `$HOME/.local/bin` and `$HOME/snow`. Non-root Linux users use home paths. On Android, current links live in `$PREFIX/bin` and data stays in `$HOME/snow`. The CLI refuses to run on Android when `PREFIX` is missing or not absolute.

## Dependency direction

Internal imports per package at this revision (only module-internal dependencies are shown):

- `cmd/snowman` imports the root facade package.
- The root facade imports `internal/app` and `internal/cli`.
- `internal/cli` depends on `internal/app`, `internal/config`, `internal/console`, `internal/debuglog`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/profilefiles`, `internal/repository/spkg`, `internal/settingsformat` and `internal/version`.
- `internal/app` depends on `internal/archive/spkg`, `internal/config`, `internal/debuglog`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/profilefiles`, `internal/repository/spkg`, `internal/settingsformat`, `internal/store`, `internal/transaction` and `internal/version`.
- `internal/config` depends on `internal/console`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/profilefiles`, `internal/settingsformat`, `internal/store`, `internal/transaction` and `internal/version`; it owns settings/profile loading and transaction-journal construction.
- `internal/repository/spkg` depends on `internal/console`, `internal/debuglog`, `internal/domain`, `internal/errors`, `internal/platform` and `internal/version`.
- `internal/archive/spkg` converts the package container (no internal dependencies); `internal/store` depends on `internal/archive/spkg`, `internal/console`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/profilefiles`, `internal/toml` and `internal/version`, and validates and materializes the converted archive.
- `internal/profilefiles` depends on `internal/console`, `internal/domain`, `internal/errors`, `internal/platform` and `internal/version`.
- `internal/settingsformat` depends on `internal/console`, `internal/domain`, `internal/errors`, `internal/platform`, `internal/toml` and `internal/version`.
- `internal/transaction` depends only on `internal/debuglog`, `internal/domain`, `internal/errors` and `internal/platform`.
- `internal/domain` has no internal dependencies (it does not depend on `internal/platform`).
- `internal/version` depends on `internal/errors`.
- `internal/console` (error-tree rendering), `internal/debuglog`, `internal/domain`, `internal/errors`, `internal/platform` and `internal/toml` are leaf packages with no internal dependencies.

The dependency graph is summarized below:

```text
cmd/snowman -> snowman facade -> internal/cli
internal/cli -> internal/app / internal/config / internal/console / internal/debuglog / internal/domain / internal/errors / internal/platform / internal/profilefiles / internal/repository/spkg / internal/settingsformat / internal/version
internal/app -> internal/archive/spkg / internal/config / internal/debuglog / internal/domain / internal/errors / internal/platform / internal/profilefiles / internal/repository/spkg / internal/settingsformat / internal/store / internal/transaction / internal/version
internal/config -> internal/console / internal/domain / internal/errors / internal/platform / internal/profilefiles / internal/settingsformat / internal/store / internal/transaction / internal/version
internal/repository/spkg -> internal/console / internal/debuglog / internal/domain / internal/errors / internal/platform / internal/version
internal/archive/spkg -> standard library + github.com/klauspost/compress/zstd
internal/store -> internal/archive/spkg / internal/console / internal/domain / internal/errors / internal/platform / internal/profilefiles / internal/toml / internal/version
internal/transaction -> internal/debuglog / internal/domain / internal/errors / internal/platform
internal/domain, internal/console, internal/debuglog, internal/errors, internal/platform, internal/toml -> leaf (no internal deps)
```

`internal/cli/architecture_rules_test.go` enforces the layer boundaries: internal packages may not import the root facade or `internal/cli`, and upward edges are checked against the architecture allowlist.

## Source tree

```text
cmd/snowman/
internal/
  app/              # install, resolve, update, remove, profiles, launchers, inspection
  archive/spkg/     # SPKG/2 zstd-tar reader and internal ZIP conversion
  cli/              # command parsing, dispatch, output, completion, self-update
  config/           # settings, channels, profiles, transaction journal hooks
  console/          # error/warning tree rendering (leaf)
  debuglog/         # shared debug logger context
  domain/           # package, channel, repository, Store and report models
  errors/           # typed application errors
  platform/         # platform paths, atomic writes, locks and runtime information
  profilefiles/     # generation manifests and profile filesystem layout
  repository/spkg/  # signed SPKG index, HTTP/DNS retrieval, caches and version selection
  settingsformat/   # settings and profile codecs/validation
  store/            # internal archive inspection, extraction and Store database
  toml/             # self-contained TOML parser/encoder
  transaction/      # journal, commit, rollback and recovery
  version/          # package specs, constraints and version ordering
```

Maintainer scripts are preserved in package artifacts for inspection but are never executed. Packages run with the invoking user's privileges; the Store is not a sandbox.
