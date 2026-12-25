#!/bin/sh
set -eu

REPOSITORY=${SNOWMAN_REPOSITORY:-oversonv/snowman}
HOME_DIR=${HOME:-/root}

# --- Installer UI (ported from the demo installer prototype main.py) ---
# Unified with `snowman self-update` (internal/cli/installer_ui.go):
# same truecolor palette, braille spinner, shimmer sweep and step
# wording. Unlike the demo's fixed sleeps, the animator here runs in
# the background while the real phase runs in the foreground (shell
# globals preserved); the demo's two-cycle minimum is kept so fast
# phases still show the full animation once. --fast (or
# SNOWMAN_INSTALL_FAST=1) shortens the frame pause, as in the demo.
UI_WHITE='255;255;255'
UI_BLUE='138;178;204'
UI_GRAY='154;165;177'
UI_PAUSE=0.07
for _arg in "$@"; do
	[ "$_arg" = "--fast" ] && UI_PAUSE=0.02
done
[ -n "${SNOWMAN_INSTALL_FAST:-}" ] && UI_PAUSE=0.02
unset _arg
COLOR=false
if [ -t 1 ] && [ -z "${NO_COLOR+x}" ]; then
	COLOR=true
fi
# Error trees go to stderr: color only when stderr is a terminal (and
# NO_COLOR is unset), matching the Go console renderer's rule.
ERR_COLOR=false
if [ -t 2 ] && [ -z "${NO_COLOR+x}" ]; then
	ERR_COLOR=true
fi
ANIM_PID=""
ANIM_STOP=""
TMP_DIR=""
SHIMMER_LABEL=""
SHIMMER_WORD=""
CURRENT_STEP=""
CURRENT_WORD=""

paint() { # TEXT COLORSPEC (demo order)
	if [ "$COLOR" = true ]; then
		printf '\033[38;2;%sm%s\033[0m' "$2" "$1"
	else
		printf '%s' "$1"
	fi
}
draw() { printf '\r\033[K%s\033[0m' "$1"; }
finish() { printf '\r\033[K%s\033[0m\n' "$1"; }
show_cursor() {
	if [ "$COLOR" = true ]; then
		printf '\033[?25h'
	fi
}
hide_cursor() {
	if [ "$COLOR" = true ]; then
		printf '\033[?25l'
	fi
}

animator_stop() {
	if [ -n "$ANIM_PID" ]; then
		if [ -n "$ANIM_STOP" ]; then
			: >"$ANIM_STOP" 2>/dev/null
		fi
		wait "$ANIM_PID" 2>/dev/null
		ANIM_PID=""
		if [ -n "$ANIM_STOP" ]; then
			rm -f "$ANIM_STOP"
		fi
		ANIM_STOP=""
	fi
}
ui_abort() {
	animator_stop
	if [ "$COLOR" = true ]; then
		printf '\r\033[K'
	fi
	show_cursor
}
cleanup() {
	ui_abort
	if [ -n "$TMP_DIR" ]; then
		rm -rf "$TMP_DIR"
	fi
}
cancelled() {
	ui_abort
	printf '\r\033[K%s\n' "$(paint 'Cancelled.' "$UI_GRAY")"
	exit 130
}
trap cleanup EXIT
trap cancelled INT
trap 'exit 143' TERM
hide_cursor

step_begin() { # LABEL
	CURRENT_STEP=$1
	CURRENT_WORD=""
	[ "$COLOR" = true ] || return 0
	ANIM_STOP=$(mktemp "${TMPDIR:-/tmp}/snowman-anim.XXXXXX") || return 1
	rm -f "$ANIM_STOP"
	(
		_i=0
		while :; do
			for _f in ⠋ ⠙ ⠹ ⠸ ⠼ ⠴ ⠦ ⠧ ⠇ ⠏; do
				draw "$(paint "$_f" "$UI_GRAY") $(paint "$1" "$UI_WHITE")"
				sleep "$UI_PAUSE"
				_i=$((_i + 1))
			done
			[ "$_i" -ge 20 ] && [ -f "$ANIM_STOP" ] && break
		done
	) &
	ANIM_PID=$!
}
step_end() { # FINISHED_TEXT (already painted)
	if [ "$COLOR" = true ]; then
		animator_stop
		finish "$1"
	else
		printf '%s\n' "$1"
	fi
	CURRENT_STEP=""
	CURRENT_WORD=""
}

shimmer_begin() { # LABEL WORD
	CURRENT_STEP=$1
	CURRENT_WORD=$2
	SHIMMER_LABEL=$1
	SHIMMER_WORD=$2
	[ "$COLOR" = true ] || return 0
	ANIM_STOP=$(mktemp "${TMPDIR:-/tmp}/snowman-anim.XXXXXX") || return 1
	rm -f "$ANIM_STOP"
	(
		while :; do
			_pos=0
			while [ "$_pos" -lt ${#SHIMMER_WORD} ]; do
				_ch=$(printf '%s' "$SHIMMER_WORD" | cut -c $((_pos + 1)))
				_before=""
				[ "$_pos" -gt 0 ] && _before=$(printf '%s' "$SHIMMER_WORD" | cut -c "1-${_pos}")
				_after=$(printf '%s' "$SHIMMER_WORD" | cut -c $((_pos + 2))-)
				draw "$(paint "$SHIMMER_LABEL" "$UI_WHITE")$(paint "$_before" "$UI_BLUE")$(paint "$_ch" "$UI_WHITE")$(paint "$_after" "$UI_BLUE")"
				sleep "$UI_PAUSE"
				_pos=$((_pos + 1))
			done
			[ -f "$ANIM_STOP" ] && break
		done
	) &
	ANIM_PID=$!
}
shimmer_end() {
	if [ "$COLOR" = true ]; then
		animator_stop
		finish "$(paint "$SHIMMER_LABEL" "$UI_WHITE")$(paint "$SHIMMER_WORD" "$UI_BLUE")"
	else
		printf '%s%s\n' "$SHIMMER_LABEL" "$SHIMMER_WORD"
	fi
	CURRENT_STEP=""
	CURRENT_WORD=""
}

# render_error_tree prints a Go-CLI-style error tree (internal/console):
#   × Error – HEADLINE
#   ├─▶ CAUSE        (all but last chain element)
#   ╰─▶ CORRECTION   (last chain element)
# Colored on terminals: cyan bold (1;96) glyphs, blue bold (1;34)
# "Error" label, white (0;37) text — the Go renderer's exact codes.
# Plain glyphs without codes when stderr is not a tty or NO_COLOR set.
render_error_tree() { # HEADLINE CAUSE CORRECTION
	_headline=$1
	_cause=$2
	_correction=$3
	if [ "$ERR_COLOR" = true ]; then
		printf '\033[1;96m× \033[1;34mError – \033[0;37m%s\033[0m\n' "$_headline" >&2
	else
		printf '× Error – %s\n' "$_headline" >&2
	fi
	# Chain: cause (if any) then correction (if any); last gets ╰─▶.
	_chain_last=""
	[ -n "$_correction" ] && _chain_last="correction"
	[ -z "$_chain_last" ] && [ -n "$_cause" ] && _chain_last="cause"
	if [ -n "$_cause" ]; then
		if [ "$_chain_last" = "cause" ]; then _prefix='╰─▶ '; else _prefix='├─▶ '; fi
		if [ "$ERR_COLOR" = true ]; then
			printf '\033[1;96m%s\033[0;37m%s\033[0m\n' "$_prefix" "$_cause" >&2
		else
			printf '%s%s\n' "$_prefix" "$_cause" >&2
		fi
	fi
	if [ -n "$_correction" ]; then
		if [ "$ERR_COLOR" = true ]; then
			printf '\033[1;96m╰─▶ \033[0;37m%s\033[0m\n' "$_correction" >&2
		else
			printf '╰─▶ %s\n' "$_correction" >&2
		fi
	fi
}

# emit_failure prints the in-flight step's ✗ finish line (once, then
# clears CURRENT_STEP/CURRENT_WORD so the EXIT-trap cleanup cannot
# reprint it) followed by the error tree. A trailing "(cause)" in the
# message becomes the tree's cause element; the optional second
# argument becomes the correction element. It does not exit; fail and
# fail_hint wrap it (ordering matters on a merged terminal).
emit_failure() { # MESSAGE [CORRECTION]
	ui_abort
	if [ -n "$CURRENT_STEP" ]; then
		if [ "$COLOR" = true ]; then
			finish "$(paint '✗ ' "$UI_GRAY")$(paint "$CURRENT_STEP" "$UI_WHITE")$(paint "$CURRENT_WORD" "$UI_GRAY")"
		else
			printf '✗ %s%s\n' "$CURRENT_STEP" "$CURRENT_WORD"
		fi
		CURRENT_STEP=""
		CURRENT_WORD=""
	fi
	_headline=$1
	_cause=""
	case "$_headline" in
		*" ("*")")
			_cause=${_headline##* (}
			_cause=${_cause%)}
			_headline=${_headline% (*}
			;;
	esac
	render_error_tree "$_headline" "$_cause" "${2:-}"
}

fail() {
	emit_failure "$*"
	exit 1
}

fail_hint() { # MESSAGE HINT
	emit_failure "$1" "$2"
	exit 1
}

step_begin "Checking your linux"
case "$(uname -s)" in
	Linux) ;;
	*) fail "unsupported operating system: $(uname -s) (supported: Linux; assets: snowman-linux-amd64, snowman-linux-arm64, snowman-android-arm64)" ;;
esac

IS_ANDROID=false
if [ -n "${PREFIX:-}" ] && [ -f /system/bin/getprop ]; then
	IS_ANDROID=true
fi

MACHINE=$(uname -m)
if [ "$IS_ANDROID" = true ]; then
	case "$MACHINE" in
		aarch64|arm64) TARGET=snowman-android-arm64 ;;
		# INT-14 residual: no android/amd64 asset is published. It cannot
		# reuse release.yml's CGO_ENABLED=0 pattern (android/amd64 requires
		# external cgo linking), and the linux/amd64 binary is not a
		# substitute (it reports GOOS=linux, breaking Android path/arch
		# detection). Fail honestly instead of downloading the wrong binary.
		x86_64|amd64) fail "unsupported Android architecture: $MACHINE (no android/amd64 asset is published; supported: aarch64/arm64 -> snowman-android-arm64 — use an ARM64 emulator/image or a physical ARM64 device)" ;;
		*) fail "unsupported Android architecture: $MACHINE (supported: aarch64/arm64 -> snowman-android-arm64)" ;;
	esac
	DEFAULT_INSTALL_DIR=$PREFIX/bin
else
	# Only targets built by .github/workflows/release.yml may be offered;
	# anything else (e.g. linux-386, linux-arm) would guarantee a 404.
	case "$MACHINE" in
		aarch64|arm64) TARGET=snowman-linux-arm64 ;;
		x86_64|amd64) TARGET=snowman-linux-amd64 ;;
		*) fail "unsupported Linux architecture: $MACHINE (supported: x86_64/amd64 -> snowman-linux-amd64, aarch64/arm64 -> snowman-linux-arm64)" ;;
	esac
	if [ "$(id -u)" -eq 0 ] && [ -w /usr/local/bin ]; then
		DEFAULT_INSTALL_DIR=/usr/local/bin
	else
		DEFAULT_INSTALL_DIR=$HOME_DIR/.local/bin
	fi
fi
INSTALL_DIR=${SNOWMAN_INSTALL_DIR:-$DEFAULT_INSTALL_DIR}

if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
	fail "curl or wget is required"
fi
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required"
command -v awk >/dev/null 2>&1 || fail "awk is required"

# One download attempt. Retries/timeouts (PERF-13): mobile connections
# here repeatedly abort mid-transfer, so a single attempt failing must
# not fail the install. curl gets native bounds safe on any curl >= 7.x:
# --connect-timeout 15 caps a dead connect, --max-time 600 caps one
# attempt (ample for the multi-MB binary even on a slow link, unlike a
# short cap that would kill legitimate slow transfers), and
# --speed-time/--speed-limit abort a stalled transfer (<1 KiB/s averaged
# over 30s) instead of hanging until --max-time. --retry covers curl's
# own transient errors; the shell loop in download() below is the
# portable outer retry that also covers wget.
# Resume (curl -C -) is deliberately not used: the GitHub asset CDN has
# refused range requests (curl error 33) on this network, so resuming
# can turn a recoverable failure into a hard one. Each attempt starts
# fresh and the SHA256SUMS check below remains the integrity gate.
download_once() {
	if command -v curl >/dev/null 2>&1; then
		# https-only, including across redirects (SEC-05), so a redirect
		# can never downgrade the binary/checksum download to plaintext.
		curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 --retry-delay 2 --connect-timeout 15 --max-time 600 --speed-time 30 --speed-limit 1024 "$1" -o "$2" 2>/dev/null || return 1
	else
		# busybox/GNU wget has no portable -t/-T equivalent (BusyBox
		# support varies by build), so do not rely on wget flags: the
		# shell loop retries the whole download, and timeout(1) — when
		# present (coreutils/BusyBox) — bounds each attempt the same
		# way curl's --max-time does. The URL is https and $VERSION is
		# validated below.
		if command -v timeout >/dev/null 2>&1; then
			timeout 600 wget -q "$1" -O "$2" || return 1
		else
			wget -q "$1" -O "$2" || return 1
		fi
	fi
}

download() {
	# 4 attempts with 1s/2s/4s backoff (7s total): enough to ride out
	# the repeated mid-transfer aborts seen on flaky mobile networks
	# without making a genuinely dead network wait minutes. The
	# partial file is discarded before each attempt, and callers only
	# install from $TMP_DIR after checksum verification, so a failed
	# download never touches the destination.
	attempt=1
	delay=1
	while [ "$attempt" -le 4 ]; do
		rm -f "$2"
		if download_once "$1" "$2"; then
			return 0
		fi
		[ "$attempt" -eq 4 ] && break
		sleep "$delay"
		delay=$((delay * 2))
		attempt=$((attempt + 1))
	done
	return 1
}

resolve_latest_version() {
	if command -v curl >/dev/null 2>&1; then
		# Bounded probe (PERF-13): headers-only, so 30s max-time is ample
		# and --retry rides out a transient failure of the redirect.
		FINAL=$(curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 --retry-delay 2 --connect-timeout 15 --max-time 30 -o /dev/null -w '%{url_effective}' "https://github.com/$REPOSITORY/releases/latest" 2>/dev/null || true)
		case "$FINAL" in
			*/releases/tag/*) printf '%s\n' "${FINAL##*/tag/}"; return 0 ;;
		esac
		return 1
	fi
	# wget-only: GNU wget (and recent BusyBox) can report the redirect
	# target via --spider/--server-response; take the last Location header.
	HEADERS=$(wget --spider --server-response "https://github.com/$REPOSITORY/releases/latest" 2>&1 || true)
	FINAL=$(printf '%s\n' "$HEADERS" | sed -n 's/^[[:space:]]*[Ll]ocation:[[:space:]]*//p' | sed 's/\r$//' | tail -n 1)
	case "$FINAL" in
		"https://github.com/$REPOSITORY/releases/tag/"*)
			printf '%s\n' "${FINAL##*/tag/}"; return 0 ;;
	esac
	# Fallback for wgets without --server-response (older BusyBox): the
	# GitHub API over https, fetched to stdout (-qO- works on GNU+BusyBox).
	# The result still passes the $VERSION validation below (SEC-05).
	API_JSON=$(wget -qO- "https://api.github.com/repos/$REPOSITORY/releases/latest" 2>/dev/null || true)
	printf '%s\n' "$API_JSON" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1
}

VERSION=${SNOWMAN_VERSION:-}
if [ -z "$VERSION" ]; then
	VERSION=$(resolve_latest_version || true)
fi
[ -n "$VERSION" ] || fail_hint "Could not check for updates. (no version could be resolved from github.com)" "check your internet connection, then try again, or set SNOWMAN_VERSION=vX.Y.Z to skip the check"
case "$VERSION" in
	v*) ;;
	*) VERSION=v$VERSION ;;
esac
# $VERSION becomes a URL path segment below; reject anything outside the
# release-tag character set (no '/', '?', '%', whitespace, ...) so a crafted
# redirect target or SNOWMAN_VERSION cannot change the fetched path (SEC-05).
case "$VERSION" in
	*[!0-9A-Za-z.+-]*)
		fail "invalid snowman version: $VERSION" ;;
esac
case "$VERSION" in
	v[0-9]*.[0-9]*.[0-9]*) ;;
	*) fail "invalid snowman version: $VERSION" ;;
esac

step_end "$(paint 'Checking your linux' "$UI_WHITE")"
printf '%s %s\n' "$(paint 'Version:' "$UI_BLUE")" "$VERSION"

mkdir -p "$INSTALL_DIR" || fail "cannot create install directory: $INSTALL_DIR"
TMP_DIR=$(mktemp -d "${TMPDIR:-/tmp}/snowman-install.XXXXXXXX") || fail "cannot create temporary directory"

step_begin "Downloading Snowman"
# Sequential by design (PERF-13): the binary dominates transfer time;
# SHA256SUMS is three lines (~300B), so fetching it in parallel via
# POSIX background jobs would save milliseconds while complicating
# error handling (wait status per job) for no real gain.
download "https://github.com/$REPOSITORY/releases/download/$VERSION/$TARGET" "$TMP_DIR/$TARGET" || fail_hint "Could not download the update. ($TARGET $VERSION)" "check your internet connection, then try again"
download "https://github.com/$REPOSITORY/releases/download/$VERSION/SHA256SUMS" "$TMP_DIR/SHA256SUMS" || fail_hint "Could not download SHA256SUMS. ($VERSION)" "check your internet connection, then try again"
step_end "$(paint 'Downloading Snowman' "$UI_WHITE")"

shimmer_begin "Installing " "Snowman"
# INT-14 residual: release.yml generates SHA256SUMS via `sha256sum` on
# ubuntu (text mode, bare names, LF), but normalize field 2 anyway so a
# regenerated file ("hash *name", "hash  ./name", CRLF) still verifies.
# Exactly one matching line is required; the hash is re-emitted in
# canonical form for `sha256sum -c`.
(cd "$TMP_DIR" && awk -v target="$TARGET" '
	NF >= 2 {
		name = $2
		if (substr(name, length(name)) == "\r") name = substr(name, 1, length(name) - 1)
		sub(/^\*/, "", name); sub(/^\.\//, "", name); sub(/^\*/, "", name)
		if (name == target) { hash = $1; count++ }
	}
	END { if ((count + 0) != 1) exit 1; printf "%s  %s\n", hash, target }
' SHA256SUMS > sum.txt && sha256sum -c sum.txt >/dev/null 2>/dev/null) || fail_hint "The downloaded file failed its integrity check. ($TARGET $VERSION)" "the download may have been corrupted; try again"
chmod 755 "$TMP_DIR/$TARGET"
mv -f "$TMP_DIR/$TARGET" "$INSTALL_DIR/snowman" || fail "cannot install binary to $INSTALL_DIR"
shimmer_end

step_begin "Installing Snowpkg keyring"
if [ "$IS_ANDROID" = true ]; then
	KEYRING_DIR=$PREFIX/share/snowman
else
	KEYRING_DIR=$HOME_DIR/.local/share/snowman
fi
if mkdir -p "$KEYRING_DIR" &&
	download "https://oversonv.github.io/snowpkg/snowpkg.gpg" "$TMP_DIR/snowpkg.gpg" &&
	[ -s "$TMP_DIR/snowpkg.gpg" ] &&
	chmod 644 "$TMP_DIR/snowpkg.gpg" &&
	mv -f "$TMP_DIR/snowpkg.gpg" "$KEYRING_DIR/snowpkg.gpg"; then
	step_end "$(paint 'Snowpkg keyring is installed' "$UI_WHITE")"
else
	step_end "$(paint 'Warning: Snowpkg keyring could not be installed; spkg signature verification may fail' "$UI_GRAY")"
fi

step_begin "Preparation of Snowman catalogs"
# Single catalog mechanism: invoke the just-installed binary by its
# absolute, symlink-resolved path (never a hardcoded location). If it
# cannot run or cannot create the catalogs, fail honestly: nonzero
# exit, no "ready" line, animator stopped and cursor restored by
# fail(); the installed binary stays in place so the user can retry
# with: snowman env catalogs
INSTALL_BIN_DIR=$(CDPATH= cd -- "$INSTALL_DIR" && pwd -P) || fail "cannot resolve install directory: $INSTALL_DIR"
if "$INSTALL_BIN_DIR/snowman" env catalogs --json >/dev/null 2>"$TMP_DIR/catalogs.err"; then
	step_end "$(paint 'Catalogs Snowman are built' "$UI_WHITE")"
elif grep -q "Unknown subcommand" "$TMP_DIR/catalogs.err" 2>/dev/null; then
	# Release skew: install.sh tracks main, the downloaded binary is
	# the latest release, which may predate `env catalogs`. The single
	# creation mechanism lives in the binary, so do not fake catalogs
	# here — warn and let first use create them (bootstrap ensures
	# the core dirs on any command). Once a release containing
	# `env catalogs` is published this branch is dead.
	animator_stop
	if [ "$COLOR" = true ]; then
		finish "$(paint "Warning: installed binary predates 'env catalogs'; catalogs will be created on first use" "$UI_GRAY")"
	else
		printf '%s\n' "$(paint "Warning: installed binary predates 'env catalogs'; catalogs will be created on first use" "$UI_GRAY")"
	fi
else
	fail "cannot create snowman catalogs (retry with: $INSTALL_BIN_DIR/snowman env catalogs)"
fi
show_cursor
printf '%s%s%s\n' "$(paint 'Snowman is ready' "$UI_WHITE")" "$(paint ' — run ' "$UI_GRAY")" "$(paint 'snowman --help' "$UI_BLUE")"
case ":${PATH:-}:" in
	*":$INSTALL_DIR:"*) ;;
	*) printf 'Add %s to PATH\n' "$INSTALL_DIR" ;;
esac
