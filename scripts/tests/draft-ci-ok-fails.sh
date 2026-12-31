#!/usr/bin/env bash
# draft-ci-ok-fails.sh — a draft's run reports ci-ok as failed, never skipped
# (#172).
#
# A skipped required check counts as satisfied. One `run-pipeline` job decides
# whether a run does the work: a draft without the label `run-pipeline:true`
# runs only that decision and `ci-ok`, and `ci-ok` FAILS, naming the label.
# The label runs a draft's whole pipeline; marking it ready runs everything.
#
#   bash scripts/tests/draft-ci-ok-fails.sh [WORKFLOW]
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1
wf="${1:-.github/workflows/ci.yml}"
fails=0
ok()   { :; }  # quiet on a pass: the tier budgets this output
fail() { echo "FAIL  $*" >&2; fails=$((fails + 1)); }

[ -f "$wf" ] || { echo "FAIL  $wf is missing" >&2; exit 1; }

job() { awk -v j="  $1:" '$0 == j { on = 1; next } on && /^  [^ ]/ { exit } on' "$wf"; }
requires() { sed -n 's/^    needs: //p' <<<"$1" | head -1 | tr -d '[],' | tr ',' ' '; }
job_cond() { sed -n 's/^    if: //p' <<<"$1" | head -1; }

types="$(awk '/^  pull_request:/ { on = 1; next } on && /^  [^ ]/ { exit } on && /types:/ { print }' "$wf")"
for t in opened synchronize reopened ready_for_review converted_to_draft labeled unlabeled; do
    if [[ "$types" == *"$t"* ]]; then ok; else fail "pull_request.types is missing $t"; fi
done

gate="$(job run-pipeline)"
gate_needs="$(requires "$gate")"
if [ -n "$gate" ] && [ -z "$(job_cond "$gate")" ] &&
    { [ -z "$gate_needs" ] || [ "$gate_needs" = "run-pipeline-gate" ]; }; then
    ok "run-pipeline has no if: and needs only its own gate"
else
    fail "run-pipeline must run on every event, with no if: and no needs except its own gate"
fi
if grep -qF 'run: ${{ steps.decide.outputs.run }}' <<<"$gate"; then
    ok "run-pipeline publishes outputs.run from its decide step"
else
    fail "run-pipeline does not publish outputs.run from its decide step"
fi
if grep -q "run-pipeline:true" <<<"$gate"; then
    ok "run-pipeline reads the label run-pipeline:true"
else
    fail "run-pipeline does not read the label run-pipeline:true"
fi
decide="$(awk '
    /^      - id: decide$/ { on = 1; next }
    on && /^        run: \|$/ { block = 1; next }
    block && /^          / { sub(/^          /, ""); print; next }
    block && /^$/ { print; next }
    block { exit }
' <<<"$gate")"
if [ -z "$decide" ]; then
    fail "run-pipeline has no decide step"
else
    for row in "pull_request true false false" "pull_request true true true" \
               "pull_request false false true" "push empty false true" \
               "merge_group empty false true" "workflow_dispatch empty false true"; do
        read -r event draft label want <<<"$row"
        [ "$draft" = empty ] && draft=""
        out="$(mktemp)"
        if EVENT="$event" DRAFT="$draft" LABELLED="$label" GITHUB_OUTPUT="$out" \
            GITHUB_STEP_SUMMARY=/dev/null bash -e -c "$decide"; then
            got="$(sed -n 's/^run=//p' "$out" | tail -1)"
        else
            got="failed"
        fi
        rm -f "$out"
        if [ "$got" = "$want" ]; then ok; else
            fail "decide says run=$got for event=$event draft=$draft label=$label, want $want"
        fi
    done
fi

run_gate="needs.run-pipeline.outputs.run == 'true'"
for j in changes-gate changes checks-gate checks test-macos-gate test-macos integration-gate integration ci-ok-gate; do
    body="$(job "$j")"
    [ -n "$body" ] || { fail "ci.yml has no job $j"; continue; }
    case " $(requires "$body") " in
        *" run-pipeline "*) ok ;;
        *) fail "$j does not need run-pipeline" ;;
    esac
    cond="$(job_cond "$body")"
    if [ "$cond" = "$run_gate" ] || [[ "$cond" == "$run_gate && "* ]] || [[ "$cond" == "($run_gate) && "* ]]; then
        ok
    else
        fail "$j is not gated on run-pipeline (if: ${cond:-<none>})"
    fi
done

ciok="$(job ci-ok)"
cond="$(job_cond "$ciok")"
superseded='!(cancelled() && github.event_name == '\''pull_request'\'' && !startsWith(github.event.pull_request.title, '\''red:'\''))'
cond_ok=0
case "$cond" in
    "always()"|"$superseded"|'${{ '"$superseded"' }}') cond_ok=1 ;;
esac
if [ "$cond_ok" -eq 1 ] && ! grep -q 'pull_request.draft' <<<"$ciok"; then
    ok "ci-ok always runs (or cancels only a superseded run) and has no draft condition"
else
    fail "ci-ok must carry if: always() or the exact superseded-run condition, with no draft condition (if: ${cond:-<none>})"
fi
grep -qF 'needs.run-pipeline.outputs.run' <<<"$ciok" &&
    ok "ci-ok reads run-pipeline's answer" ||
    fail "ci-ok does not read run-pipeline's answer"

script="$(awk '
    /^        run: \|$/ { on = 1; next }
    on && /^          / { sub(/^          /, ""); print; next }
    on && /^ *$/ { print; next }
    on { exit }
' <<<"$ciok")"
if [ -z "$script" ]; then
    fail "ci-ok has no verdict step to run"
else
    sandbox="$(mktemp -d)"
    printf '#!/bin/sh\nexit 1\n' >"$sandbox/gh"; chmod +x "$sandbox/gh"
    if PATH="$sandbox:$PATH" NEEDS='{"run-pipeline":{"result":"success"},"changes":{"result":"skipped"}}' \
        CODE="" RUN=false EVENT="pull_request" GH_TOKEN="" GITHUB_REPOSITORY=x/y \
        GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1 bash -c "$script" >"$sandbox/out" 2>&1; then
        fail "ci-ok passes a run whose pipeline did not run"
    elif ! grep -q "run-pipeline:true" "$sandbox/out"; then
        fail "ci-ok fails without naming run-pipeline:true"
    else
        ok "ci-ok fails a run whose pipeline did not run, naming the label"
    fi
    if PATH="$sandbox:$PATH" NEEDS='{"run-pipeline":{"result":"success"},"changes":{"result":"skipped"}}' \
        CODE="false" RUN=true EVENT="pull_request" GH_TOKEN="" GITHUB_REPOSITORY=x/y \
        GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1 bash -c "$script" >"$sandbox/out" 2>&1; then
        ok "ci-ok accepts a documentation-only change's skips"
    else
        fail "ci-ok refused a documentation-only change's skips"
    fi
    rm -rf "$sandbox"
fi

[ "$fails" -eq 0 ] || { echo "draft-ci-ok-fails.sh: $fails check(s) failed" >&2; exit 1; }
echo "draft-ci-ok-fails.sh: all checks passed"
