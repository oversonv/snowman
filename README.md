<p align="center">
  <img src="https://img.shields.io/badge/Snowman-1.9.2-7c3aed?style=for-the-badge" alt="Snowman 1.9.2">
  <img src="https://img.shields.io/badge/Go-1.20%2B-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.20 or newer">
  <a href="https://github.com/oversonv/snowman/actions/workflows/ci.yml"><img src="https://github.com/oversonv/snowman/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
</p>

<h1 align="center">❄️ Snowman</h1>

<p align="center">
  Profile-based package manager for Linux and Android/Bionic.<br>
  Installs <code>.deb</code> and <code>.spkg</code> packages into its own Store — host packages stay untouched.
</p>

<p align="center">
  <a href="#english">🇺🇸 English</a> · <a href="#русский">🇷🇺 Русский</a> ·
  <a href="https://github.com/oversonv/snowman/releases/tag/v1.9.2">Release v1.9.2</a>
</p>

---

<a id="english"></a>
## 🇺🇸 English

### Install

The `v1.9.2` release provides:

| Binary | Platform |
|---|---|
| `snowman-linux-amd64` | Linux x86_64 |
| `snowman-linux-arm64` | Linux ARM64 |
| `snowman-android-arm64` | Android / Bionic ARM64 |

```sh
curl -fsSL https://raw.githubusercontent.com/oversonv/snowman/main/install.sh | sh
```

Requires `curl` or `wget`, `gpgv`, `xz`, and `zstd` where needed. On Bionic: `pkg install gpgv xz zstd`. The installer verifies the download against the release `SHA256SUMS`.

### Quick start

Default channels:

| Channel | Source | Format |
|---|---|---|
| `termux` | `packages-cf.termux.dev` (Android) | `.deb` / APT |
| `debian` | `deb.debian.org` (Linux) | `.deb` / APT |
| `spkg` | `oversonv.github.io/snowpkg` | `.spkg` / signed `index.json` |

```sh
snowman env search neofetch
snowman env install termux#neofetch#latest
snowman env list
snowman system self-update
```

Add another repository (name comes from the URL's last path segment):

```sh
snowman channel install --keyring "$HOME/.config/keys/archive.gpg" https://packages.example.org/apt/stable
snowman channel install --format spkg --keyring ./snowpkg.gpg https://example.org/snowpkg/
```

### Commands

`env` — packages (the `env` prefix is optional except for `env list` and `env list-store`: `snowman install ...` works too):

| Command | Description |
|---|---|
| `install <repo>#<pkg>#<ver\|latest>` | Install a package (`--no-deps`, `--reinstall`, `--force`) |
| `remove <pkg>#<ver\|latest>` | Remove a package (physically, when unreferenced; `--no-deps` keeps dependencies) |
| `env list` | List packages in the active profile's current generation (dependencies marked `(dependency)`) |
| `env list-store` | List every package physically in the store |
| `search [--installed] [channel#]query...` | Search all channels, or one channel (for example, `spkg#python`) |
| `info`, `show <repo>#<pkg>#<ver>` | Show package info |
| `files <pkg>#<ver>` | List an installed package's files |
| `owns <command\|path>` | Find the package owning a command or file |
| `why`, `rdepends <pkg>#<ver>` | Show reverse dependencies |
| `update <repo>#<pkg\|all>#latest` | Update in the store (all profiles; frozen skipped) |
| `freeze` / `unfreeze <pkg>#<ver>` | Pin / unpin a version globally (never removes from profiles) |
| `frozen` | List frozen packages |
| `shellenv <bash\|zsh\|fish>` | Print activation env: `eval "$(snowman shellenv bash)"` |

`channel` — repositories:

| Command | Description |
|---|---|
| `install [--name N] [--keyring PATH] [--format apt\|spkg] <url>...` | Add a channel (`--force` overwrites an existing same-name channel) |
| `remove <name>...` | Remove channels (`--force`) |
| `list` | List channels |
| `fetch [name\|all]` | Check channel availability |

`profiles` — environments with generations and rollback:

| Command | Description |
|---|---|
| `list` | List profiles |
| `install <name>` | Create a profile |
| `default <name>` | Set the fallback profile |
| `remove <name>` | Delete a profile |
| `use`, `switch <name>` | Switch the active profile (no upgrade) |
| `generations <name>` | List profile generations |
| `show <name> [generation]` | Show a profile or generation |
| `rollback <name> [generation]` | Restore a generation |
| `prune <name> <keep> [--gc]` | Drop old generations (optionally garbage-collect) |
| `update [name]` | Reconcile a profile with its pinned versions (`--no-deps` skips dependency pull-in) |

`system` / `store` / top level:

| Command | Description |
|---|---|
| `system doctor` / `doctor` | Health check |
| `system clean` / `clean` | Garbage-collect store, caches, staging |
| `system self-update [--check]` / `self-update` | Install the latest release |
| `spkg-key` | Check and restore the Snowpkg repository keyring |
| `store gc` | Remove unreferenced store artifacts and caches |
| `help [group]`, `version` | Help and version |
| `completion <bash\|zsh\|fish>` | Shell completions |

Common flags: `--json` (machine-readable output), `-n/--dry-run`, `-y/--yes`, `--refresh`, `--profile NAME`, `--debug`, `-q/--quiet` (suppress progress; errors and final result only), `--no-color` (disable ANSI colors for the run). Command-scoped flags: `--no-deps`, `--reinstall`, `--force` (see `snowman help <group> <command>` for the accepted set per command).

### Profiles & store

A profile is an explicit package set plus resolved dependencies; profiles share one Store. Generations snapshot a profile for rollback; `prune` drops old ones, `store gc` reclaims unreferenced files.

Profile `enabled` entries must be concrete `name#version` only. `env install`/`remove`/`update`, `freeze`/`unfreeze`, and `profiles update` refuse a profile file containing a stored `latest`, duplicate package names, or malformed entries (nothing is changed; dry-runs refuse too, and store-wide `env update` validates every profile upfront). Manual edits to the profile file take effect via `profiles update` once the entries are valid concrete versions — fix the file by hand to clear a refusal.

```sh
snowman profiles install work
snowman --profile work env install termux#eza#latest
snowman profiles rollback work 2
```

### Formats & security

- **`.deb`** — signed APT metadata verified with `gpgv`, SHA-256 checked downloads.
- **`.spkg`** — SPKG/2 (zstd tar: `package.toml`, `checksums.sha256`, `payload/`, `maintainer/`), converted to the same internal artifact. Spec and repacker: [oversonv/snowpkg](https://github.com/oversonv/snowpkg).
- Maintainer scripts are recorded and **never executed** (declarative installs, like `nix profile install`). Packages that depend on script side effects (users, alternatives, caches) may be incomplete. Not a full `dpkg` replacement: no conffiles, no full Multi-Arch.
- Packages run as your user. The Store is not a sandbox.

### Links

- [Architecture](docs/ARCHITECTURE.md)
- [Releases](https://github.com/oversonv/snowman/releases)
- [snowpkg channel](https://github.com/oversonv/snowpkg)
- [Issues](https://github.com/oversonv/snowman/issues)
- [MIT License](LICENSE)

---

<a id="русский"></a>
## 🇷🇺 Русский

### Установка

В релизе `v1.9.2` доступны бинарники:

| Бинарник | Платформа |
|---|---|
| `snowman-linux-amd64` | Linux x86_64 |
| `snowman-linux-arm64` | Linux ARM64 |
| `snowman-android-arm64` | Android / Bionic ARM64 |

```sh
curl -fsSL https://raw.githubusercontent.com/oversonv/snowman/main/install.sh | sh
```

Нужны `curl` или `wget`, `gpgv`, `xz` и `zstd` по необходимости. В Bionic: `pkg install gpgv xz zstd`. Установщик сверяет скачанное с `SHA256SUMS` релиза.

### Быстрый старт

Каналы по умолчанию:

| Канал | Источник | Формат |
|---|---|---|
| `termux` | `packages-cf.termux.dev` (Android) | `.deb` / APT |
| `debian` | `deb.debian.org` (Linux) | `.deb` / APT |
| `spkg` | `oversonv.github.io/snowpkg` | `.spkg` / подписанный `index.json` |

```sh
snowman env search neofetch
snowman env install termux#neofetch#latest
snowman env list
snowman system self-update
```

Добавление репозитория (имя — из последнего сегмента URL):

```sh
snowman channel install --keyring "$HOME/.config/keys/archive.gpg" https://packages.example.org/apt/stable
snowman channel install --format spkg --keyring ./snowpkg.gpg https://example.org/snowpkg/
```

### Команды

`env` — пакеты (префикс `env` необязателен, кроме `env list` и `env list-store`: `snowman install ...` тоже работает):

| Команда | Описание |
|---|---|
| `install <repo>#<pkg>#<ver\|latest>` | Установить пакет (`--no-deps`, `--reinstall`, `--force`) |
| `remove <pkg>#<ver\|latest>` | Удалить пакет (физически, если не используется; `--no-deps` оставляет зависимости) |
| `env list` | Пакеты текущего поколения активного профиля (зависимости помечены `(dependency)`) |
| `env list-store` | Все пакеты, физически лежащие в store |
| `search [--installed] [channel#]query...` | Поиск по всем каналам или только по указанному (например, `spkg#python`) |
| `info`, `show <repo>#<pkg>#<ver>` | Информация о пакете |
| `files <pkg>#<ver>` | Файлы установленного пакета |
| `owns <command\|path>` | Найти пакет-владельца команды или файла |
| `why`, `rdepends <pkg>#<ver>` | Обратные зависимости |
| `update <repo>#<pkg\|all>#latest` | Обновить в store (все профили; замороженные пропускаются) |
| `freeze` / `unfreeze <pkg>#<ver>` | Глобально запнуть / снять пин версии (из профилей не удаляет) |
| `frozen` | Список замороженных пакетов |
| `shellenv <bash\|zsh\|fish>` | Env активации: `eval "$(snowman shellenv bash)"` |

`channel` — репозитории:

| Команда | Описание |
|---|---|
| `install [--name N] [--keyring PATH] [--format apt\|spkg] <url>...` | Добавить канал (`--force` перезаписывает канал с тем же именем) |
| `remove <name>...` | Удалить каналы (`--force`) |
| `list` | Список каналов |
| `fetch [name\|all]` | Проверить доступность каналов |

`profiles` — окружения с поколениями и откатом:

| Команда | Описание |
|---|---|
| `list` | Список профилей |
| `install <name>` | Создать профиль |
| `default <name>` | Профиль по умолчанию |
| `remove <name>` | Удалить профиль |
| `use`, `switch <name>` | Переключить активный профиль (без обновления) |
| `generations <name>` | Список поколений профиля |
| `show <name> [generation]` | Показать профиль или поколение |
| `rollback <name> [generation]` | Откатить на поколение |
| `prune <name> <keep> [--gc]` | Удалить старые поколения (опционально с чисткой) |
| `update [name]` | Привести профиль к закреплённым версиям (`--no-deps` — без подтягивания зависимостей) |

`system` / `store` / верхний уровень:

| Команда | Описание |
|---|---|
| `system doctor` / `doctor` | Проверка здоровья |
| `system clean` / `clean` | Чистка store, кэшей и staging |
| `system self-update [--check]` / `self-update` | Поставить последнюю версию |
| `spkg-key` | Проверить и восстановить ключ канала Snowpkg |
| `store gc` | Удалить неиспользуемые артефакты и кэши |
| `help [group]`, `version` | Справка и версия |
| `completion <bash\|zsh\|fish>` | Автодополнение shell |

Общие флаги: `--json`, `-n/--dry-run`, `-y/--yes`, `--refresh`, `--profile NAME`, `--debug`, `-q/--quiet` (без прогресса; только ошибки и итоговый результат), `--no-color` (отключить ANSI-цвета). Флаги отдельных команд: `--no-deps`, `--reinstall`, `--force` (принятый набор — в `snowman help <group> <command>`).

### Профили и store

Профиль — явный набор пакетов с разрешёнными зависимостями; профили делят один Store. Поколения — снимки для отката; `prune` удаляет старые, `store gc` освобождает место.

Записи `enabled` в профиле — только конкретные `name#version`. Команды `env install`/`remove`/`update`, `freeze`/`unfreeze` и `profiles update` отказываются работать с файлом профиля, содержащим сохранённый `latest`, дублирующиеся имена пакетов или битые записи (ничего не меняется; dry-run тоже отказывается, а store-wide `env update` заранее проверяет все профили). Ручные правки файла профиля применяются через `profiles update`, когда записи станут допустимыми конкретными версиями, — чтобы снять отказ, исправьте файл вручную.

```sh
snowman profiles install work
snowman --profile work env install termux#eza#latest
snowman profiles rollback work 2
```

### Форматы и безопасность

- **`.deb`** — подписанные APT-метаданные (`gpgv`), загрузки с проверкой SHA-256.
- **`.spkg`** — SPKG/2 (zstd tar: `package.toml`, `checksums.sha256`, `payload/`, `maintainer/`), конвертируется в тот же внутренний артефакт. Спека и переупаковщик: [oversonv/snowpkg](https://github.com/oversonv/snowpkg).
- Maintainer-скрипты записываются и **никогда не исполняются** (декларативная установка, как `nix profile install`). Пакеты, зависящие от побочных эффектов скриптов (пользователи, alternatives, кэши), могут работать не полностью. Это не полноценная замена `dpkg`: нет conffiles и полной Multi-Arch.
- Пакеты запускаются с правами пользователя. Store — не песочница.

### Ссылки

- [Архитектура](docs/ARCHITECTURE.md)
- [Релизы](https://github.com/oversonv/snowman/releases)
- [Канал snowpkg](https://github.com/oversonv/snowpkg)
- [Проблемы и предложения](https://github.com/oversonv/snowman/issues)
- [Лицензия MIT](LICENSE)
