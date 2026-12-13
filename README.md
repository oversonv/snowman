<p align="center">
  <img src="https://img.shields.io/badge/Snowman-1.3.1-7c3aed?style=for-the-badge" alt="Snowman 1.3.1">
  <img src="https://img.shields.io/badge/Go-1.20%2B-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.20 or newer">
  <a href="https://github.com/oversonv/snowman/actions/workflows/ci.yml"><img src="https://github.com/oversonv/snowman/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
</p>

<h1 align="center">❄️ Snowman</h1>

<p align="center">
  A profile-based Debian package manager for Linux and Android/Bionic.
</p>

<p align="center">
  <a href="#english">🇺🇸 English</a> · <a href="#русский">🇷🇺 Русский</a> ·
  <a href="https://github.com/oversonv/snowman/releases/tag/v1.3.1">Release v1.3.1</a>
</p>

---

<a id="english"></a>
## 🇺🇸 English

Snowman installs Debian `.deb` packages into its own Store instead of registering them in the host's package database. It keeps package environments in separate profiles and exposes commands from the active profile through your `PATH`.

### Why Snowman?

- **Profiles:** keep separate package sets for different tasks.
- **Rollback:** restore a saved profile generation without downloading packages again, as long as its Store artifacts are retained.
- **Verified repositories:** check signed APT metadata and SHA-256 hashes with `gpgv`.
- **Recoverable operations:** journal package changes so interrupted transactions can be recovered.
- **Bionic support:** publish commands in `$PREFIX/bin` and read installed host packages to satisfy dependencies.

Snowman works alongside the host package manager. It does not install, remove, or upgrade host packages.

### Install

The `v1.3.1` release provides:

| Binary | Platform |
|---|---|
| `snowman-linux-amd64` | Linux x86_64 |
| `snowman-linux-arm64` | Linux ARM64 |
| `snowman-android-arm64` | Android / Bionic ARM64 |

Install with:

```sh
curl -fsSL https://raw.githubusercontent.com/oversonv/snowman/main/install.sh | sh
```

The installer requires `curl` or `wget`. **It does not currently verify the downloaded binary against `SHA256SUMS`.** For manual verification, download the matching checksum file and run `sha256sum -c SHA256SUMS` in the directory containing all listed release binaries.

APT signature verification requires `gpgv`; XZ-compressed indexes or package archives require `xz`. On Bionic:

```sh
pkg install gpgv xz
```

### Quick start

**Android/Termux** — the `termux` channel (`https://packages-cf.termux.dev/apt/termux-main`, distribution `stable`, component `main`, keyring `$PREFIX/share/termux-keyring`) is configured by default:

```sh
snowman env search neofetch
snowman env install termux#neofetch#latest
snowman env list
snowman self-update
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
snowman profiles rollback work 2
```

`profiles use` switches to an existing profile without upgrading it. `profiles default` changes the fallback profile; it does not switch the active one. `env update` upgrades enabled packages, while `profiles update` reconciles a profile with its already pinned versions.

Remove old generation history and reclaim unreferenced Store files with:

```sh
snowman profiles prune work 5
snowman store gc
```

### Compatibility and security

Snowman is **not a full `dpkg` replacement**. It supports common Debian package metadata and payload files, including packages that contain maintainer scripts or triggers. Maintainer scripts (`preinst`, `postinst`, `prerm`, `postrm`) are executed inside the package prefix with `PREFIX` pointing at it; a failing script is reported as a warning and does not abort the install. In addition to `.deb` packages from APT repositories, Snowman reads SPKG/2 (`.spkg`) packages from a channel named `snowpkg`; SPKG support is an additional format and is not a default channel. It does not provide complete `dpkg` behavior, conffile management, or full Multi-Arch semantics. Virtual-package `Provides` handling is name-based, not a complete implementation of Debian's versioned semantics.

Packages run with the permissions of the user who launches them. The Store and profiles are not a security sandbox.

### Commands and links

Run `snowman --help` or `snowman help GROUP` for the full command list. Main groups: `env`, `channel`, `profiles`, and `store`. Shell completions are available with `snowman completion bash|zsh|fish`. Supported read-only queries also accept `--json`.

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

В релизе `v1.3.1` доступны бинарники:

| Бинарник | Платформа |
|---|---|
| `snowman-linux-amd64` | Linux x86_64 |
| `snowman-linux-arm64` | Linux ARM64 |
| `snowman-android-arm64` | Android / Bionic ARM64 |

Установка:

```sh
curl -fsSL https://raw.githubusercontent.com/oversonv/snowman/main/install.sh | sh
```

Установщику нужен `curl` или `wget`. **Сейчас он не сверяет скачанный бинарник с `SHA256SUMS`.** Для ручной проверки скачайте файл контрольных сумм и выполните `sha256sum -c SHA256SUMS` в каталоге со всеми перечисленными бинарниками релиза.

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
snowman self-update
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
snowman profiles rollback work 2
```

`profiles use` переключает профиль без обновления пакетов. `profiles default` меняет профиль по умолчанию, но не активный профиль. `env update` обновляет включённые пакеты, а `profiles update` приводит профиль в соответствие с уже закреплёнными версиями.

Удалить старую историю поколений и освободить место от неиспользуемых файлов Store можно так:

```sh
snowman profiles prune work 5
snowman store gc
```

### Совместимость и безопасность

Snowman — **не полноценная замена `dpkg`**. Он поддерживает распространённые поля метаданных Debian и файлы пакетов, в том числе пакеты с maintainer scripts и triggers. Maintainer-скрипты (`preinst`, `postinst`, `prerm`, `postrm`) исполняются внутри префикса пакета с `PREFIX` на него; упавший скрипт даёт предупреждение и не прерывает установку. Помимо пакетов `.deb` из APT-репозиториев Snowman читает пакеты SPKG/2 (`.spkg`) из канала с именем `snowpkg`; поддержка SPKG — дополнительный формат и не канал по умолчанию. Полная совместимость с поведением `dpkg`, управление conffiles и полная поддержка Multi-Arch не реализованы. Обработка виртуальных пакетов через `Provides` ограничена именами и не реализует полностью версионную семантику Debian.

Пакеты запускаются с правами пользователя, который их запускает. Store и профили не являются песочницей.

### Команды и ссылки

Полный список команд: `snowman --help` или `snowman help GROUP`. Основные группы: `env`, `channel`, `profiles` и `store`. Генерация автодополнения: `snowman completion bash|zsh|fish`. Поддерживаемые read-only запросы также принимают `--json`.

- [Архитектура](docs/ARCHITECTURE.md)
- [Релизы](https://github.com/oversonv/snowman/releases)
- [Проблемы и предложения](https://github.com/oversonv/snowman/issues)
- [Лицензия MIT](LICENSE)
