#!/usr/bin/env bash
#
# readme-scripts-exist.sh — every script the README names is in this
# repository.
#
# The README told a host to run a build script that no commit holds, so the
# documented way to embed the library could not be followed (#213). A path in
# prose is checked by nothing else: it goes on reading well after the file is
# gone, or when it was never there.
#
# WHAT COUNTS AS A NAME: a path that starts at `scripts/`, with or without a
# leading `./`. A longer path (`../elsewhere/scripts/x.sh`, a URL) is another
# tree's, and a pattern (`scripts/*.sh`) names no one file.
#
# THE SIBLING'S SCRIPTS ARE NOT OURS. The README also describes scripts that
# run in place from ../rust-fs-core. A paragraph that names that path may name
# them; it is the only exemption, and it reaches no further than the paragraph.
#
#   bash scripts/tests/readme-scripts-exist.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

EXPECTED_CHECKS=4
checks=0
fails=0

ok()   { checks=$((checks + 1)); }
fail() { checks=$((checks + 1)); fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"
         [ $# -gt 1 ] && printf '%s\n' "$2"; }

# Every script path <file> names as this repository's, one a line.
named() {
    awk 'BEGIN { RS = "" }
         index($0, "../rust-fs-core") { next }
         {
             rest = $0
             while (match(rest, /[A-Za-z0-9_.\/-]*scripts\/[A-Za-z0-9_.*<>{}\/-]*/)) {
                 name = substr(rest, RSTART, RLENGTH)
                 rest = substr(rest, RSTART + RLENGTH)
                 sub(/^\.\//, "", name)
                 sub(/[.\/]+$/, "", name)
                 if (name ~ /^scripts\// && name !~ /[*<>{}]/) print name
             }
         }' "$1" | sort -u
}

# The names in <root>/README.md that no tracked file or directory answers to.
missing() {
    named "$1/README.md" | while IFS= read -r name; do
        [ -n "$(git -C "$1" ls-files -- "$name")" ] || printf '%s\n' "$name"
    done
}

sandbox="$(mktemp -d)"
trap 'rm -rf "$sandbox"' EXIT

# --- 1. The scan finds what it should, and refuses only what is absent. ----
git -C "$sandbox" init -q
mkdir -p "$sandbox/scripts/tests"
touch "$sandbox/scripts/here.sh" "$sandbox/scripts/tests/guard.sh" \
      "$sandbox/scripts/untracked.sh"
cat > "$sandbox/README.md" <<'EOF'
Run `scripts/here.sh`, or ./scripts/gone.sh. The guards are in `scripts/tests/`.
See [the build](scripts/linked.sh) and `scripts/untracked.sh`.

`scripts/sibling.sh` runs in place from a checkout
at `../rust-fs-core`.

Neither ../other/scripts/a.sh, https://example.com/scripts/b.sh nor
scripts/*.sh names a file here.
EOF
git -C "$sandbox" add README.md scripts/here.sh scripts/tests/guard.sh

want='scripts/gone.sh
scripts/here.sh
scripts/linked.sh
scripts/tests
scripts/untracked.sh'
got="$(named "$sandbox/README.md")"
if [ "$got" = "$want" ]; then ok
else fail "the scan finds these names in the sample: ${want//$'\n'/ }" "$got"; fi

want='scripts/gone.sh
scripts/linked.sh
scripts/untracked.sh'
got="$(missing "$sandbox")"
if [ "$got" = "$want" ]; then ok
else fail "the scan refuses these names in the sample: ${want//$'\n'/ }" "$got"; fi

# --- 2. The README names some, and all of them exist. ----------------------
#
# A README the scan reads nothing from would pass the last check unread.
if [ -n "$(named "$ROOT/README.md")" ]; then ok
else fail "README.md names no script of this repository, so nothing was checked"; fi

got="$(missing "$ROOT")"
if [ -z "$got" ]; then ok
else fail "README.md names these, and this repository does not hold them:" "$got"; fi

if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then
    printf '  FAIL  %s checks ran, %s expected — this file did not finish.\n' \
        "$checks" "$EXPECTED_CHECKS"
    exit 1
fi
[ "$fails" -eq 0 ] || { printf '  %s checks, %s failed\n' "$checks" "$fails"; exit 1; }
printf 'readme-scripts-exist: all checks passed\n'
