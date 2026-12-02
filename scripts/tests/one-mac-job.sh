#!/usr/bin/env bash
# one-mac-job.sh — ci.yml asks for one Mac, and that job runs all that the two
# Mac jobs ran, each check whatever happened to the one before it.
#
#   bash scripts/tests/one-mac-job.sh [WORKFLOW]
#
# With no WORKFLOW it checks ci.yml, then breaks copies of it in one way at a
# time and requires each to be refused.
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1
wf="${1:-.github/workflows/ci.yml}"
fails=0
fail() { echo "FAIL  $*" >&2; fails=$((fails + 1)); }

[ "$(grep -c 'runner-gate pick macos' "$wf")" -eq 1 ] || fail "not exactly one job asks for a Mac"
grep -qE '^    runs-on: macos|[[ ]macos-[a-z0-9]+[],]' "$wf" && fail "a job asks for a Mac without the gate"
job="$(awk '$0 == "  test-macos:" { on = 1; next } on && /^  [^ ]/ { exit } on' "$wf")"
grep -q 'continue-on-error' <<<"$job" && fail "a failure is forgiven"
[ "$(grep -c '^        id: ready$' <<<"$job")" -eq 1 ] || fail "no step says the job is ready"
for check in deps:verify vet siblings test:scripts test:native archives:host tui; do
    step="$(awk -v want="      - name: chore $check" '$0 == want { on = 1; next } on && /^      [-#]/ { exit } on' <<<"$job")"
    grep -qxF "        run: chore $check" <<<"$step" || fail "chore $check is not run"
    grep -qxF "        if: \${{ !cancelled() && steps.ready.outcome == 'success' }}" <<<"$step" || fail "can be skipped: chore $check"
done
[ "$fails" -eq 0 ] || exit 1
[ $# -eq 0 ] || exit 0

broken="$(mktemp)"
trap 'rm -f -- "$broken"' EXIT
tried=0
while IFS='|' read -r what edit; do
    sed "$edit" "$wf" > "$broken"
    cmp -s "$wf" "$broken" && { fail "this changed nothing: $what"; continue; }
    bash "${BASH_SOURCE[0]}" "$broken" >/dev/null 2>&1 && fail "accepted: $what"
    tried=$((tried + 1))
done <<'BREAKS'
the archives are not built|/run: chore archives:host/d
the tui is not built|/run: chore tui/d
the tests are gone|/run: chore test:native/d
the shell tests are gone|/run: chore test:scripts/d
the vet is gone|/run: chore vet/d
the downloads are not verified|/run: chore deps:verify/d
a check stops after a failure|s/!cancelled() && steps.ready/success() \&\& steps.ready/
a failure is forgiven|s/^        id: ready$/&\n        continue-on-error: true/
a second job asks for a Mac|s/runner-gate pick linux-x64 /runner-gate pick macos-arm64 /
BREAKS
[ "$fails" -eq 0 ] || exit 1
echo "one-mac-job.sh: one Mac job runs every check ($tried ways to break it are caught)"
