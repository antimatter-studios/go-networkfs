#!/usr/bin/env bash
#
# short-checks-job.sh — the one job of short Linux checks drops none of them and hides none.
#
# Lint, govulncheck, the Linux tests and the c-archive builds are steps of the `checks`
# job. A job per check named a failure by itself; here the last step has to. So: every
# command the four jobs ran is run exactly once; each check has an id, runs even after an
# earlier one failed, and cannot continue on error; and that last step, run as it stands,
# fails naming each check that did not succeed -- one at a time, then all at once.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WF="$ROOT/.github/workflows/ci.yml"
fails=0
fail() { fails=$((fails + 1)); printf '  FAIL  %s\n' "$1"; [ $# -gt 1 ] && printf '        %s\n' "$2"; }

CHECKS="lint vulncheck deps vet scripts native secretservice archives tui"
job="$(awk '$0 == "  checks:" { on = 1; next } on && /^  [^ #]/ { exit } on' "$WF")"
[ -n "$job" ] || fail "$WF has no checks job"

for cmd in lint vulncheck deps:verify vet test:scripts test:native test:secretservice archives:host tui; do
    n="$(printf '%s\n' "$job" | grep -c "^        run: chore $cmd\$")"
    [ "$n" = 1 ] || fail "checks runs 'chore $cmd' $n times, not once"
done
printf '%s\n' "$job" | grep -q 'continue-on-error' && fail "a check may continue on error"
for check in $CHECKS; do
    step="$(printf '%s\n' "$job" | awk -v id="$check" '/^      - / { block = $0; next } { block = block "\n" $0 } $0 == "        id: " id { found = 1 } found && /^        run: / { print block; exit }')"
    [ -n "$step" ] || { fail "no step with id $check"; continue; }
    case "$step" in *'!cancelled()'*) ;; *) fail "$check does not run after an earlier check failed" ;; esac
done

verdict="$(printf '%s\n' "$job" | awk '
    $0 == "      - name: every check succeeded" { want = 1; next }
    want && /^        run: \|$/ { block = 1; next }
    block && /^          / { sub(/^          /, ""); print; next }
    block && /^$/ { print; next }
    block { exit }')"
[ -n "$verdict" ] || fail "the checks job has no verdict step"

# verdict <code> <check=outcome>...: the step with every other check successful.
judge() {
    local code="$1" json="" check pair outcome
    shift
    for check in $CHECKS; do
        outcome=success
        for pair in "$@"; do [ "${pair%%=*}" = "$check" ] && outcome="${pair#*=}"; done
        [ "$outcome" = missing ] || json="$json${json:+,}\"$check\":{\"outcome\":\"$outcome\"}"
    done
    STEPS="{$json}" CODE="$code" bash -c "$verdict" 2>&1
}

out="$(judge true)" || fail "all green is refused" "$out"
for check in $CHECKS; do
    for outcome in failure cancelled skipped missing; do
        if out="$(judge true "$check=$outcome")"; then
            fail "a planted $outcome in $check passes"
        elif ! printf '%s\n' "$out" | grep -q "^failed: $check\$"; then
            fail "a planted $outcome in $check is not named alone" "$out"
        fi
    done
done
out="$(judge true lint=failure native=failure tui=failure)"
printf '%s\n' "$out" | grep -q '^failed: lint native tui$' || fail "three failures are not all reported" "$out"
# A change to documentation alone skips the checks of code, and only those.
out="$(judge false deps=skipped vet=skipped scripts=skipped native=skipped secretservice=skipped archives=skipped tui=skipped)" ||
    fail "a documentation change's skips are refused" "$out"
judge false lint=skipped >/dev/null && fail "a skipped lint passes on a documentation change"

if [ "$fails" -ne 0 ]; then
    echo "FAIL  short-checks-job: $fails problems"
    exit 1
fi
echo "PASS  short-checks-job"
