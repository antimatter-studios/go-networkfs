#!/usr/bin/env bash
#
# restored-go-cache-kept.sh — a restored Go build cache survives the first go command.
#
# Go deletes build-cache entries not used for five days, at the end of any go
# command, once a day. A restored cache keeps the file times it was saved with,
# so one saved more than five days ago lost everything the first command had not
# used: `chore tools` kept its own packages and `chore lint` compiled every
# dependency again, up to its three-minute limit on a slow runner (issue #236).
# scripts/ci-keep-go-cache.sh runs between the restore and the first go command.
#
#   bash scripts/tests/restored-go-cache-kept.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="$ROOT/scripts/ci-keep-go-cache.sh"
fails=0
fail() { fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"; }
command -v go >/dev/null || { echo "  FAIL  go is not installed; this guard needs it"; exit 1; }

# (a) Every setup-go step is immediately followed by one that runs the script.
# missing_after <workflow>: the line of each setup-go step that is not, then the count.
missing_after() {
    awk '
        function close_step() {
            if (setup && !index(step, "scripts/ci-keep-go-cache.sh")) print "missing " setup
            setup = 0
            if (index(step, "actions/setup-go")) { n++; setup = start }
            step = ""
        }
        /^      - / { close_step(); start = NR }
        /^  [a-z][a-z-]*:/ { close_step(); if (setup) print "missing " setup; setup = 0 }
        /^ *#/ { next }
        { step = step "\n" $0 }
        END { close_step(); if (setup) print "missing " setup; print "count " n + 0 }' "$1"
}
total=0
for wf in "$ROOT"/.github/workflows/*.yml; do
    while read -r verdict value; do
        case "$verdict" in
            count) total=$((total + value)) ;;
            missing) fail "${wf##*/}:$value: actions/setup-go is not immediately followed by scripts/ci-keep-go-cache.sh" ;;
        esac
    done < <(missing_after "$wf")
done
[ "$total" -gt 0 ] || fail "no actions/setup-go step found: this guard checked nothing"

# (b) With the real go: two packages are compiled into a cache, the cache is
# made old, and a command that uses only one of them runs first.
work="$(mktemp -d)" || exit 1
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/src/first" "$work/src/second"
printf 'module example.test/kept\n\ngo 1.21\n' > "$work/src/go.mod"
printf 'package first\n\nconst One = 1\n' > "$work/src/first/first.go"
printf 'package second\n\nconst Two = 2\n' > "$work/src/second/second.go"

build() { (cd "$work/src" && GOCACHE="$1" GOFLAGS='' GOWORK=off go build -x "$2" 2>&1); }
# compiled <dir>: the second package had to be compiled, not read from the cache.
compiled() { case "$(build "$1" ./second)" in *"/compile"*) return 0 ;; *) return 1 ;; esac; }
# old_cache <dir>: both packages compiled, last used and last trimmed long ago.
old_cache() {
    build "$1" ./... >/dev/null || { fail "could not build the sample module"; return; }
    compiled "$1" && fail "a fresh cache does not hold the second package"
    printf '1577836800' > "$1/trim.txt"
    find "$1" -type f -exec touch -t 202001010000 {} +
}

old_cache "$work/plain"
build "$work/plain" ./first >/dev/null
compiled "$work/plain" ||
    fail "go no longer trims an old cache: this guard, and the script, have no purpose left"

old_cache "$work/kept"
if out="$(GOCACHE="$work/kept" bash "$SCRIPT" 2>&1)"; then
    build "$work/kept" ./first >/dev/null
    compiled "$work/kept" && fail "the restored cache was trimmed after the script ran"
else
    fail "scripts/ci-keep-go-cache.sh failed: $out"
fi

# A job whose restore found nothing has no cache directory yet.
if [ -f "$SCRIPT" ]; then
    GOCACHE="$work/none" bash "$SCRIPT" >/dev/null 2>&1 || fail "the script fails when nothing was restored"
fi

[ "$fails" -eq 0 ] || { echo "FAIL  restored-go-cache-kept: $fails problems"; exit 1; }
echo "PASS  restored-go-cache-kept"
