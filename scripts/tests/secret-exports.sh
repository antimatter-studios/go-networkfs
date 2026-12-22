#!/usr/bin/env bash
#
# secret-exports.sh — mounting with secrets is one contract in nine copies,
# and this holds the copies together.
#
# cgo types cannot be shared between packages, so every archive's secrets.go
# carries the same argument handling. From secretsFromC on, up to the export
# itself, each must be the unified archive's, and each must be linked into a
# harness that runs the shared checks.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../test-env.sh
. "$ROOT/scripts/test-env.sh"

failures=0
fail() { printf '  FAIL  %s\n' "$1"; failures=$((failures + 1)); }

shared() { sed -n '/^\/\/ maxSecrets /,/^\/\/ --- export/p' "$1"; }

want="$(shared "$ROOT/cmd/networkfs/secrets.go")"
[ -n "$want" ] || fail "cmd/networkfs/secrets.go has no shared part"

for archive in networkfs $DRIVERS; do
    file="$ROOT/$archive/cmd/$archive/secrets.go"
    [ "$archive" = networkfs ] && file="$ROOT/cmd/networkfs/secrets.go"
    if ! grep -q "^//export ${archive}_mount_secrets\$" "$file"; then
        fail "$archive does not export ${archive}_mount_secrets"
        continue
    fi
    [ "$(shared "$file")" = "$want" ] ||
        fail "$file differs from cmd/networkfs/secrets.go before its export"
    grep -q '^    test_mount_secrets();' "$ROOT/test/cabi/test_$archive.c" ||
        fail "test/cabi/test_$archive.c does not run the secrets checks"
done

[ "$failures" -eq 0 ] || exit 1
printf 'secret-exports: all checks passed\n'
