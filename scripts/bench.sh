#!/usr/bin/env bash
#
# bench.sh — the FTP benchmarks against the in-process server, and a refusal
# when none ran.
#
#   bench.sh                   every benchmark, at go's default benchtime
#   bench.sh -benchtime=1x     any further `go test` flags
#
# `go test -bench` exits 0 when nothing matches, which reads exactly like a
# run that measured everything (issue #195), so a result line is required. The
# results are the output, and tmp/logs/bench.log keeps them.
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.." || exit 1

LOG=tmp/logs/bench.log
mkdir -p "$(dirname "$LOG")"

go test -run='^$' -bench=. -benchmem "$@" ./ftp/... 2>&1 | tee "$LOG"
status=${PIPESTATUS[0]}
[ "$status" -eq 0 ] || exit "$status"

if ! grep -qE '^Benchmark.* ns/op' "$LOG"; then
    echo "bench.sh: no benchmark reported a result — this task measured nothing." >&2
    exit 1
fi
