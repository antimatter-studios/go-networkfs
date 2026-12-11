#!/usr/bin/env bash
# draft-ci-ok-fails.sh — a draft's run reports ci-ok as failed, never skipped
# (#172).
#
# A skipped required check counts as satisfied. When ci-ok carried the draft
# condition, a pull request marked ready in the same second as its push got
# only the draft's run, every job skipped, ci-ok skipped too, and the ready
# pull request read CLEAN with nothing having run. So ci-ok runs for a draft
# (`always()`, no draft term), still on a runner when its gate is skipped, and
# its verdict step fails a run whose every leg was skipped.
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
ciok="$(job ci-ok)"
[ -n "$ciok" ] || { echo "FAIL  ci.yml has no ci-ok job" >&2; exit 1; }

cond="$(sed -n 's/^    if: //p' <<<"$ciok" | head -1)"
if [ "$cond" = "always()" ]; then
    ok "ci-ok runs whatever its legs did, a draft's run included"
else
    fail "ci-ok is not 'if: always()' (if: ${cond:-<none>}); a draft's run skips it, and a skipped required check reads as passing"
fi

# Its gate may be skipped for a draft; then ci-ok must still have a runner.
runs_on="$(sed -n 's/^    runs-on: //p' <<<"$ciok" | head -1)"
if [[ "$runs_on" == *"|| '"* ]]; then
    ok "ci-ok falls back to a hosted runner when its gate gave no answer"
else
    fail "ci-ok has no fallback runner (runs-on: $runs_on); with its gate skipped it never starts"
fi

# The verdict step, run as a draft's run would: every leg skipped, no
# changes answer, a pull_request event. It must fail.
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
    needs="$(sed -n 's/^    needs: \[\(.*\)\]$/\1/p' <<<"$ciok" | tr -d ' ' | tr ',' '\n' |
        jq -R '{(.): {result: "skipped", outputs: {}}}' | jq -s 'add')"
    if PATH="$sandbox:$PATH" NEEDS="$needs" CODE="" EVENT="pull_request" GH_TOKEN="" \
        GITHUB_REPOSITORY=x/y GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1 \
        bash -c "$script" >"$sandbox/out" 2>&1; then
        fail "ci-ok's verdict passes a run whose every leg was skipped"
    else
        ok "ci-ok's verdict fails a run whose every leg was skipped"
    fi
    rm -rf "$sandbox"
fi

# Drafts still start no pipeline work: the jobs that need nothing keep the guard.
for j in changes-gate changes; do
    c="$(job "$j" | sed -n 's/^    if: //p' | head -1)"
    if [[ "$c" == *'!github.event.pull_request.draft'* ]]; then
        ok "$j is skipped for a draft"
    else
        fail "$j starts for a draft (if: ${c:-<none>})"
    fi
done

[ "$fails" -eq 0 ] || { echo "draft-ci-ok-fails.sh: $fails check(s) failed" >&2; exit 1; }
echo "draft-ci-ok-fails.sh: all checks passed"
