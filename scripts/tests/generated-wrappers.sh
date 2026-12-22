#!/usr/bin/env bash
#
# generated-wrappers.sh — every per-driver C wrapper is hack/genabi's output,
# and nothing else gets in.
#
# Eight copies of one bridge drift when they are edited by hand (#190). So
# each Go file in <driver>/cmd/<driver>/ that is not a test carries the
# generated-code marker and equals what the templates and the spec produce, a
# hand edit is refused by name, and one template reaches every driver.
#
# The generator is run from the root it generates into. The cases that change
# a file do it in a copy, never in this checkout.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../test-env.sh
. "$ROOT/scripts/test-env.sh"

failures=0
fail() { printf '  FAIL  %s\n' "$1"; failures=$((failures + 1)); }

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

genabi() { (cd "$1" && shift && go run ./hack/genabi "$@") 2>&1; }

# The wrappers of one driver under a root: everything there but its tests.
wrappers() { find "$1/$2/cmd/$2" -name '*.go' ! -name '*_test.go' | sort; }

# A copy of what the generator reads and writes: <directory>.
copy_tree() {
    mkdir -p "$1/hack"
    cp "$ROOT/go.mod" "$ROOT/go.sum" "$1/"
    [ ! -d "$ROOT/hack/genabi" ] || cp -R "$ROOT/hack/genabi" "$1/hack/"
    for driver in $DRIVERS; do
        mkdir -p "$1/$driver/cmd"
        cp -R "$ROOT/$driver/cmd/$driver" "$1/$driver/cmd/"
    done
}

# The check must fail AND name the file: a check that cannot run also fails.
refused() {   # $1 = root, $2 = file, $3 = what was done to it
    local out
    if out="$(genabi "$1" -check)"; then
        fail "$3 passes the check"
    elif ! printf '%s\n' "$out" | grep -F "$2" >/dev/null; then
        fail "$3 is not refused by name"
    fi
}

# --- the committed files are generated -------------------------------------

for driver in $DRIVERS; do
    count=0
    unmarked=""
    for file in $(wrappers "$ROOT" "$driver"); do
        count=$((count + 1))
        grep -qE '^// Code generated .* DO NOT EDIT\.$' "$file" ||
            unmarked="$unmarked $(basename "$file")"
    done
    [ "$count" -ge 3 ] || fail "$driver has $count wrapper files, at least 3 expected"
    [ -z "$unmarked" ] || fail "$driver/cmd/$driver has files with no generated-code marker:$unmarked"
done

out="$(genabi "$ROOT" -check)" ||
    fail "the committed wrappers are not the generator's output: $(printf '%s\n' "$out" | head -n 3)"

# `chore lint` is what CI runs, so the check has to be one of its steps.
awk '/^  lint:/ {on = 1; next} /^  [a-z]/ {on = 0} on' "$ROOT/chores.yml" |
    grep 'task: check:generated' >/dev/null ||
    fail "chore lint does not run check:generated"

# --- the output comes from the templates and the spec alone -----------------

copy_tree "$WORK/fresh"
for driver in $DRIVERS; do
    wrappers "$WORK/fresh" "$driver" | xargs rm -f
done
genabi "$WORK/fresh" >"$WORK/fresh.log"
for driver in $DRIVERS; do
    diff -r "$ROOT/$driver/cmd/$driver" "$WORK/fresh/$driver/cmd/$driver" >/dev/null ||
        fail "$driver's wrapper is not reproduced after its files are deleted"
done

# --- a hand edit is refused -------------------------------------------------

copy_tree "$WORK/edited"
for driver in $DRIVERS; do
    file="$driver/cmd/$driver/main.go"
    printf '\n// edited by hand\n' >>"$WORK/edited/$file"
    refused "$WORK/edited" "$file" "a hand edit to $file"
    cp "$ROOT/$file" "$WORK/edited/$file"
done

rm "$WORK/edited/ftp/cmd/ftp/coverage.go"
refused "$WORK/edited" ftp/cmd/ftp/coverage.go "a deleted ftp/cmd/ftp/coverage.go"
cp "$ROOT/ftp/cmd/ftp/coverage.go" "$WORK/edited/ftp/cmd/ftp/"

printf 'package main\n' >"$WORK/edited/ftp/cmd/ftp/extra.go"
refused "$WORK/edited" ftp/cmd/ftp/extra.go "a hand-written ftp/cmd/ftp/extra.go"

# --- one template reaches every driver --------------------------------------

copy_tree "$WORK/export"
mkdir -p "$WORK/export/hack/genabi/templates"
cat >"$WORK/export/hack/genabi/templates/probe.go.tmpl" <<'TMPL'
package main

import "C"

//export {{.Name}}_abi_probe
func {{.Name}}_abi_probe(mountID C.int) C.int { return mountID }
TMPL
genabi "$WORK/export" >"$WORK/export.log"
overlay=""
packages=""
for driver in $DRIVERS; do
    file="$driver/cmd/$driver/probe.go"
    grep -q "^//export ${driver}_abi_probe\$" "$WORK/export/$file" 2>/dev/null ||
        fail "an export added to the templates does not reach $driver"
    overlay="$overlay${overlay:+,}\"$ROOT/$file\":\"$WORK/export/$file\""
    packages="$packages ./$driver/cmd/$driver"
done
# Compiled in place of this checkout's packages, so what they import is here.
printf '{"Replace":{%s}}\n' "$overlay" >"$WORK/overlay.json"
# shellcheck disable=SC2086  # one word per package
(cd "$ROOT" && go build -overlay "$WORK/overlay.json" $packages) >"$WORK/build.log" 2>&1 ||
    fail "the wrappers do not compile with an export added: $(head -n 3 "$WORK/build.log")"

[ "$failures" -eq 0 ] || exit 1
printf 'generated-wrappers: all checks passed\n'
