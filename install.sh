#!/bin/sh

set -eu

VERSION=${SNOWMAN_VERSION:-v1.0.0-beta.4}
REPOSITORY=${SNOWMAN_REPOSITORY:-oversonv/snowman}
HOME_DIR=${HOME:-/root}

fail() {
	printf 'snowman installer: %s\n' "$*" >&2
	exit 1
}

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
trap 'rm -rf "$TMP_DIR"' 0
trap 'exit 1' HUP INT TERM

printf 'Installing Snowman %s for %s...\n' "$VERSION" "$TARGET"

download() {
	if command -v curl >/dev/null 2>&1; then
		curl -fLsS "$URL" -o "$TMP"
	else
		wget -q "$URL" -O "$TMP"
	fi
}

if [ -t 1 ]; then
	download &
	DOWNLOAD_PID=$!
	INDEX=0
	while kill -0 "$DOWNLOAD_PID" 2>/dev/null; do
		case $((INDEX % 3)) in
			0) FRAME='|' ;;
			1) FRAME='/' ;;
			*) FRAME='-' ;;
		esac
		printf '\r  %s Downloading binary' "$FRAME" >&2
		INDEX=$((INDEX + 1))
		sleep 0.1
	done
	if wait "$DOWNLOAD_PID"; then
		printf '\r\033[2K' >&2
	else
		printf '\r\033[2K' >&2
		fail "download failed: $URL"
	fi
else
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

printf 'Installed to %s/snowman\n' "$INSTALL_DIR"
case ":${PATH:-}:" in
	*":$INSTALL_DIR:"*) ;;
	*) printf 'Add this directory to PATH: %s\n' "$INSTALL_DIR" ;;
esac
