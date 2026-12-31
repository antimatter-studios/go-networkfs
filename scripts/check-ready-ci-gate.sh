#!/usr/bin/env bash
# Check the graph as it runs for a ready PR or a merge group: there the
# run-pipeline gate (#172) always says true, so its condition is removed
# before the shared checker reads the graph. scripts/ci-runner-gates checks the
# gate itself in the actual workflow. Preserve every other condition for the
# shared checker.
set -euo pipefail

workflow=$(mktemp)
trap 'rm -f "$workflow"' EXIT
run="needs.run-pipeline.outputs.run == 'true'"
superseded="!(cancelled() && github.event_name == 'pull_request' && !startsWith(github.event.pull_request.title, 'red:'))"
awk -v run="$run" -v superseded="$superseded" '
    $0 == "    if: " run { next }
    $0 == "    if: (" run ") && always()" { $0 = "    if: always()" }
    $0 == "    if: (" run ") && (" superseded ")" { $0 = "    if: ${{ " superseded " }}" }
    index($0, "    if: " run " && ") == 1 {
        prefix = "    if: " run " && "
        $0 = "    if: " substr($0, length(prefix) + 1)
    }
    { print }
' .github/workflows/ci.yml > "$workflow"
CI_GATE_WORKFLOW="$workflow" bash ../rust-fs-core/scripts/ci-gate.sh
