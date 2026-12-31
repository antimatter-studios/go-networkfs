#!/usr/bin/env bash
# ci-ok-cancelled-when-superseded.sh — a superseded pull request run's ci-ok
# concludes cancelled without waiting for a runner, so it cannot hold the
# concurrency group ahead of the newer push (#281, Option A).
#
# `if: always()` keeps a queued ci-ok alive through an ordinary superseded-run
# cancel. rust-fs-core's ci-gate accepts exactly one alternative, which is
# false only once a cancelled ordinary pull request run is cancelled; ci-ok
# then concludes cancelled rather than skipped, and the newer run starts.
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1
wf="${1:-.github/workflows/ci.yml}"

condition() {
    awk -v job="  $1:" '
        $0 == job { on = 1; next }
        on && /^  [^ ]/ { exit }
        on && /^    if:/ { sub(/^    if:[[:space:]]*/, ""); print; exit }
    ' "$wf"
}

norm() {
    printf '%s' "$1" | sed -E 's/^[[:space:]]*\$?\{\{[[:space:]]*//; s/[[:space:]]*\}\}[[:space:]]*$//; s/^[[:space:]]+//; s/[[:space:]]+$//'
}

expected='!(cancelled() && github.event_name == '\''pull_request'\'' && !startsWith(github.event.pull_request.title, '\''red:'\''))'
gate_expected="(needs.run-pipeline.outputs.run == 'true') && ($expected)"

ciok="$(norm "$(condition ci-ok)")"
gate="$(norm "$(condition ci-ok-gate)")"
fails=0

if [ "$ciok" = "$expected" ]; then
    :
else
    echo "FAIL  ci-ok carries if: ${ciok:-<none>}; a superseded pull request's ci-ok keeps queued behind the test jobs and holds the concurrency group" >&2
    echo "      expected: $expected" >&2
    fails=$((fails + 1))
fi
if [ "$gate" = "$gate_expected" ]; then
    :
else
    echo "FAIL  ci-ok-gate carries if: ${gate:-<none>}; expected: $gate_expected" >&2
    fails=$((fails + 1))
fi

[ "$fails" -eq 0 ] || exit 1
[ $# -eq 0 ] || exit 0

broken="$(mktemp)"
trap 'rm -f -- "$broken"' EXIT
tried=0
for edit in \
    's/^    if: \${{.*}}$/    if: always()/' \
    's/!startsWith/startsWith/'
do
    sed "$edit" "$wf" > "$broken"
    cmp -s "$wf" "$broken" && { echo "FAIL  breaking edit changed nothing: $edit" >&2; exit 1; }
    if bash "${BASH_SOURCE[0]}" "$broken" >/dev/null 2>&1; then
        echo "FAIL  accepted a ci-ok condition that does not cancel when superseded: $edit" >&2
        exit 1
    fi
    tried=$((tried + 1))
done
echo "ci-ok-cancelled-when-superseded: $tried breaks caught"
