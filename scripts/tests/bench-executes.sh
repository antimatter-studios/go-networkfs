#!/usr/bin/env bash
#
# bench-executes.sh — `chore bench` measures something, or it fails.
#
# THE DEFECT THIS HOLDS SHUT (issue #195). `go test -bench=.` exits 0 when no
# Benchmark function matches, so `chore bench` succeeded having measured
# nothing at all, which reads exactly like a run that measured everything.
#
# BOTH HALVES ARE CHECKED BY RUNNING THE TASK. With `go` replaced by a stub,
# the task must refuse a run that reports no result, and must fail when
# `go test` does. With the real toolchain, every benchmark the roadmap asks for must
# report a time and its allocations. One iteration each: this proves they run,
# and says nothing about how fast.
#
# Quiet on success: this tier's output is budgeted.
#
#   bash scripts/tests/bench-executes.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT" || exit 1

EXPECTED_CHECKS=9
checks=0
fails=0

ok()   { checks=$((checks + 1)); }
fail() { checks=$((checks + 1)); fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"
         [ $# -gt 1 ] && printf '%s\n' "$2"; }

for tool in go chore; do
    command -v "$tool" >/dev/null || { echo "  FAIL  $tool is required"; exit 1; }
done

sandbox="$(mktemp -d)"
trap 'rm -rf "$sandbox"' EXIT

# --- 1. The task's verdict, with `go` a stub. -------------------------------
mkdir "$sandbox/bin"
cat > "$sandbox/bin/go" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$BENCH_STUB_OUTPUT"
exit "$BENCH_STUB_STATUS"
STUB
chmod +x "$sandbox/bin/go"

# stubbed <status> <output> — `chore bench` over a `go` that says that.
stubbed() {
    BENCH_STUB_STATUS="$1" BENCH_STUB_OUTPUT="$2" PATH="$sandbox/bin:$PATH" \
        chore bench > "$sandbox/out" 2>&1
}

result='BenchmarkX-4   1   100 ns/op   8 B/op   1 allocs/op'

if stubbed 0 $'PASS\nok  \texample.invalid/ftp\t0.01s'; then
    fail "chore bench fails when no benchmark ran" "$(tail -n 5 "$sandbox/out")"
else ok; fi

if stubbed 0 "$result"; then ok
else fail "chore bench passes when a benchmark reported a result" "$(tail -n 5 "$sandbox/out")"; fi

if stubbed 1 "$result"; then
    fail "chore bench fails when go test fails, whatever it printed first" "$(tail -n 5 "$sandbox/out")"
else ok; fi

# --- 2. The benchmarks themselves, once each. -------------------------------
chore bench -- -benchtime=1x > "$sandbox/real" 2>&1 ||
    printf '  chore bench exited %s\n' "$?"

for name in Upload/1MB Upload/10MB Upload/100MB ListDir/10000 Stat/cold Stat/warm; do
    if grep -qE "^Benchmark$name(-[0-9]+)?[[:space:]].* ns/op.* B/op.* allocs/op" "$sandbox/real"; then ok
    else fail "chore bench reports Benchmark$name with its allocations"; fi
done
[ "$fails" -eq 0 ] || tail -n 10 "$sandbox/real"

if [ "$checks" -ne "$EXPECTED_CHECKS" ]; then
    printf '  FAIL  %s checks ran, %s expected — this file did not finish.\n' \
        "$checks" "$EXPECTED_CHECKS"
    exit 1
fi
[ "$fails" -eq 0 ] || { printf '  %s checks, %s failed\n' "$checks" "$fails"; exit 1; }
printf 'bench-executes: all checks passed\n'
