#!/bin/sh
# QUAL-06: fail fast if the release tag, embedded version, README badge,
# or release-notes file disagree. Run locally or from release.yml.
#
# Usage: scripts/check-release-version.sh [vX.Y.Z]
# Tag source (first non-empty wins): $1, SNOWMAN_RELEASE_TAG, GITHUB_REF_NAME.
# Without a tag: only snowman.json vs README badge is checked.
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(CDPATH= cd -- "$script_dir/.." && pwd)
meta="$root/internal/cli/snowman.json"
readme="$root/README.md"

fail() {
	echo "check-release-version: $*" >&2
	exit 1
}

[ -f "$meta" ] || fail "missing $meta"
[ -f "$readme" ] || fail "missing $readme"

json_version=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["version"])' "$meta" 2>/dev/null) || json_version=$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$meta" | head -n 1)
[ -n "$json_version" ] || fail "could not extract \"version\" from $meta"

tag=${1:-${SNOWMAN_RELEASE_TAG:-${GITHUB_REF_NAME:-}}}
tag_version=${tag#v}
if [ -n "$tag_version" ]; then
	case "$tag_version" in
	*[!0-9A-Za-z.+-]*|'') fail "invalid release tag '$tag' (expected vX.Y.Z)" ;;
	esac
	if [ "$tag_version" != "$json_version" ]; then
		fail "tag $tag (version $tag_version) != internal/cli/snowman.json version $json_version; bump snowman.json (and internal/cli/cli_usage_test.go expectations) to match the tag before releasing"
	fi
fi

# README shield badge, e.g. badge/Snowman-1.3.12-7c3aed... (fixed-string, so
# historical "What's new in vX" mentions elsewhere are not enforced).
grep -qF "Snowman-$json_version-" "$readme" || fail "README.md badge does not mention version $json_version (expected 'Snowman-$json_version-' in the shields.io badge URL); update the badge in README.md"
grep -qF "releases/tag/v$json_version" "$readme" || fail "README.md release link does not mention v$json_version (expected 'releases/tag/v$json_version'); update the release link in README.md"

# Version metadata wire key must be "date" (text label is "date:"; a
# stray "data" key reintroduces the data/date split C1 fixed).
grep -q '"date"[[:space:]]*:' "$meta" || fail "internal/cli/snowman.json missing \"date\" key; version JSON must use \"date\" (matching the date: text label)"
if grep -q '"data"[[:space:]]*:' "$meta"; then
	fail "internal/cli/snowman.json still contains the stale \"data\" key; rename it to \"date\""
fi

if [ -n "$tag_version" ]; then
	notes="$root/releases/$tag_version.md"
	[ -f "$notes" ] || fail "missing release notes $notes (gh release create --notes-file would fail at the publish step, after the builds)"
fi

if [ -n "$tag_version" ]; then
	echo "check-release-version: OK tag=$tag snowman.json=$json_version README badge matches, $notes present"
else
	echo "check-release-version: OK snowman.json=$json_version README badge matches (no tag supplied; tag/notes-file checks skipped)"
fi
