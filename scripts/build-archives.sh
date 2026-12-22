#!/usr/bin/env bash
#
# build-archives.sh — the one recipe for the shipped c-archives: a lib<name>.a
# and its generated lib<name>.h per driver, plus the combined libnetworkfs.a.
#
#   build-archives.sh <directory> <driver>...
#
# `chore archives` runs it for darwin on this host's architecture, and
# scripts/release-archives.sh once per released target. The target is GOOS,
# GOARCH and CC, as `go build` reads them; AR names the target's archiver.
#
#   ARCHIVES_DEBUG=1        keep the symbol table and DWARF
#   ARCHIVES_NO_COMBINED=1  leave out libnetworkfs.a
set -euo pipefail

[ $# -ge 2 ] || { echo "usage: build-archives.sh <directory> <driver>..." >&2; exit 2; }
out="$1"; shift
mkdir -p "$out"

# -ldflags="-s -w" strips the symbol table and DWARF from the archive. They are
# unused at runtime and the consumer's final link would dead-strip them anyway,
# but keeping them out halves the .a on disk. -trimpath removes absolute build
# paths.
ldflags="-s -w"; trim="-trimpath"
if [ "${ARCHIVES_DEBUG:-}" = 1 ]; then
    ldflags=""; trim=""
    echo "(--debug — symbols + DWARF preserved)"
fi
# The linker runs plain `ar` whatever the target, and an `ar` that does not
# know the target's objects writes an archive with no symbol index.
[ -z "${AR:-}" ] || ldflags="$ldflags -extar=$AR"

# GOWORK=off is defensive: this module has no go.work, but a stray one
# appearing anywhere above the checkout would otherwise change what gets built.
# CGO_ENABLED=1 is not optional — c-archive IS cgo.
build_one() {   # $1 = package path, $2 = output basename
    echo "  building lib$2.a"
    CGO_ENABLED=1 GOWORK=off go build -buildmode=c-archive ${trim:+"$trim"} \
        -ldflags="$ldflags" -o "$out/lib$2.a" "$1"
}

for d in "$@"; do
    if [ ! -d "./$d/cmd/$d" ]; then
        echo "  driver '$d' has no ./$d/cmd/$d, skipping" >&2
        continue
    fi
    build_one "./$d/cmd/$d" "$d"
done

if [ "${ARCHIVES_NO_COMBINED:-}" = 1 ]; then
    echo "  (--no-combined — libnetworkfs.a not built)"
else
    build_one ./cmd/networkfs networkfs
fi
