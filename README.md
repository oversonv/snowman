<p align="center">
  <img src="https://img.shields.io/badge/Snowman-1.0.0--beta.4-7c3aed?style=for-the-badge" alt="Snowman 1.0.0 beta.4">
  <img src="https://img.shields.io/badge/Go-1.20%2B-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.20 or newer">
</p>

<h1 align="center">❄️ Snowman ⛄</h1>

<p align="center">
  A profile-based package manager for Linux and Android/Termux. ❄️ ⛄<br>
  Install signed Debian packages into isolated environments, with exact versions and recoverable transactions.
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#profiles">Profiles</a> ·
  <a href="#commands">Commands</a> ·
  <a href="docs/ARCHITECTURE.md">Architecture</a>
</p>

<p align="center">
  <a href="https://github.com/oversonv/snowman/releases/tag/v1.0.0-beta.4">Release</a> ·
  <a href="https://github.com/oversonv/snowman/blob/main/LICENSE">License</a> ·
  <a href="https://github.com/oversonv/snowman/issues">Issues</a>
</p>

> [!WARNING]
> **1.0.0-beta** is an early release. It supports x86_64 and ARM64 Linux, plus ARM64 Android/Termux. Read the [package compatibility notes](#package-compatibility) before using packages that rely on maintainer scripts.

## Why Snowman?

System package managers own the system. Snowman keeps package payloads under `/snow/store` for root on Linux and `$HOME/snow/store` for non-root Linux and Termux. It publishes only the selected profile's commands and never modifies Termux's `dpkg` database.

| Capability | What it means |
|---|---|
| **Profiles** | Keep separate package sets for different tasks; switch the commands exposed on `PATH`. |
| **Exact closures** | Resolve each profile to pinned package versions and verified Store artifacts. |
| **Signed APT metadata** | Verify repository `Release` files with `gpgv`, then check package hashes before extraction. |
| **Recoverable changes** | Stage installs and removals in a journaled transaction; recover unfinished work on the next command. |
| **Termux-aware** | Publish command links in `$PREFIX/bin` and recognize dependencies already provided by Termux. |

## Install

The release includes Linux x86_64 and ARM64 binaries, plus an Android/Termux ARM64 binary. Install the beta with:

```sh
curl -fsSL https://raw.githubusercontent.com/oversonv/snowman/main/install.sh \
  | SNOWMAN_VERSION=v1.0.0-beta.4 sh
```

On Termux, the installer places the binary in `$PREFIX/bin` and Snowman data in `$HOME/snow`. On Linux, root installs use `/bin/snowman` and `/snow`; if the system directories are not writable, Snowman falls back to `$HOME/.local/bin` and `$HOME/snow`. Non-root installs use those home directories directly.

Snowman requires the `gpgv` and `xz` executables for signed APT metadata and XZ-compressed package indexes or archives. On Termux, install them with `pkg install gpgv xz` if they are not already present.

## Quick start

```sh
snowman --version
snowman channel list
snowman env install termux:neofetch==latest
snowman env list
```

On Android, Snowman can configure the official Termux repository automatically. On Linux, add a signed APT repository first:

```sh
snowman channel install --keyring ~/.config/keys/example-archive.gpg https://packages.example.org/apt/stable
snowman channel fetch stable
snowman env install stable:tool==1.2.3
```

Use the repository's channel name in package specs. `latest` selects its newest available version; pin an exact version when you need a repeatable environment.

## Profiles

A profile is an independent set of requested package roots. Snowman resolves those roots and their dependencies into a concrete closure. `profiles.lock` selects the fallback profile used if the active profile is removed; `.current` identifies the profile whose commands are exposed on `PATH`.

```sh
snowman profiles install work
snowman --profile work env install termux:eza==latest
snowman profiles use work       # load saved versions; no repository lookup
snowman profiles default work   # choose the fallback profile
snowman profiles list           # shows active and default profiles
snowman profiles update work    # reconcile exact roots and load the profile
snowman --profile work env update termux:all==latest
snowman profiles generations work
snowman profiles rollback work 2
snowman profiles prune work 5   # keep the current and four recent generations
snowman store gc
```

The profile selector targets an individual `env` operation without switching the loaded environment. `profiles use work` switches the active profile and its command links without contacting repositories or changing pinned package versions. `profiles default work` changes the fallback selected by `profiles.lock` if the active profile is later removed; it does not switch the active profile. `profiles update work` reconciles the exact pinned roots with repository metadata and loads that profile; it does not upgrade versions. Use `env update` to upgrade package roots. An update of one root may also change its dependency closure. Use `env update termux:all==latest` to update all selected roots from one channel; frozen roots are skipped. Snowman does not perform a host-wide full upgrade.

Every successful profile change records a generation. `profiles generations` lists them with short numbers; `profiles rollback work 2` restores a generation offline. Old generations and their Store artifacts remain available until explicitly pruned. `profiles prune work 5` retains five generations including the current one, while `store gc` removes artifacts no longer referenced by any profile or retained generation.

## Install, update, and remove

```sh
# Install one or more packages into the loaded profile
snowman env install termux:figlet==2.2.5-3 termux:eza==latest

# Update selected roots from one channel
snowman env update termux:all==latest
snowman env update termux:eza==latest

# Freeze an exact root version
snowman env freeze eza==0.23.5
snowman env unfreeze eza==0.23.5

# Remove package roots from the profile
snowman env remove figlet==latest eza==latest
```

Removing a root recomputes the profile closure and unlinks commands no longer provided by it. Store artifacts stay available while any active profile or retained generation references them. `store gc` removes unreferenced artifacts after history is pruned. The removal and profile update happen in one recoverable transaction.

Short aliases are available: `i` install, `r` remove, `u` update, `l` list, `f` freeze, `uf` unfreeze, and `lf` list frozen packages.

## Repositories and trust

Repository settings live in `$HOME/snow/set/channels.json`. Snowman supports Debian APT repositories: it verifies each signed `Release` file using only the keyring assigned to that channel, then validates the selected `Packages` index against its signed size and SHA-256. Downloaded package archives are checked against the index hash before extraction. Add third-party channels with `channel install --keyring PATH URL`; existing channels can set a `keyring` path in `channels.json`. `SNOWMAN_KEYRING_<CHANNEL>` is a per-channel environment override (for example `SNOWMAN_KEYRING_TERMUX`). Global host keyrings are not trusted implicitly.

Snowman reads the Termux or Debian-based Linux package database only to detect dependencies already installed by the host. It never changes that database or replaces `pkg`/APT.

## Package compatibility

Snowman parses Debian `.deb` archives and supports `Depends`, `Pre-Depends`, dependency alternatives and version constraints, architecture restrictions, regular files, directories, supported symlinks, regular-file hardlinks, and package checksums. `env search --installed` and installed `env info` use local profile metadata and work without repository access. `env info channel:package` requests repository metadata. `env owns COMMAND` resolves profile commands by name; paths must match an actual Snowman launcher or stored payload path.

Maintainer scripts, triggers, conffile semantics, `Provides`, conflict/replacement rules, `Recommends`, `Suggests`, and complete Multi-Arch behavior are not implemented. Package `share/` files stay in the isolated Store and are listed by `env files`. To expose man pages and shell completions from the current profile without copying them into host package directories, add the matching hook to your shell startup file: `eval "$(snowman env shellenv bash)"` in `.bashrc` after loading `bash-completion`, `eval "$(snowman env shellenv zsh)"` in `.zshrc` before `compinit`, or `snowman env shellenv fish | source` in `config.fish`. The hook builds `MANPATH` and shell completion paths from the active profile's generation. Re-run it in an existing shell after `profiles use` or a package change. Packages requiring unsupported features are rejected rather than partially installed.

## State layout

```text
$HOME/snow/
├── store/          verified package payloads
├── staging/        transaction staging and recovery data
├── set/
│   ├── channels.json
│   ├── store.json
│   └── transaction.json
└── profiles/
    ├── profiles.lock
    ├── .current
    ├── <name>.toml
    └── <name>/generations/
```

On Linux, root publishes the binary and enabled command links in `/bin` (or its resolved system bin directory) and stores package data in `/snow`. If those system paths cannot be written, it uses `$HOME/.local/bin` and `$HOME/snow`. Non-root Linux users use the home paths. Existing owned links from the previous `$HOME/.local/bin` and `$HOME/snow/bin` layouts are migrated. On Termux, command links are published in `$PREFIX/bin` and package data remains in `$HOME/snow`.

Snowman reconciles only links it owns; unrelated commands and links are left alone.

## Commands

Run `snowman --help` for the complete syntax. Main command groups:

| Group | Actions |
|---|---|
| `env` | `install`, `remove`, `list`, `search`, `info`, `files`, `owns`, `why`, `shellenv`, `update`, `freeze`, `unfreeze`, `frozen` |
| `channel` | `install`, `remove`, `list`, `fetch` |
| `profiles` | `list`, `install`, `remove`, `use`, `default`, `update`, `generations`, `rollback`, `prune` |

`--profile NAME` selects a target profile for `env` commands without switching the loaded profile. `--dry-run` previews package changes for `env install`, `env remove`, `env update`, and Store cleanup; it is rejected for mutating commands without a preview implementation. `--json` is supported by `env list/search/info/files/owns/why/frozen`, `channel list`, `profiles list/generations`, and `--version`; other commands reject it instead of silently printing human text. `--keyring PATH` is accepted by `channel install` to bind a trusted keyring to the new channel.

## Build and test

Requirements: Go 1.20+, `gpgv`, and `xz` for XZ-compressed data.

```sh
go test ./...
go vet ./...
go build -o snowman ./cmd/snowman
```

Build the release targets from the project root:

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o releases/snowman-linux-amd64 ./cmd/snowman
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o releases/snowman-linux-arm64 ./cmd/snowman
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o releases/snowman-android-arm64 ./cmd/snowman
```

See [`releases/README.md`](releases/README.md) for asset names and [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) for implementation details.
