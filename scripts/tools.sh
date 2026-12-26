#!/usr/bin/env bash
#
# tools.sh — install and verify what the HOST needs to run the gates.
#
#   tools.sh            install anything missing, then verify
#   tools.sh --check    verify only; fail naming what to run, install nothing
#
# WHAT IT INSTALLS, and where. golangci-lint and govulncheck, into
# this repository's own tmp/bin. Not into $GOPATH/bin and not into /usr/local:
# a checkout should not change what the rest of the machine sees, and two
# repositories wanting different versions of a linter is normal. Tasks that
# need them put tmp/bin on PATH themselves (scripts/lint.sh, scripts/vulncheck.sh).
#
# WHICH VERSION. golangci-lint is the newest release, resolved when this runs,
# because a version written here is one nobody moves (#229). A new release can
# therefore report something in code a pull request did not touch: fix that
# code. The tarball is checked against the release's own checksums file, the
# last line printed names the version, and the verified tarball is kept for
# when the release host is down (#206). govulncheck is a version named below.
#
# WHY `--check` EXISTS. A gate that silently does nothing when its tool is
# missing reports green having checked nothing — the family's "never skip"
# rule. `--check` is what the gates call first so a missing tool fails once,
# naming `chore tools`, rather than being quietly skipped.
#
# NOT HERE: the Go toolchain, a C compiler and Docker. Those are the machine's,
# not a checkout's, and each is checked where it is needed with a message
# saying how to get it.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

GOLANGCI_RELEASES=https://github.com/golangci/golangci-lint/releases
GOVULNCHECK_VERSION="${GOVULNCHECK_VERSION:-v1.8.0}"

BIN="$REPO/tmp/bin"
# The last verified tarball and its checksums file. CI caches this directory.
KEPT="$REPO/tmp/golangci-lint"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
CHECK_ONLY=0
[ "${1:-}" = "--check" ] && CHECK_ONLY=1

have() { [ -x "$BIN/$1" ]; }

# version_of_golangci: what is installed, or nothing.
version_of_golangci() {
    "$BIN/golangci-lint" version 2>/dev/null | sed -n 's/.*has version v\{0,1\}\([0-9][^ ]*\).*/\1/p' | head -1
}

sha256() {
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

fetch() { curl -sSfL --retry 5 --retry-all-errors --retry-delay 2 "$@"; }

# newest_golangci: the version of the newest release, which is where
# releases/latest redirects. Nothing when the host does not answer.
newest_golangci() {
    local url
    url="$(fetch -o /dev/null -w '%{url_effective}' "$GOLANGCI_RELEASES/latest")" || return 0
    case "$url" in */tag/v[0-9]*) echo "${url##*/tag/v}" ;; esac
}

# vouched <tarball> <checksums file>: the file lists the tarball's name with
# the SHA-256 it has.
vouched() {
    local want
    [ -f "$1" ] && [ -f "$2" ] || return 1
    want="$(awk -v name="$(basename "$1")" '$2 == name { print $1 }' "$2")"
    [ -n "$want" ] && [ "$(sha256 "$1")" = "$want" ]
}

# unpack_golangci <tarball>: only ever given a tarball that was vouched for.
unpack_golangci() {
    local name
    name="$(basename "$1" .tar.gz)"
    tar -xzf "$1" -C "$work" || return 1
    mkdir -p "$BIN"
    mv "$work/$name/golangci-lint" "$BIN/golangci-lint"
    chmod +x "$BIN/golangci-lint"
}

# kept_golangci <platform>: install the last verified copy, during an outage.
kept_golangci() {
    local tarball version
    for tarball in "$KEPT"/golangci-lint-*-"$1.tar.gz"; do
        version="${tarball##*/golangci-lint-}"
        version="${version%-"$1.tar.gz"}"
        if vouched "$tarball" "$KEPT/golangci-lint-$version-checksums.txt"; then
            echo "tools.sh: the release host is not answering: installing golangci-lint $version, the last verified copy" >&2
            unpack_golangci "$tarball"
            return
        fi
    done
    echo "tools.sh: the release host is not answering, and there is no verified copy of golangci-lint" >&2
    return 1
}

install_golangci() {
    local os arch version name sums
    case "$(uname -s)" in
        Darwin) os=darwin ;;
        Linux)  os=linux ;;
        *)      echo "tools.sh: no golangci-lint build for $(uname -s)" >&2; return 1 ;;
    esac
    case "$(uname -m)" in
        x86_64|amd64)  arch=amd64 ;;
        arm64|aarch64) arch=arm64 ;;
        *) echo "tools.sh: no golangci-lint build for $(uname -m)" >&2; return 1 ;;
    esac

    version="$(newest_golangci)"
    if [ -z "$version" ]; then
        # What is installed was verified when it was installed.
        if [ -n "$(version_of_golangci)" ]; then
            echo "tools.sh: the release host is not answering: staying with golangci-lint $(version_of_golangci)" >&2
            return 0
        fi
        kept_golangci "$os-$arch"
        return
    fi
    [ "$(version_of_golangci)" != "$version" ] || return 0

    # The release tarball, not `go install`: the same binary the upstream
    # action uses, in seconds rather than the minutes compiling it costs.
    name="golangci-lint-$version-$os-$arch.tar.gz"
    sums="golangci-lint-$version-checksums.txt"
    if ! fetch -o "$work/$sums" "$GOLANGCI_RELEASES/download/v$version/$sums"; then
        kept_golangci "$os-$arch"
        return
    fi
    # The release's own checksums decide, for a kept tarball as for a new one.
    if vouched "$KEPT/$name" "$work/$sums"; then
        echo "tools.sh: golangci-lint $version ($os-$arch) from the kept copy"
        unpack_golangci "$KEPT/$name"
        return
    fi
    echo "tools.sh: fetching golangci-lint $version ($os-$arch)"
    if ! fetch -o "$work/$name" "$GOLANGCI_RELEASES/download/v$version/$name"; then
        kept_golangci "$os-$arch"
        return
    fi
    if ! vouched "$work/$name" "$work/$sums"; then
        echo "tools.sh: $name does not match $sums, and is not installed" >&2
        return 1
    fi
    rm -rf "$KEPT"
    mkdir -p "$KEPT"
    mv "$work/$name" "$work/$sums" "$KEPT/"
    unpack_golangci "$KEPT/$name"
}

install_govulncheck() {
    echo "tools.sh: installing govulncheck $GOVULNCHECK_VERSION"
    mkdir -p "$BIN"
    GOBIN="$BIN" go install "golang.org/x/vuln/cmd/govulncheck@$GOVULNCHECK_VERSION"
}

missing=""

# `--check` asks no network which release is newest: it is there or it is not.
if [ "$CHECK_ONLY" = 0 ]; then
    install_golangci
elif [ -z "$(version_of_golangci)" ]; then
    missing="$missing golangci-lint"
fi

if ! have govulncheck; then
    if [ "$CHECK_ONLY" = 1 ]; then
        missing="$missing govulncheck@$GOVULNCHECK_VERSION"
    else
        install_govulncheck
    fi
fi

if [ -n "$missing" ]; then
    echo "tools.sh: missing:$missing" >&2
    echo "          run 'chore tools' to install them." >&2
    exit 1
fi

echo "tools: $("$BIN/golangci-lint" version 2>/dev/null | head -1), govulncheck $GOVULNCHECK_VERSION — in tmp/bin"
