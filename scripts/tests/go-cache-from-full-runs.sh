#!/usr/bin/env bash
#
# go-cache-from-full-runs.sh — a run that skipped compiling saves no shared Go cache.
#
# A cache entry never changes once saved. A documentation-only run, which skips
# the tests and the archives, saved the one on `main` nearly empty, and every
# later run restored that until go.mod or go.sum changed (issue #241).
#
# scripts/ci-go-cache plays each workflow for a documentation-only change and
# for a change of code and compares what they save; its own tests check that it
# refuses each way of getting this wrong, however it is spelled.
#
#   bash scripts/tests/go-cache-from-full-runs.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"
out="$(go test ./scripts/ci-go-cache 2>&1)" || {
    tail -20 <<<"$out"
    echo "go-cache-from-full-runs.sh: go test ./scripts/ci-go-cache failed" >&2
    exit 1
}
go run ./scripts/ci-go-cache
