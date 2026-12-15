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

resolve_latest_version() {
	if command -v curl >/dev/null 2>&1; then
		FINAL=$(curl --proto '=https' --proto-redir '=https' -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/$REPOSITORY/releases/latest" 2>/dev/null || true)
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
[ -n "$VERSION" ] || fail "could not resolve latest snowman release (install curl, or set SNOWMAN_VERSION=vX.Y.Z)"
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
' SHA256SUMS > sum.txt && sha256sum -c sum.txt > /dev/null) || fail "checksum verification failed"
chmod 755 "$TMP_DIR/$TARGET"
mv -f "$TMP_DIR/$TARGET" "$INSTALL_DIR/snowman" || fail "cannot install binary to $INSTALL_DIR"
printf 'Installed snowman %s to %s\n' "$VERSION" "$INSTALL_DIR/snowman"
case ":${PATH:-}:" in
	*":$INSTALL_DIR:"*) ;;
	*) printf 'Add %s to PATH\n' "$INSTALL_DIR" ;;
esac
