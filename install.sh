#!/bin/sh
set -eu

REPOSITORY=${SNOWMAN_REPOSITORY:-oversonv/snowman}
HOME_DIR=${HOME:-/root}

fail() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

case "$(uname -s)" in
	Linux) ;;
	*) fail "unsupported operating system: $(uname -s)" ;;
esac

IS_ANDROID=false
if [ -n "${PREFIX:-}" ] && [ -f /system/bin/getprop ]; then
	IS_ANDROID=true
fi

MACHINE=$(uname -m)
if [ "$IS_ANDROID" = true ]; then
	case "$MACHINE" in
		aarch64|arm64) TARGET=snowman-android-arm64 ;;
		*) fail "unsupported Android architecture: $MACHINE" ;;
	esac
	DEFAULT_INSTALL_DIR=$PREFIX/bin
else
	case "$MACHINE" in
		aarch64|arm64) TARGET=snowman-linux-arm64 ;;
		x86_64|amd64) TARGET=snowman-linux-amd64 ;;
		i386|i486|i586|i686) TARGET=snowman-linux-386 ;;
		armv7l|armv6l) TARGET=snowman-linux-arm ;;
		*) fail "unsupported Linux architecture: $MACHINE" ;;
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

download() {
	if command -v curl >/dev/null 2>&1; then
		# https-only, including across redirects (SEC-05), so a redirect
		# can never downgrade the binary/checksum download to plaintext.
		curl --proto '=https' --proto-redir '=https' -fsSL "$1" -o "$2" || return 1
	else
		# busybox/GNU wget has no portable equivalent flag; the URL is
		# https and $VERSION is validated below. Keep this path unchanged.
		wget -q "$1" -O "$2" || return 1
	fi
}

VERSION=${SNOWMAN_VERSION:-}
if [ -z "$VERSION" ]; then
	FINAL=$(curl --proto '=https' --proto-redir '=https' -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/$REPOSITORY/releases/latest" 2>/dev/null || true)
	case "$FINAL" in
		*/releases/tag/*) VERSION=${FINAL##*/tag/} ;;
	esac
fi
[ -n "$VERSION" ] || fail "could not resolve latest snowman release"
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

mkdir -p "$INSTALL_DIR" || fail "cannot create install directory: $INSTALL_DIR"
TMP_DIR=$(mktemp -d "${TMPDIR:-/tmp}/snowman-install.XXXXXXXX") || fail "cannot create temporary directory"
trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

printf 'Installing snowman %s\n' "$VERSION"
download "https://github.com/$REPOSITORY/releases/download/$VERSION/$TARGET" "$TMP_DIR/$TARGET" || fail "download failed: $TARGET $VERSION"
download "https://github.com/$REPOSITORY/releases/download/$VERSION/SHA256SUMS" "$TMP_DIR/SHA256SUMS" || fail "checksum download failed"
(cd "$TMP_DIR" && grep " $TARGET\$" SHA256SUMS > sum.txt && sha256sum -c sum.txt > /dev/null) || fail "checksum verification failed"
chmod 755 "$TMP_DIR/$TARGET"
mv -f "$TMP_DIR/$TARGET" "$INSTALL_DIR/snowman" || fail "cannot install binary to $INSTALL_DIR"
printf 'Installed snowman %s to %s\n' "$VERSION" "$INSTALL_DIR/snowman"
case ":${PATH:-}:" in
	*":$INSTALL_DIR:"*) ;;
	*) printf 'Add %s to PATH\n' "$INSTALL_DIR" ;;
esac
