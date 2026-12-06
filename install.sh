#!/bin/sh

set -eu

VERSION=${SNOWMAN_VERSION:-v1.0.1}
REPOSITORY=${SNOWMAN_REPOSITORY:-oversonv/snowman}
HOME_DIR=${HOME:-/root}

fail() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

if [ -t 2 ]; then
	ESC=$(printf '\033')
	BOLD="${ESC}[1m"
	DIM="${ESC}[2m"
	CYAN="${ESC}[36m"
	GREEN="${ESC}[32m"
	YELLOW="${ESC}[33m"
	RESET="${ESC}[0m"
	CLEAR=$(printf '\033[2K\r')
	HIDE_CURSOR="${ESC}[?25l"
	SHOW_CURSOR="${ESC}[?25h"
else
	BOLD=''
	DIM=''
	CYAN=''
	GREEN=''
	YELLOW=''
	RESET=''
	CLEAR=''
	HIDE_CURSOR=''
	SHOW_CURSOR=''
fi

TMP_DIR=''
DOWNLOAD_PID=''
cleanup() {
	if [ -n "$DOWNLOAD_PID" ]; then
		kill "$DOWNLOAD_PID" 2>/dev/null || true
		wait "$DOWNLOAD_PID" 2>/dev/null || true
	fi
	if [ -n "$TMP_DIR" ]; then
		rm -rf "$TMP_DIR"
	fi
	printf '%s%s' "$CLEAR" "$SHOW_CURSOR" >&2
}
trap cleanup 0
trap 'exit 1' HUP INT TERM

can_write_to() {
	directory=$1
	probe=$directory/.snowman-write-test-$$
	if (set -C; : > "$probe") 2>/dev/null; then
		rm -f "$probe"
		return 0
	fi
	return 1
}

SYSTEM_NAME=$(uname -s)
case "$SYSTEM_NAME" in
	Linux) ;;
	*) fail "unsupported operating system: $SYSTEM_NAME" ;;
esac

IS_ANDROID=false
if [ -n "${PREFIX:-}" ] && [ -d "$PREFIX" ] && { [ -x /system/bin/getprop ] || [ "$(uname -o 2>/dev/null || true)" = Android ]; }; then
	IS_ANDROID=true
fi

MACHINE=$(uname -m)
if [ "$IS_ANDROID" = true ]; then
	case "$MACHINE" in
		aarch64|arm64) TARGET=snowman-android-arm64 ;;
		*) fail "unsupported Android architecture: $MACHINE; Android builds support ARM64 only" ;;
	esac
	DEFAULT_INSTALL_DIR=$PREFIX/bin
	PLATFORM=Android/$MACHINE
else
	case "$MACHINE" in
		aarch64|arm64) TARGET=snowman-linux-arm64 ;;
		x86_64|amd64) TARGET=snowman-linux-amd64 ;;
		*) fail "unsupported Linux architecture: $MACHINE; supported architectures are ARM64 and x86_64" ;;
	esac
	if [ "$(id -u)" -eq 0 ] && can_write_to / && can_write_to /bin; then
		DEFAULT_INSTALL_DIR=/bin
	else
		DEFAULT_INSTALL_DIR=$HOME_DIR/.local/bin
	fi
	PLATFORM=Linux/$MACHINE
fi

INSTALL_DIR=${SNOWMAN_INSTALL_DIR:-$DEFAULT_INSTALL_DIR}
BASE_URL=${SNOWMAN_RELEASE_BASE_URL:-https://github.com/$REPOSITORY/releases/download/$VERSION}
URL=$BASE_URL/$TARGET

if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
	fail "curl or wget is required to download the binary"
fi

if ! mkdir -p "$INSTALL_DIR"; then
	if [ "$IS_ANDROID" = false ] && [ "$(id -u)" -eq 0 ] && [ -z "${SNOWMAN_INSTALL_DIR:-}" ]; then
		INSTALL_DIR=$HOME_DIR/.local/bin
		mkdir -p "$INSTALL_DIR" || fail "cannot create install directory: $INSTALL_DIR"
	else
		fail "cannot create install directory: $INSTALL_DIR"
	fi
fi
WRITE_TEST=$INSTALL_DIR/.snowman-write-test-$$
if ! (set -C; : > "$WRITE_TEST") 2>/dev/null; then
	if [ "$IS_ANDROID" = false ] && [ "$(id -u)" -eq 0 ] && [ -z "${SNOWMAN_INSTALL_DIR:-}" ] && [ "$INSTALL_DIR" = /bin ]; then
		INSTALL_DIR=$HOME_DIR/.local/bin
		mkdir -p "$INSTALL_DIR" || fail "cannot create install directory: $INSTALL_DIR"
	else
		fail "cannot write to install directory: $INSTALL_DIR"
	fi
else
	rm -f "$WRITE_TEST"
fi

umask 077
TMP_DIR=$(mktemp -d "${TMPDIR:-/tmp}/snowman-install.XXXXXXXX") || fail "cannot create a private temporary directory"
TMP=$TMP_DIR/$TARGET

printf '%s❄ Snowman %s%s\n' "$BOLD" "$VERSION" "$RESET" >&2
printf '%s%s · %s%s\n\n' "$DIM" "$PLATFORM" "$INSTALL_DIR" "$RESET" >&2

download() {
	if command -v curl >/dev/null 2>&1; then
		curl -fLsS "$URL" -o "$TMP"
	else
		wget -q "$URL" -O "$TMP"
	fi
}

if [ -t 2 ]; then
	printf '%s' "$HIDE_CURSOR" >&2
	download &
	DOWNLOAD_PID=$!
	INDEX=0
	while kill -0 "$DOWNLOAD_PID" 2>/dev/null; do
		case $((INDEX % 10)) in
			0) FRAME='⠋' ;;
			1) FRAME='⠙' ;;
			2) FRAME='⠹' ;;
			3) FRAME='⠸' ;;
			4) FRAME='⠼' ;;
			5) FRAME='⠴' ;;
			6) FRAME='⠦' ;;
			7) FRAME='⠧' ;;
			8) FRAME='⠇' ;;
			*) FRAME='⠏' ;;
		esac
		printf '%s%s%s%s Downloading %s' "$CLEAR" "$CYAN" "$FRAME" "$RESET" "$TARGET" >&2
		INDEX=$((INDEX + 1))
		sleep 0.1
	done
	if wait "$DOWNLOAD_PID"; then
		DOWNLOAD_PID=''
		printf '%s%s✓%s Downloaded %s\n' "$CLEAR" "$GREEN" "$RESET" "$TARGET" >&2
	else
		DOWNLOAD_PID=''
		printf '%s' "$CLEAR" >&2
		fail "download failed: $URL"
	fi
	printf '%s' "$SHOW_CURSOR" >&2
else
	printf 'Downloading %s\n' "$TARGET" >&2
	download || fail "download failed: $URL"
fi

[ -s "$TMP" ] || fail "downloaded file is empty"
chmod 755 "$TMP" || fail "cannot make downloaded binary executable"
mv -f "$TMP" "$INSTALL_DIR/snowman" || fail "cannot install binary to $INSTALL_DIR"

if [ "$IS_ANDROID" = false ] && [ "$(id -u)" -eq 0 ]; then
	OLD_BINARY=$HOME_DIR/.local/bin/snowman
	if [ "$OLD_BINARY" != "$INSTALL_DIR/snowman" ] && [ -x "$OLD_BINARY" ]; then
		if OLD_VERSION=$("$OLD_BINARY" --version 2>/dev/null); then
			case "$OLD_VERSION" in
				snowman\ *) rm -f "$OLD_BINARY" ;;
			esac
		fi
	fi
fi

printf '%s✓%s Installed to %s\n' "$GREEN" "$RESET" "$INSTALL_DIR/snowman" >&2
case ":${PATH:-}:" in
	*":$INSTALL_DIR:"*) ;;
	*) printf '%s!%s Add %s to PATH\n' "$YELLOW" "$RESET" "$INSTALL_DIR" >&2 ;;
esac
