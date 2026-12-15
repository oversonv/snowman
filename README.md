<p align="center">
  <img src="https://img.shields.io/badge/Snowman-1.5.0-7c3aed?style=for-the-badge" alt="Snowman 1.5.0">
  <img src="https://img.shields.io/badge/Go-1.20%2B-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.20 or newer">
  <a href="https://github.com/oversonv/snowman/actions/workflows/ci.yml"><img src="https://github.com/oversonv/snowman/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
</p>

<h1 align="center">❄️ Snowman</h1>

<p align="center">
  A profile-based Debian package manager for Linux and Android/Bionic.
</p>

<p align="center">
  <a href="#english">🇺🇸 English</a> · <a href="#русский">🇷🇺 Русский</a> ·
  <a href="https://github.com/oversonv/snowman/releases/tag/v1.5.0">Release v1.5.0</a>
</p>

---

<a id="english"></a>
## 🇺🇸 English

Snowman installs Debian `.deb` packages — and SPKG/2 `.spkg` packages (zstd-compressed tar) from the default `snowpkg` channel — into its own Store instead of registering them in the host's package database. It keeps package environments in separate profiles and exposes commands from the active profile through your `PATH`.

### Why Snowman?

- **Profiles:** keep separate package sets for different tasks.
- **Rollback:** restore a saved profile generation without downloading packages again, as long as its Store artifacts are retained.
- **Verified repositories:** check signed APT metadata and SHA-256 hashes with `gpgv`.
- **Recoverable operations:** journal package changes so interrupted transactions can be recovered.
- **Bionic support:** publish commands in `$PREFIX/bin` and read installed host packages to satisfy dependencies.

Snowman works alongside the host package manager. It does not install, remove, or upgrade host packages.

### Install

The `v1.5.0` release provides:

| Binary | Platform |
|---|---|
| `snowman-linux-amd64` | Linux x86_64 |
| `snowman-linux-arm64` | Linux ARM64 |
| `snowman-android-arm64` | Android / Bionic ARM64 |

Install with:

```sh
curl -fsSL https://raw.githubusercontent.com/oversonv/snowman/main/install.sh | sh
```

The installer requires `curl` or `wget` and verifies the downloaded binary against the release `SHA256SUMS` before installing it.

APT signature verification requires `gpgv`; XZ-compressed indexes or package archives require `xz`; `.spkg` archives require `zstd`. On Bionic:

```sh
pkg install gpgv xz
```

### Quick start

**Android/Termux** — the `termux` channel (`https://packages-cf.termux.dev/apt/termux-main`, distribution `stable`, component `main`, keyring `$PREFIX/share/termux-keyring`) is configured by default:

```sh
snowman env search neofetch
snowman env install termux#neofetch#latest
snowman env list
snowman system self-update
```

**Linux** — the `debian` channel (`https://deb.debian.org/debian`, distribution `stable`, component `main`, keyring `/usr/share/keyrings/debian-archive-keyring.gpg`) is configured by default:

```sh
snowman env search <package>
snowman env install debian#<package>#latest
```

To use another APT repository, add it with its trusted keyring first:

```sh
snowman channel install --keyring "$HOME/.config/keys/archive.gpg" \\
  https://packages.example.org/apt/stable
snowman env install stable#tool#1.2.3
```

Replace the example URL, keyring, and package with values from a repository you trust. The channel name is derived from the last path component of the repository URL (`stable` above).

### Profiles

A profile contains explicitly requested packages and their resolved dependencies. Profiles share the Store but keep separate package closures.

```sh
snowman profiles install work
snowman --profile work env install termux#eza#latest
snowman profiles use work
snowman profiles generations work
snowman profiles show work
snowman profiles rollback work 2
```

`profiles use` switches to an existing profile without upgrading it. `profiles default` changes the fallback profile; it does not switch the active one. `env update` upgrades a package everywhere in the store (every profile referencing it, plus store-only artifacts; frozen packages are skipped and reported), while `profiles update` reconciles a profile with its already pinned versions. `env freeze` pins a package version store-wide without removing it from any profile; `env frozen` lists all frozen packages.

Remove old generation history and reclaim unreferenced Store files with:

```sh
snowman profiles prune work 5
snowman store gc
```

`snowman profiles prune work 5 --gc` removes old generations and then runs the same store garbage collection as `store gc`.

### Compatibility and security

Snowman is **not a full `dpkg` replacement**. It supports common Debian package metadata and payload files, including packages that contain maintainer scripts or triggers. Like `nix profile install`, installs are declarative: Snowman never executes maintainer scripts (`preinst`, `postinst`, `prerm`, `postrm`) — it only unpacks the content-addressed store artifact and switches profile links. Declared maintainer scripts are recorded in package metadata and extracted into the store for transparency only, so packages that rely on maintainer scripts for functionality (creating users, registering alternatives, building caches) may not work fully. It does not provide complete `dpkg` behavior, conffile management, or full Multi-Arch semantics. Virtual-package `Provides` handling is name-based, not a complete implementation of Debian's versioned semantics.

Packages run with the permissions of the user who launches them. The Store and profiles are not a security sandbox.

### Commands and links

Run `snowman --help` or `snowman help GROUP` for the full command list.

- `env` — `install`, `remove`, `list`, `search`, `shellenv`, `info`, `show`, `files`, `owns`, `why`, `rdepends`, `freeze`, `unfreeze`, `frozen`, `update`
- `channel` — `install`, `remove`, `list`, `fetch`
- `profiles` — `list`, `install`, `default`, `remove`, `use`, `switch`, `generations`, `show`, `rollback`, `prune [--gc]`, `update`
- `store gc`, `system doctor|clean|self-update`, top-level `help`, `version`, `doctor`, `clean`, `self-update`, `shellenv`, `completion`

Full-word top-level shortcuts for `env` actions are accepted too (e.g. `snowman install termux#neofetch#latest` is the same as `snowman env install ...`). Since v1.3.12 there are **no one/two-letter aliases** (`i`, `r`, `u`, `l`, `s`, `f`, `uf`, `lf` were removed) — only full action words work.

**Deprecated (removal in the next major version):** the top-level `env` shortcuts (`install`, `remove`, `list`, …), bare `doctor`/`clean`/`self-update`/`shellenv`, and the duplicates `env show`/`env rdepends` still work but print a deprecation warning naming the canonical grouped form (`env install`, `system doctor`, `env info`, …) — please switch scripts to the grouped forms; the deprecated forms will be removed in the next major version.

Shell completions are available with `snowman completion bash|zsh|fish`. Supported read-only queries also accept `--json`.

**What's new in v1.5.0:** SPKG/2 package-format support alongside .deb (streaming zstd-tar converter, signed `index.json` channels via `channel install --format spkg`), default `snowpkg` channel seeded on fresh installs and migrated into existing ones, companion Go repacker in the snowpkg repo (built and published via GitHub Actions), self-update always ensures the latest release (full demo flow), `env list` is a store-wide inventory in white `name#version` lines. Details in the v1.5.0 release notes.

- [Architecture](docs/ARCHITECTURE.md)
- [Releases](https://github.com/oversonv/snowman/releases)
- [Issues](https://github.com/oversonv/snowman/issues)
- [MIT License](LICENSE)

---

<a id="русский"></a>
## 🇷🇺 Русский

Snowman устанавливает Debian-пакеты `.deb` в собственное хранилище Store, не регистрируя их в базе системного пакетного менеджера. Пакеты можно разделять по профилям, а команды активного профиля становятся доступны через `PATH`.

### Зачем нужен Snowman?

- **Профили:** отдельные наборы пакетов для разных задач.
- **Откат:** восстановление сохранённого состояния профиля без повторного скачивания пакетов, пока нужные файлы остаются в Store.
- **Проверка репозиториев:** проверка подписанных APT-метаданных и SHA-256 через `gpgv`.
- **Восстановление операций:** журналирование изменений для восстановления после прерванных транзакций.
- **Интеграция с Bionic:** публикация команд в `$PREFIX/bin` и чтение списка системных пакетов для разрешения зависимостей.

Snowman работает рядом с системным пакетным менеджером и не устанавливает, не удаляет и не обновляет системные пакеты.

### Установка

В релизе `v1.5.0` доступны бинарники:

| Бинарник | Платформа |
|---|---|
| `snowman-linux-amd64` | Linux x86_64 |
| `snowman-linux-arm64` | Linux ARM64 |
| `snowman-android-arm64` | Android / Bionic ARM64 |

Установка:

```sh
curl -fsSL https://raw.githubusercontent.com/oversonv/snowman/main/install.sh | sh
```

Установщику нужен `curl` или `wget`; он сверяет скачанный бинарник с `SHA256SUMS` релиза перед установкой.

Для проверки подписей APT нужен `gpgv`; для XZ-сжатых индексов и архивов пакетов — `xz`. В Bionic:

```sh
pkg install gpgv xz
```

### Быстрый старт

**Android/Termux** — канал `termux` (`https://packages-cf.termux.dev/apt/termux-main`, дистрибутив `stable`, компонент `main`, ключ `$PREFIX/share/termux-keyring`) настроен по умолчанию:

```sh
snowman env search neofetch
snowman env install termux#neofetch#latest
snowman env list
snowman system self-update
```

**Linux** — канал `debian` (`https://deb.debian.org/debian`, дистрибутив `stable`, компонент `main`, ключ `/usr/share/keyrings/debian-archive-keyring.gpg`) настроен по умолчанию:

```sh
snowman env search <package>
snowman env install debian#<package>#latest
```

Чтобы использовать другой APT-репозиторий, сначала добавьте его с доверенным ключом:

```sh
snowman channel install --keyring "$HOME/.config/keys/archive.gpg" \\
  https://packages.example.org/apt/stable
snowman env install stable#tool#1.2.3
```

Замените демонстрационные URL, ключ и имя пакета реальными данными доверенного репозитория. Имя канала определяется по последнему компоненту пути URL (`stable` в примере).

### Профили

Профиль хранит явно запрошенные пакеты и разрешённые для них зависимости. Профили используют общее хранилище Store, но имеют независимые наборы пакетов.

```sh
snowman profiles install work
snowman --profile work env install termux#eza#latest
snowman profiles use work
snowman profiles generations work
snowman profiles show work
snowman profiles rollback work 2
```

`profiles use` переключает профиль без обновления пакетов. `profiles default` меняет профиль по умолчанию, но не активный профиль. `env update` обновляет пакет везде в store (все профили, которые на него ссылаются, и store-only артефакты; замороженные пакеты пропускаются с явной пометкой), а `profiles update` приводит профиль в соответствие с уже закреплёнными версиями. `env freeze` пинит версию пакета глобально, не удаляя его из профилей; `env frozen` показывает все замороженные пакеты.

Удалить старую историю поколений и освободить место от неиспользуемых файлов Store можно так:

```sh
snowman profiles prune work 5
snowman store gc
```

`snowman profiles prune work 5 --gc` удаляет старые поколения и затем выполняет ту же сборку мусора Store, что и `store gc`.

### Совместимость и безопасность

Snowman — **не полноценная замена `dpkg`**. Он поддерживает распространённые поля метаданных Debian и файлы пакетов, в том числе пакеты с maintainer scripts и triggers. Как и `nix profile install`, установка декларативна: Snowman никогда не исполняет maintainer-скрипты (`preinst`, `postinst`, `prerm`, `postrm`) — он только распаковывает артефакт в content-addressed store и переключает ссылки профиля. Объявленные maintainer-скрипты лишь записываются в метаданные пакета и извлекаются в store для прозрачности, поэтому пакеты, полагающиеся на maintainer-скрипты для функциональности (создание пользователей, регистрация alternatives, сборка кэшей), могут работать не полностью. Полная совместимость с поведением `dpkg`, управление conffiles и полная поддержка Multi-Arch не реализованы. Обработка виртуальных пакетов через `Provides` ограничена именами и не реализует полностью версионную семантику Debian.

Пакеты запускаются с правами пользователя, который их запускает. Store и профили не являются песочницей.

### Команды и ссылки

Полный список команд: `snowman --help` или `snowman help GROUP`.

- `env` — `install`, `remove`, `list`, `search`, `shellenv`, `info`, `show`, `files`, `owns`, `why`, `rdepends`, `freeze`, `unfreeze`, `frozen`, `update`
- `channel` — `install`, `remove`, `list`, `fetch`
- `profiles` — `list`, `install`, `default`, `remove`, `use`, `switch`, `generations`, `show`, `rollback`, `prune [--gc]`, `update`
- `store gc`, `system doctor|clean|self-update`, верхний уровень: `help`, `version`, `doctor`, `clean`, `self-update`, `shellenv`, `completion`

Работают и полнословные сокращения верхнего уровня для действий `env` (например, `snowman install termux#neofetch#latest` — то же, что `snowman env install ...`). С версии 1.3.12 **одно- и двухбуквенных алиасов нет** (`i`, `r`, `u`, `l`, `s`, `f`, `uf`, `lf` удалены) — принимаются только полные слова действий.

**Устарело (удаление в следующей мажорной версии):** сокращения верхнего уровня для `env` (`install`, `remove`, `list`, …), голые `doctor`/`clean`/`self-update`/`shellenv` и дубли `env show`/`env rdepends` по-прежнему работают, но печатают предупреждение об устаревании с канонической групповой формой (`env install`, `system doctor`, `env info`, …) — перенесите скрипты на групповые формы; устаревшие формы будут удалены в следующей мажорной версии.

Генерация автодополнения: `snowman completion bash|zsh|fish`. Поддерживаемые read-only запросы также принимают `--json`.

**Что нового в 1.5.0:** поддержка формата пакетов SPKG/2 рядом с .deb (стриминговый zstd-tar конвертер, подписанные index.json каналы через `channel install --format spkg`), дефолтный канал snowpkg на свежих установках и миграция на существующих, сопутствующий Go-переупаковщик в репо snowpkg (сборка и публикация через GitHub Actions), self-update всегда ставит последнюю версию (полный демо-флоу), `env list` — инвентарь store белыми строками `name#version`. Подробности — в release notes v1.5.0.

- [Архитектура](docs/ARCHITECTURE.md)
- [Релизы](https://github.com/oversonv/snowman/releases)
- [Проблемы и предложения](https://github.com/oversonv/snowman/issues)
- [Лицензия MIT](LICENSE)
