#!/bin/sh
# QUAL-07: fail fast if code references standard-library packages/symbols
# introduced after Go 1.20 (the floor declared in go.mod).
#
# Why this exists: building with a newer local toolchain does not reject
# newer stdlib symbols (only the CI 1.20.x leg does, late), and the `vet`
# stdversion analyzer deliberately skips modules below go1.21, so it cannot
# defend a 1.20 floor. Language features (min/max/clear builtins,
# range-over-int/func) need no grep: the compiler rejects them under
# `-lang=go1.20` from go.mod on any toolchain.
#
# This check is intentionally heuristic: it covers the known post-1.20
# packages (1.21+) and common post-1.20 symbols. It is NOT exhaustive --
# the authoritative floor check remains compiling with Go 1.20.x in CI
# (test/race/build/release jobs). Symbols that are Go 1.20 or older are
# deliberately not flagged, e.g. errors.Join, crypto/ecdh,
# strings.CutPrefix/Clone, bytes.Clone (all 1.20).
#
# Usage: scripts/check-go120-floor.sh   (or: make floor-check)
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(CDPATH= cd -- "$script_dir/.." && pwd)
cd "$root"

fail() {
	echo "check-go120-floor: $*" >&2
	exit 1
}

# If the floor is ever raised deliberately, this script must be updated in
# the same change -- fail loudly instead of silently checking the wrong floor.
go_directive=$(awk '$1 == "go" { print $2; exit }' go.mod)
[ -n "$go_directive" ] || fail "no 'go' directive found in go.mod"
[ "$go_directive" = "1.20" ] || fail "go.mod declares go $go_directive, but this script guards the 1.20 floor; update scripts/check-go120-floor.sh (and the CI 1.20.x pins) in the same change that raises the floor"

if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
	# --cached --others: include not-yet-committed files, which is exactly
	# the local case this guard exists for.
	files=$(git ls-files --cached --others --exclude-standard '*.go')
else
	files=$(find . -name '*.go' -not -path './vendor/*')
fi
[ -n "$files" ] || fail "no .go files found under $root"

# Post-1.20 (1.21+) standard-library packages, quoted as they appear in imports:
#   slices, maps, cmp, log/slog (1.21); math/rand/v2, structs (1.22);
#   iter, unique (1.23); weak, crypto/mlkem (1.24); testing/synctest (1.24 experimental).
pkg_pattern='"(slices|maps|cmp|log/slog|math/rand/v2|structs|iter|unique|weak|crypto/mlkem|testing/synctest)"'
# Qualified selectors of those packages (import aliased or not).
sel_pattern='(^|[^A-Za-z0-9_])(slices|maps|cmp|slog)\.'
# Common post-1.20 symbols in older packages:
#   sync.OnceFunc/OnceValue/OnceValues, context.AfterFunc/WithTimeoutCause (1.21);
#   os.CopyFS, os.Root (1.23/1.24).
sym_pattern='sync\.(OnceFunc|OnceValue|OnceValues)|context\.(AfterFunc|WithTimeoutCause)|os\.(CopyFS|Root)'

# Full-line comments are excluded (e.g. prose mentioning "maps."); inline
# trailing comments after code still match on their code part.
hits=$(printf '%s\n' "$files" | while IFS= read -r f; do
	grep -vE '^[[:space:]]*//' "$f" | grep -nE "$pkg_pattern|$sel_pattern|$sym_pattern" | sed "s|^|$f:|"
done || true)

if [ -n "$hits" ]; then
	echo "check-go120-floor: post-Go-1.20 standard-library references found:" >&2
	echo "$hits" >&2
	fail "go.mod declares go 1.20; replace the references above with 1.20-compatible code (see QUAL-07 in .audit/quality/FINDINGS.md if auditing)"
fi

echo "check-go120-floor: OK (go 1.20 floor; no post-1.20 packages/symbols in $(printf '%s\n' "$files" | wc -l | tr -d ' ') .go files)"
