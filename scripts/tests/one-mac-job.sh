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
# The Mac's name leaves its gate in one place, and no other job can read it there.
code="$(sed 's/^ *#.*//' "$wf")"
[ "$(grep -c 'test-macos-gate.*outputs' <<<"$code")" -eq 1 ] || fail "not exactly one use of the Mac gate's answer"
grep -qxF '    runs-on: ${{ needs.test-macos-gate.outputs.runner }}' <<<"$job" || fail "test-macos does not run on the Mac it asked for"
readers="$(awk '/^  [a-z]/ { name = $1 } /test-macos-gate/ && name != "test-macos-gate:" { print name }' <<<"$code" | sort -u | tr '\n' ' ')"
[ "$readers" = "ci-ok-gate: ci-ok: test-macos: " ] || [ "$readers" = "ci-ok: ci-ok-gate: test-macos: " ] || fail "other jobs read the Mac gate: $readers"
# The checks hang on the ready step: it has no condition, and runs when all is set up.
ready="$(awk '$0 == "      - name: ready to check" { on = 1 } on && /^ *$/ { next } on && started && /^      [-#]/ { exit } on { print; started = 1 }' <<<"$job")"
[ "$ready" = "$(printf '      - name: ready to check\n        id: ready\n        run: go version')" ] || fail "the ready step is not the plain one"
order="$(grep -nE '^      - uses: actions/setup-go@|^        uses: antimatter-studios/rust-fs-core/.github/actions/install-chore@latest$|^        id: ready$|^        run: chore ' <<<"$job" |
    sed -E 's/^[0-9]+://; s/^ *(- )?//; s/^uses: actions\/setup-go@.*/go/; s/^uses: .*install-chore@latest$/chore/; s/^id: //; s/^run: chore .*/check/' | uniq | tr '\n' ' ')"
[ "$order" = "go chore ready check " ] || fail "ready is not between the setup and the checks: $order"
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
nl=$'\\\n' # a line break as every sed takes it
while IFS='|' read -r what edit; do
    edit="${edit//\\n/$nl}"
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
the ready step never runs|s/^        id: ready$/&\n        if: ${{ false }}/
the ready step is told not to run|s/^        id: ready$/&\n        if: github.event_name == 'never'/
the ready step never runs, after a blank line|s/^        id: ready$/&\n\n        if: ${{ false }}/
the ready step never runs, at its end|s/^        run: go version$/&\n\n        if: ${{ false }}/
the ready step does nothing|s/^        run: go version$/        run: "true"/
ready comes before the setup|s/^      - name: install chore$/      - name: ready to check\n        id: ready\n        run: go version\n\n&/;/^      - name: ready to check$/,/^        run: go version$/d
ready comes before Go|s/^      - uses: actions.setup-go@v5$/      - name: ready to check\n        id: ready\n        run: go version\n\n&/;/^      - name: ready to check$/,/^        run: go version$/d
another job runs on the Mac|s/needs.integration-gate.outputs.runner/needs.test-macos-gate.outputs.runner/
another job runs on the Mac, written otherwise|s/needs.integration-gate.outputs.runner/needs['test-macos-gate'].outputs.runner/
another job may read the Mac gate|s/^    needs: .run-pipeline, changes, integration-gate.$/    needs: [run-pipeline, changes, integration-gate, test-macos-gate]/
ci-ok runs on the Mac|s/needs.ci-ok-gate.outputs.runner/needs.test-macos-gate.outputs.runner/
a second job asks for a Mac|s/runner-gate pick linux-x64 /runner-gate pick macos-arm64 /
BREAKS
[ "$fails" -eq 0 ] || exit 1
echo "one-mac-job: $tried breaks caught"
