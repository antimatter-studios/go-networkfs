#!/usr/bin/env bash
#
# stream-exports.sh — the streaming transfer and listing exports are one
# contract in nine copies, and this holds the copies together.
#
# cgo types cannot be shared between packages, so every archive's stream.go
# carries the same glue. From the first helper on, each must be the unified
# archive's with its own export prefix in place of "networkfs", and each must
# be linked into a harness that runs the shared checks.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../test-env.sh
. "$ROOT/scripts/test-env.sh"

failures=0
fail() { printf '  FAIL  %s\n' "$1"; failures=$((failures + 1)); }

# The shared part of stream.go: <file> <prefix>.
shared() { sed -n '/^\/\/ transferBuffer /,$p' "$1" | sed "s/$2_/PREFIX_/g"; }

want="$(shared "$ROOT/cmd/networkfs/stream.go" networkfs)"
exports="$(printf '%s\n' "$want" | grep -c '^//export PREFIX_')"
[ "$exports" -eq 10 ] || fail "cmd/networkfs/stream.go exports $exports streaming functions, 10 expected"

for driver in $DRIVERS; do
    file="$ROOT/$driver/cmd/$driver/stream.go"
    if [ ! -f "$file" ]; then
        fail "$driver has no stream.go: its archive exports no streaming transfers"
        continue
    fi
    [ "$(shared "$file" "$driver")" = "$want" ] ||
        fail "$driver/cmd/$driver/stream.go differs from cmd/networkfs/stream.go beyond its prefix"
done

# The conditional uploads are in the two archives that mount WebDAV.
conditional() { sed -n '/^\/\/ Opens path /,$p' "$1" | sed "s/$2_/PREFIX_/g"; }
want_if="$(conditional "$ROOT/cmd/networkfs/stream_if.go" networkfs)"
exports="$(printf '%s\n' "$want_if" | grep -c '^//export PREFIX_')"
[ "$exports" -eq 2 ] || fail "cmd/networkfs/stream_if.go exports $exports conditional functions, 2 expected"
[ "$(conditional "$ROOT/webdav/cmd/webdav/stream_if.go" webdav)" = "$want_if" ] ||
    fail "webdav/cmd/webdav/stream_if.go differs from cmd/networkfs/stream_if.go beyond its prefix"

for harness in networkfs $DRIVERS; do
    grep -q "NETWORKFS_STREAM_ABI($harness)" "$ROOT/test/cabi/test_$harness.c" ||
        fail "test/cabi/test_$harness.c does not run the streaming checks"
done

[ "$failures" -eq 0 ] || exit 1
printf 'stream-exports: all checks passed\n'
